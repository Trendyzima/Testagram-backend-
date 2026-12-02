package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type socialReportInput struct {
	TargetType   string   `json:"target_type"`
	TargetID     string   `json:"target_id"`
	ReasonCode   string   `json:"reason_code"`
	Details      string   `json:"details"`
	EvidenceRefs []string `json:"evidence_refs,omitempty"`
}

var socialReportReasons = map[string]bool{
	"spam": true, "harassment": true, "hate": true, "violence": true,
	"sexual_content": true, "impersonation": true, "privacy": true,
	"copyright": true, "self_harm": true, "other": true,
}

func normalizeSocialReportInput(in *socialReportInput) bool {
	in.TargetType = strings.ToLower(strings.TrimSpace(in.TargetType))
	in.TargetID = strings.ToLower(strings.TrimSpace(in.TargetID))
	in.ReasonCode = strings.ToLower(strings.TrimSpace(in.ReasonCode))
	in.Details = strings.TrimSpace(in.Details)
	if !socialUUIDPattern.MatchString(in.TargetID) || !socialReportReasons[in.ReasonCode] || utf8.RuneCountInString(in.Details) > 2000 || len(in.EvidenceRefs) > 5 {
		return false
	}
	seenEvidence := make(map[string]struct{}, len(in.EvidenceRefs))
	for i, reference := range in.EvidenceRefs {
		reference = strings.ToLower(strings.TrimSpace(reference))
		if !socialUUIDPattern.MatchString(reference) {
			return false
		}
		if _, exists := seenEvidence[reference]; exists {
			return false
		}
		seenEvidence[reference] = struct{}{}
		in.EvidenceRefs[i] = reference
	}
	switch in.TargetType {
	case "account", "post", "reply", "thread", "message", "story":
		return true
	default:
		return false
	}
}

// socialReportTargetVisible intentionally returns the same false result for
// missing and inaccessible targets. Reporters cannot use this endpoint to
// enumerate private accounts, conversations, or content.
func socialReportTargetVisible(ctx context.Context, s *service, reporterID string, in socialReportInput) (bool, error) {
	var visible bool
	var err error
	switch in.TargetType {
	case "account":
		err = s.db.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM testagram_local.accounts
			 WHERE user_id=$1::uuid AND account_status='active' AND user_id<>$2::uuid)`,
			in.TargetID, reporterID).Scan(&visible)
	case "post":
		err = s.db.QueryRow(ctx, `
			SELECT EXISTS(
			  SELECT 1 FROM testagram_local.posts p
			  JOIN testagram_local.accounts a ON a.user_id=p.author_id
			  WHERE p.id=$1::uuid AND p.deleted_at IS NULL AND a.account_status='active'
			    AND (p.author_id=$2::uuid
			      OR (p.visibility='public' AND NOT a.protected_account)
			      OR (p.visibility='followers' AND EXISTS(
			        SELECT 1 FROM testagram_local.follows f
			        WHERE f.follower_id=$2::uuid AND f.following_id=p.author_id AND f.status='accepted')))
			    AND NOT EXISTS(SELECT 1 FROM testagram_local.blocks b
			      WHERE (b.blocker_id=$2::uuid AND b.blocked_id=p.author_id)
			         OR (b.blocker_id=p.author_id AND b.blocked_id=$2::uuid))
			)`, in.TargetID, reporterID).Scan(&visible)
	case "reply":
		err = s.db.QueryRow(ctx, `
			SELECT EXISTS(
			  SELECT 1 FROM testagram_local.replies x
			  JOIN testagram_local.posts p ON p.id=x.post_id
			  JOIN testagram_local.accounts a ON a.user_id=p.author_id
			  WHERE x.id=$1::uuid AND x.deleted_at IS NULL AND p.deleted_at IS NULL
			    AND a.account_status='active'
			    AND (p.author_id=$2::uuid OR (p.visibility='public' AND NOT a.protected_account)
			      OR (p.visibility='followers' AND EXISTS(
			        SELECT 1 FROM testagram_local.follows f
			        WHERE f.follower_id=$2::uuid AND f.following_id=p.author_id AND f.status='accepted')))
			    AND NOT EXISTS(SELECT 1 FROM testagram_local.blocks b
			      WHERE (b.blocker_id=$2::uuid AND b.blocked_id=x.user_id)
			         OR (b.blocker_id=x.user_id AND b.blocked_id=$2::uuid)
			         OR (b.blocker_id=$2::uuid AND b.blocked_id=p.author_id)
			         OR (b.blocker_id=p.author_id AND b.blocked_id=$2::uuid))
			)`, in.TargetID, reporterID).Scan(&visible)
	case "thread":
		err = s.db.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM testagram_local.threads t
			 JOIN testagram_local.accounts a ON a.user_id=t.owner_id
			 WHERE t.id=$1::uuid AND t.deleted_at IS NULL AND a.account_status='active'
			   AND (t.owner_id=$2::uuid OR (t.visibility IN ('public','unlisted') AND NOT a.protected_account))
			   AND NOT EXISTS(SELECT 1 FROM testagram_local.blocks b
			     WHERE (b.blocker_id=$2::uuid AND b.blocked_id=t.owner_id)
			        OR (b.blocker_id=t.owner_id AND b.blocked_id=$2::uuid)))`,
			in.TargetID, reporterID).Scan(&visible)
	case "message":
		err = s.db.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM testagram_local.messages m
			 JOIN testagram_local.conversation_members cm
			   ON cm.conversation_id=m.conversation_id AND cm.user_id=$2::uuid AND cm.left_at IS NULL
			 WHERE m.id=$1::uuid AND m.deleted_at IS NULL AND m.sender_id<>$2::uuid)`, in.TargetID, reporterID).Scan(&visible)
	case "story":
		err = s.db.QueryRow(ctx, `
			SELECT EXISTS(SELECT 1 FROM testagram_local.stories st
			 JOIN testagram_local.accounts a ON a.user_id=st.author_id
			 WHERE st.id=$1::uuid AND st.status='active' AND st.deleted_at IS NULL
			   AND st.expires_at>now() AND a.account_status='active'
			   AND (st.author_id=$2::uuid
			     OR (st.visibility='public' AND NOT a.protected_account)
			     OR (st.visibility='followers' AND EXISTS(
			       SELECT 1 FROM testagram_local.follows f
			       WHERE f.follower_id=$2::uuid AND f.following_id=st.author_id AND f.status='accepted')))
			   AND NOT EXISTS(SELECT 1 FROM testagram_local.blocks b
			     WHERE (b.blocker_id=$2::uuid AND b.blocked_id=st.author_id)
			        OR (b.blocker_id=st.author_id AND b.blocked_id=$2::uuid)))`,
			in.TargetID, reporterID).Scan(&visible)
	default:
		return false, nil
	}
	return visible, err
}

func (s *service) socialReportCreate(w http.ResponseWriter, r *http.Request) {
	userID, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, userID, rid, "social-report", 5) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var in socialReportInput
	if err := decoder.Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_REPORT", "Report payload is invalid", rid))
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_REPORT", "Report payload must contain one JSON object", rid))
		return
	}
	if !normalizeSocialReportInput(&in) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_REPORT", "Target type, target ID, reason or details are invalid", rid))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	visible, err := socialReportTargetVisible(ctx, s, userID, in)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_TARGET_UNAVAILABLE", "The report target could not be checked", rid))
		return
	}
	if !visible {
		writeJSON(w, http.StatusNotFound, errorBody("REPORT_TARGET_NOT_FOUND", "The report target is unavailable", rid))
		return
	}

	evidenceJSON, marshalErr := json.Marshal(in.EvidenceRefs)
	if marshalErr != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_REPORT", "Evidence references are invalid", rid))
		return
	}
	var reportID, status string
	var createdAt time.Time
	var created bool
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_CREATE_FAILED", "Report could not be recorded", rid))
		return
	}
	defer tx.Rollback(ctx)
	err = tx.QueryRow(ctx, `
		INSERT INTO testagram_local.social_reports(reporter_id,target_type,target_id,reason_code,details,evidence_refs)
		VALUES($1::uuid,$2,$3::uuid,$4,$5,$6::jsonb)
		ON CONFLICT(reporter_id,target_type,target_id) DO NOTHING
		RETURNING id::text,status,created_at`, userID, in.TargetType, in.TargetID, in.ReasonCode, in.Details, string(evidenceJSON)).
		Scan(&reportID, &status, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// A duplicate is idempotent. Use a second READ COMMITTED statement so a
		// concurrent winner is visible after ON CONFLICT waits for its commit.
		err = tx.QueryRow(ctx, `
			SELECT id::text,status,created_at
			FROM testagram_local.social_reports
			WHERE reporter_id=$1::uuid AND target_type=$2 AND target_id=$3::uuid`,
			userID, in.TargetType, in.TargetID).Scan(&reportID, &status, &createdAt)
	} else if err == nil {
		created = true
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_CREATE_FAILED", "Report could not be recorded", rid))
		return
	}
	if created {
		if _, err := tx.Exec(ctx, `
			INSERT INTO testagram_local.social_safety_events
			  (report_id,actor_kind,actor_id,event_type,payload,request_id)
			VALUES ($1::uuid,'reporter',$2::uuid,'report_submitted',
			        jsonb_build_object('target_type',$3,'reason_code',$4),$5)
		`, reportID, userID, in.TargetType, in.ReasonCode, rid); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_AUDIT_FAILED", "Report audit could not be recorded", rid))
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_CREATE_FAILED", "Report could not be recorded", rid))
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	// The response never includes reporter identity, report details, or reviewer state.
	writeJSON(w, code, map[string]any{
		"ok":    true,
		"data":  map[string]any{"id": reportID, "target_type": in.TargetType, "target_id": in.TargetID, "status": status, "created_at": createdAt, "created": created},
		"error": nil, "request_id": rid,
	})
}

// socialReportStatus returns only the submitter's own report state. It never
// exposes reporter details, evidence references, internal notes or reviewer IDs.
func (s *service) socialReportStatus(w http.ResponseWriter, r *http.Request) {
	userID, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "GET required", rid))
		return
	}
	reportID := strings.ToLower(strings.TrimSpace(r.PathValue("report_id")))
	if !socialUUIDPattern.MatchString(reportID) {
		writeJSON(w, http.StatusNotFound, errorBody("REPORT_NOT_FOUND", "Report was not found", rid))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	var status string
	var createdAt, updatedAt time.Time
	err := s.db.QueryRow(ctx, `
		SELECT status,created_at,updated_at
		FROM testagram_local.social_reports
		WHERE id=$1::uuid AND reporter_id=$2::uuid
	`, reportID, userID).Scan(&status, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("REPORT_NOT_FOUND", "Report was not found", rid))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_STATUS_UNAVAILABLE", "Report status is unavailable", rid))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "data": map[string]any{"id": reportID, "status": status, "created_at": createdAt.UTC(), "updated_at": updatedAt.UTC()},
		"error": nil, "request_id": rid,
	})
}

type socialAppealInput struct {
	ActionID string `json:"action_id"`
	Reason   string `json:"reason"`
}

func (s *service) socialAppealCreate(w http.ResponseWriter, r *http.Request) {
	userID, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, userID, rid, "social-appeal", 3) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	defer r.Body.Close()
	var input socialAppealInput
	if err := decodeSingleJSON(r.Body, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_APPEAL", "Appeal payload is invalid", rid))
		return
	}
	input.ActionID = strings.ToLower(strings.TrimSpace(input.ActionID))
	input.Reason = strings.TrimSpace(input.Reason)
	if !socialUUIDPattern.MatchString(input.ActionID) || utf8.RuneCountInString(input.Reason) < 8 || utf8.RuneCountInString(input.Reason) > 2000 {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_APPEAL", "A valid action ID and reason of 8 to 2000 characters are required", rid))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_CREATE_FAILED", "Appeal could not be recorded", rid))
		return
	}
	defer tx.Rollback(context.Background())
	var targetType, targetID, action string
	var actionID string
	var reportID *string
	err = tx.QueryRow(ctx, `
		SELECT a.target_type,a.target_id::text,a.action,a.id::text,a.report_id::text
		FROM testagram_local.social_moderation_actions a
		WHERE a.id=$1::uuid
		  AND a.action IN ('limit_reach','remove_content','suspend_account')
		  AND (a.expires_at IS NULL OR a.expires_at>now())
		  AND NOT EXISTS (
		    SELECT 1 FROM testagram_local.social_moderation_actions restored
		    WHERE restored.target_type=a.target_type AND restored.target_id=a.target_id
		      AND restored.action='restore_content' AND restored.created_at>a.created_at
		  )
		FOR SHARE OF a
	`, input.ActionID).Scan(&targetType, &targetID, &action, &actionID, &reportID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("APPEAL_ACTION_NOT_FOUND", "The enforcement action is unavailable for appeal", rid))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_ACTION_UNAVAILABLE", "The enforcement action could not be checked", rid))
		return
	}
	var ownsTarget bool
	switch targetType {
	case "account":
		err = tx.QueryRow(ctx, `SELECT $1::uuid=$2::uuid`, targetID, userID).Scan(&ownsTarget)
	case "post":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.posts WHERE id=$1::uuid AND author_id=$2::uuid)`, targetID, userID).Scan(&ownsTarget)
	case "reply":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.replies WHERE id=$1::uuid AND user_id=$2::uuid)`, targetID, userID).Scan(&ownsTarget)
	case "thread":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.threads WHERE id=$1::uuid AND owner_id=$2::uuid)`, targetID, userID).Scan(&ownsTarget)
	case "message":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.messages WHERE id=$1::uuid AND sender_id=$2::uuid)`, targetID, userID).Scan(&ownsTarget)
	case "story":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.stories WHERE id=$1::uuid AND author_id=$2::uuid)`, targetID, userID).Scan(&ownsTarget)
	default:
		err = errors.New("unsupported moderation target")
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_OWNERSHIP_UNAVAILABLE", "Appeal eligibility could not be checked", rid))
		return
	}
	if !ownsTarget {
		writeJSON(w, http.StatusNotFound, errorBody("APPEAL_ACTION_NOT_FOUND", "The enforcement action is unavailable for appeal", rid))
		return
	}
	var appealID, status string
	err = tx.QueryRow(ctx, `
		INSERT INTO testagram_local.social_moderation_appeals(action_id,appellant_id,reason)
		VALUES($1::uuid,$2::uuid,$3)
		ON CONFLICT (action_id,appellant_id) WHERE status='pending' DO NOTHING
		RETURNING id::text,status
	`, actionID, userID, input.Reason).Scan(&appealID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusConflict, errorBody("APPEAL_ALREADY_PENDING", "An appeal is already pending for this enforcement action", rid))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_CREATE_FAILED", "Appeal could not be recorded", rid))
		return
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO testagram_local.social_safety_events
		  (moderation_action_id,appeal_id,actor_kind,actor_id,event_type,payload,request_id)
		VALUES($1::uuid,$2::uuid,'reporter',$3::uuid,'appeal_submitted',jsonb_build_object('action',$4),$5)
	`, actionID, appealID, userID, action, rid); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_AUDIT_FAILED", "Appeal audit could not be recorded", rid))
		return
	}
	if reportID != nil {
		tag, updateErr := tx.Exec(ctx, `UPDATE testagram_local.social_reports
			SET status='appealed',updated_at=now()
			WHERE id=$1::uuid AND status='actioned'`, *reportID)
		if updateErr != nil || tag.RowsAffected() != 1 {
			writeJSON(w, http.StatusConflict, errorBody("APPEAL_REPORT_STATE_CONFLICT", "The related report is no longer eligible for appeal tracking", rid))
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_CREATE_FAILED", "Appeal could not be committed", rid))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "data": map[string]any{"id": appealID, "action_id": actionID, "status": status}, "error": nil, "request_id": rid})
}

func (s *service) socialAppealStatus(w http.ResponseWriter, r *http.Request) {
	userID, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "GET required", rid))
		return
	}
	appealID := strings.ToLower(strings.TrimSpace(r.PathValue("appeal_id")))
	if !socialUUIDPattern.MatchString(appealID) {
		writeJSON(w, http.StatusNotFound, errorBody("APPEAL_NOT_FOUND", "Appeal was not found", rid))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	var actionID, status, decisionReason string
	var createdAt time.Time
	var decidedAt *time.Time
	err := s.db.QueryRow(ctx, `
		SELECT action_id::text,status,decision_reason,created_at,decided_at
		FROM testagram_local.social_moderation_appeals
		WHERE id=$1::uuid AND appellant_id=$2::uuid
	`, appealID, userID).Scan(&actionID, &status, &decisionReason, &createdAt, &decidedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("APPEAL_NOT_FOUND", "Appeal was not found", rid))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_STATUS_UNAVAILABLE", "Appeal status is unavailable", rid))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": appealID, "action_id": actionID, "status": status, "decision_reason": decisionReason, "created_at": createdAt.UTC(), "decided_at": decidedAt}, "error": nil, "request_id": rid})
}

type socialModerationReviewer struct {
	ID string
}

// socialModerationReviewer requires a native staff principal, the current
// moderation.manage permission, the exact verified WebAuthn credential used
// for a fresh MFA ceremony, and a live native access token.
func (s *service) socialModerationReviewer(r *http.Request) (socialModerationReviewer, int, error) {
	if s.db == nil {
		return socialModerationReviewer{}, http.StatusServiceUnavailable, errors.New("moderation database is unavailable")
	}
	token, err := nativeBearerToken(r)
	if err != nil {
		return socialModerationReviewer{}, http.StatusUnauthorized, errors.New("native staff authentication required")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	claims, status, err := verifyNativeAccessToken(ctx, s.db, token)
	if err != nil {
		return socialModerationReviewer{}, status, errors.New("native staff session is invalid or expired")
	}
	credentialID, err := hex.DecodeString(claims.MFAAuthenticatorID)
	rpid := strings.TrimSpace(os.Getenv("TESTAGRAM_WEBAUTHN_RPID"))
	if err != nil || len(credentialID) == 0 || rpid == "" || requireLiveIdentityReviewMFA(claims) != nil {
		return socialModerationReviewer{}, http.StatusUnauthorized, errors.New("fresh phishing-resistant staff MFA is required")
	}
	var allowed bool
	err = s.db.QueryRow(ctx, `
		SELECT EXISTS (
		  SELECT 1
		  FROM testagram_auth.staff_principals sp
		  JOIN testagram_auth.staff_role_grants rg
		    ON rg.user_id=sp.user_id AND rg.revoked_at IS NULL
		  JOIN testagram_auth.identities i
		    ON i.user_id=sp.user_id AND i.disabled_at IS NULL AND i.email_verified_at IS NOT NULL
		  JOIN testagram_auth.staff_webauthn_credentials wc
		    ON wc.user_id=sp.user_id AND wc.rpid=$3 AND wc.credential_id=$2
		   AND wc.revoked_at IS NULL AND wc.user_verified=TRUE AND wc.clone_warning=FALSE
		  LEFT JOIN testagram_auth.staff_role_permissions rp
		    ON rp.role=rg.role AND rp.permission_key='moderation.manage'
		  WHERE sp.user_id=$1::uuid AND sp.enabled=TRUE AND sp.mfa_enrolled_at IS NOT NULL
		    AND CASE WHEN EXISTS (
		      SELECT 1 FROM testagram_auth.native_staff_permission_overrides ov
		      WHERE ov.user_id=sp.user_id AND ov.permission_key='moderation.manage'
		    ) THEN (
		      SELECT ov.granted FROM testagram_auth.native_staff_permission_overrides ov
		      WHERE ov.user_id=sp.user_id AND ov.permission_key='moderation.manage'
		    ) ELSE (rg.role='owner' OR rp.permission_key IS NOT NULL) END
		)
	`, claims.Subject, credentialID, rpid).Scan(&allowed)
	if err != nil {
		return socialModerationReviewer{}, http.StatusServiceUnavailable, errors.New("native staff permission could not be checked")
	}
	if !allowed {
		return socialModerationReviewer{}, http.StatusForbidden, errors.New("active moderation.manage permission and the exact WebAuthn credential used for MFA are required")
	}
	return socialModerationReviewer{ID: claims.Subject}, http.StatusOK, nil
}

func (s *service) socialModerationQueue(w http.ResponseWriter, r *http.Request) {
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "GET required", requestID(r)))
		return
	}
	reviewer, status, err := s.socialModerationReviewer(r)
	if err != nil {
		writeJSON(w, status, errorBody("MODERATION_ACCESS_DENIED", err.Error(), requestID(r)))
		return
	}
	queueStatus := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if queueStatus == "" {
		queueStatus = "open"
	}
	if queueStatus != "open" && queueStatus != "triaged" && queueStatus != "appealed" {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_QUEUE_STATUS", "Status must be open, triaged or appealed", requestID(r)))
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, parseErr := strconv.Atoi(raw)
		if parseErr != nil || parsed < 1 || parsed > 100 {
			writeJSON(w, http.StatusBadRequest, errorBody("INVALID_LIMIT", "Limit must be between 1 and 100", requestID(r)))
			return
		}
		limit = parsed
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	rows, err := s.db.Query(ctx, `
		SELECT id::text,target_type,target_id::text,reason_code,details,severity,status,
		       evidence_refs,assigned_reviewer_user_id::text,created_at,updated_at
		FROM testagram_local.social_reports
		WHERE status=$1
		ORDER BY CASE severity WHEN 'urgent' THEN 0 WHEN 'high' THEN 1 WHEN 'normal' THEN 2 ELSE 3 END,
		         created_at ASC,id ASC
		LIMIT $2
	`, queueStatus, limit)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Moderation queue is unavailable", requestID(r)))
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var reportID, targetType, targetID, reasonCode, details, severity, reportStatus string
		var evidenceRefs []byte
		var assignedReviewer *string
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&reportID, &targetType, &targetID, &reasonCode, &details, &severity, &reportStatus, &evidenceRefs, &assignedReviewer, &createdAt, &updatedAt); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Moderation queue could not be read", requestID(r)))
			return
		}
		var refs []string
		if err := json.Unmarshal(evidenceRefs, &refs); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Moderation evidence metadata is invalid", requestID(r)))
			return
		}
		items = append(items, map[string]any{
			"id": reportID, "target_type": targetType, "target_id": targetID,
			"reason_code": reasonCode, "details": details, "severity": severity,
			"status": reportStatus, "evidence_refs": refs, "assigned_reviewer_id": assignedReviewer,
			"created_at": createdAt.UTC(), "updated_at": updatedAt.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Moderation queue could not be read", requestID(r)))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items, "count": len(items), "reviewer_id": reviewer.ID}, "error": nil, "request_id": requestID(r)})
}

type socialModerationTriageInput struct {
	Severity string `json:"severity"`
}

func (s *service) socialModerationTriage(w http.ResponseWriter, r *http.Request) {
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "POST required", requestID(r)))
		return
	}
	reviewer, status, err := s.socialModerationReviewer(r)
	if err != nil {
		writeJSON(w, status, errorBody("MODERATION_ACCESS_DENIED", err.Error(), requestID(r)))
		return
	}
	reportID := strings.ToLower(strings.TrimSpace(r.PathValue("report_id")))
	if !socialUUIDPattern.MatchString(reportID) {
		writeJSON(w, http.StatusNotFound, errorBody("REPORT_NOT_FOUND", "Report was not found", requestID(r)))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<10)
	defer r.Body.Close()
	var input socialModerationTriageInput
	if err := decodeSingleJSON(r.Body, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_TRIAGE", "Triage payload is invalid", requestID(r)))
		return
	}
	input.Severity = strings.ToLower(strings.TrimSpace(input.Severity))
	if input.Severity == "" {
		input.Severity = "normal"
	}
	if input.Severity != "low" && input.Severity != "normal" && input.Severity != "high" && input.Severity != "urgent" {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_TRIAGE", "Severity must be low, normal, high or urgent", requestID(r)))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_TRIAGE_FAILED", "Report could not be triaged", requestID(r)))
		return
	}
	defer tx.Rollback(context.Background())
	var previousStatus, reporterID, targetType, targetID string
	err = tx.QueryRow(ctx, `SELECT status,reporter_id::text,target_type,target_id::text
		FROM testagram_local.social_reports WHERE id=$1::uuid FOR UPDATE`, reportID).
		Scan(&previousStatus, &reporterID, &targetType, &targetID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("REPORT_NOT_FOUND", "Report was not found", requestID(r)))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_TRIAGE_FAILED", "Report could not be loaded", requestID(r)))
		return
	}
	if previousStatus != "open" && previousStatus != "triaged" {
		writeJSON(w, http.StatusConflict, errorBody("REPORT_NOT_TRIAGEABLE", "Only open or already triaged reports can be assigned", requestID(r)))
		return
	}
	if reporterID == reviewer.ID {
		writeJSON(w, http.StatusForbidden, errorBody("MODERATION_CONFLICT_OF_INTEREST", "A reviewer cannot triage their own report", requestID(r)))
		return
	}
	ownsTarget, ownershipErr := socialModerationReviewerOwnsTarget(ctx, tx, reviewer.ID, targetType, targetID)
	if ownershipErr != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_CONFLICT_CHECK_FAILED", "Reviewer conflict-of-interest could not be checked", requestID(r)))
		return
	}
	if ownsTarget {
		writeJSON(w, http.StatusForbidden, errorBody("MODERATION_CONFLICT_OF_INTEREST", "A reviewer cannot triage a report about their own account or content", requestID(r)))
		return
	}
	_, err = tx.Exec(ctx, `
		UPDATE testagram_local.social_reports
		SET status='triaged',severity=$2,assigned_reviewer_user_id=$3::uuid,
		    triaged_at=COALESCE(triaged_at,now()),updated_at=now()
		WHERE id=$1::uuid
	`, reportID, input.Severity, reviewer.ID)
	if err == nil {
		_, err = tx.Exec(ctx, `
			INSERT INTO testagram_local.social_safety_events
			  (report_id,actor_kind,actor_id,event_type,payload,request_id)
			VALUES($1::uuid,'staff',$2::uuid,'report_triaged',jsonb_build_object('severity',$3,'previous_status',$4),$5)
		`, reportID, reviewer.ID, input.Severity, previousStatus, requestID(r))
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_TRIAGE_FAILED", "Report triage could not be audited", requestID(r)))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REPORT_TRIAGE_FAILED", "Report triage could not be committed", requestID(r)))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": reportID, "status": "triaged", "severity": input.Severity, "assigned_reviewer_id": reviewer.ID}, "error": nil, "request_id": requestID(r)})
}

func socialModerationReviewerOwnsTarget(ctx context.Context, tx pgx.Tx, reviewerID, targetType, targetID string) (bool, error) {
	var owns bool
	var err error
	switch targetType {
	case "account":
		return reviewerID == targetID, nil
	case "post":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.posts WHERE id=$1::uuid AND author_id=$2::uuid)`, targetID, reviewerID).Scan(&owns)
	case "reply":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.replies WHERE id=$1::uuid AND user_id=$2::uuid)`, targetID, reviewerID).Scan(&owns)
	case "thread":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.threads WHERE id=$1::uuid AND owner_id=$2::uuid)`, targetID, reviewerID).Scan(&owns)
	case "message":
		err = tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM testagram_local.messages m
			JOIN testagram_local.conversation_members cm ON cm.conversation_id=m.conversation_id
			WHERE m.id=$1::uuid AND (m.sender_id=$2::uuid OR (cm.user_id=$2::uuid AND cm.left_at IS NULL))
		)`, targetID, reviewerID).Scan(&owns)
	case "story":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.stories WHERE id=$1::uuid AND author_id=$2::uuid)`, targetID, reviewerID).Scan(&owns)
	default:
		return false, errors.New("unsupported moderation target type")
	}
	return owns, err
}

type socialModerationActionInput struct {
	Action    string     `json:"action"`
	Reason    string     `json:"reason"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

func (s *service) socialModerationApply(w http.ResponseWriter, r *http.Request) {
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "POST required", requestID(r)))
		return
	}
	reviewer, status, err := s.socialModerationReviewer(r)
	if err != nil {
		writeJSON(w, status, errorBody("MODERATION_ACCESS_DENIED", err.Error(), requestID(r)))
		return
	}
	reportID := strings.ToLower(strings.TrimSpace(r.PathValue("report_id")))
	if !socialUUIDPattern.MatchString(reportID) {
		writeJSON(w, http.StatusNotFound, errorBody("REPORT_NOT_FOUND", "Report was not found", requestID(r)))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	defer r.Body.Close()
	var input socialModerationActionInput
	if err := decodeSingleJSON(r.Body, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_MODERATION_ACTION", "Moderation action payload is invalid", requestID(r)))
		return
	}
	input.Action = strings.ToLower(strings.TrimSpace(input.Action))
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Action != "no_action" && input.Action != "label" && input.Action != "limit_reach" && input.Action != "remove_content" && input.Action != "suspend_account" {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_MODERATION_ACTION", "Unsupported moderation action", requestID(r)))
		return
	}
	if utf8.RuneCountInString(input.Reason) < 8 || utf8.RuneCountInString(input.Reason) > 2000 {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_MODERATION_ACTION", "A reason of 8 to 2000 characters is required", requestID(r)))
		return
	}
	if input.ExpiresAt != nil {
		expiresAt := input.ExpiresAt.UTC()
		if input.Action == "no_action" || input.Action == "label" || !expiresAt.After(time.Now().UTC()) || expiresAt.After(time.Now().UTC().Add(365*24*time.Hour)) {
			writeJSON(w, http.StatusBadRequest, errorBody("INVALID_MODERATION_EXPIRY", "Only enforcement actions may have an expiry within the next 365 days", requestID(r)))
			return
		}
		input.ExpiresAt = &expiresAt
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_ACTION_FAILED", "Moderation action could not be started", requestID(r)))
		return
	}
	defer tx.Rollback(context.Background())
	var targetType, targetID, reportStatus, reporterID, assignedReviewerID string
	err = tx.QueryRow(ctx, `SELECT target_type,target_id::text,status,reporter_id::text,
		COALESCE(assigned_reviewer_user_id::text,'')
		FROM testagram_local.social_reports WHERE id=$1::uuid FOR UPDATE`, reportID).
		Scan(&targetType, &targetID, &reportStatus, &reporterID, &assignedReviewerID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("REPORT_NOT_FOUND", "Report was not found", requestID(r)))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_ACTION_FAILED", "Report could not be locked", requestID(r)))
		return
	}
	if reportStatus != "triaged" {
		writeJSON(w, http.StatusConflict, errorBody("REPORT_NOT_TRIAGED", "Only a triaged report can receive a moderation action", requestID(r)))
		return
	}
	if reporterID == reviewer.ID {
		writeJSON(w, http.StatusForbidden, errorBody("MODERATION_CONFLICT_OF_INTEREST", "A reviewer cannot enforce an action on their own report", requestID(r)))
		return
	}
	if assignedReviewerID == "" || assignedReviewerID != reviewer.ID {
		writeJSON(w, http.StatusConflict, errorBody("REPORT_NOT_ASSIGNED_TO_REVIEWER", "The report must be assigned to the acting reviewer before enforcement", requestID(r)))
		return
	}
	ownsTarget, ownershipErr := socialModerationReviewerOwnsTarget(ctx, tx, reviewer.ID, targetType, targetID)
	if ownershipErr != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_CONFLICT_CHECK_FAILED", "Reviewer conflict-of-interest could not be checked", requestID(r)))
		return
	}
	if ownsTarget {
		writeJSON(w, http.StatusForbidden, errorBody("MODERATION_CONFLICT_OF_INTEREST", "A reviewer cannot enforce an action against their own account or content", requestID(r)))
		return
	}
	if input.Action == "suspend_account" && targetType != "account" {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_MODERATION_TARGET", "Account suspension requires an account report", requestID(r)))
		return
	}
	if input.Action == "remove_content" && targetType == "account" {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_MODERATION_TARGET", "Content removal requires a content report", requestID(r)))
		return
	}
	if input.Action == "limit_reach" && targetType == "message" {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_MODERATION_TARGET", "Reach limiting is not supported for private messages", requestID(r)))
		return
	}
	var targetExists bool
	switch targetType {
	case "account":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.accounts WHERE user_id=$1::uuid)`, targetID).Scan(&targetExists)
	case "post":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.posts WHERE id=$1::uuid)`, targetID).Scan(&targetExists)
	case "reply":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.replies WHERE id=$1::uuid)`, targetID).Scan(&targetExists)
	case "thread":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.threads WHERE id=$1::uuid)`, targetID).Scan(&targetExists)
	case "message":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.messages WHERE id=$1::uuid)`, targetID).Scan(&targetExists)
	case "story":
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM testagram_local.stories WHERE id=$1::uuid)`, targetID).Scan(&targetExists)
	default:
		err = errors.New("unsupported moderation target type")
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_TARGET_UNAVAILABLE", "The reported target could not be verified", requestID(r)))
		return
	}
	if !targetExists {
		writeJSON(w, http.StatusConflict, errorBody("MODERATION_TARGET_GONE", "The reported target no longer exists", requestID(r)))
		return
	}
	var actionID string
	err = tx.QueryRow(ctx, `INSERT INTO testagram_local.social_moderation_actions
		(report_id,target_type,target_id,action,reason,reviewer_user_id,expires_at)
		VALUES($1::uuid,$2,$3::uuid,$4,$5,$6::uuid,$7)
		RETURNING id::text`, reportID, targetType, targetID, input.Action, input.Reason, reviewer.ID, input.ExpiresAt).Scan(&actionID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_ACTION_FAILED", "The enforcement action could not be persisted", requestID(r)))
		return
	}
	nextReportStatus := "actioned"
	if input.Action == "no_action" {
		nextReportStatus = "dismissed"
	}
	if _, err = tx.Exec(ctx, `UPDATE testagram_local.social_reports
		SET status=$2,updated_at=now() WHERE id=$1::uuid`, reportID, nextReportStatus); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_ACTION_FAILED", "The report state could not be updated", requestID(r)))
		return
	}
	if _, err = tx.Exec(ctx, `INSERT INTO testagram_local.social_safety_events
		(report_id,moderation_action_id,actor_kind,actor_id,event_type,payload,request_id)
		VALUES($1::uuid,$2::uuid,'staff',$3::uuid,'moderation_action_applied',
			jsonb_build_object('action',$4,'target_type',$5,'target_id',$6,'reason',$7,'expires_at',$8,'report_status',$9),$10)`,
		reportID, actionID, reviewer.ID, input.Action, targetType, targetID, input.Reason, input.ExpiresAt, nextReportStatus, requestID(r)); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_AUDIT_FAILED", "The moderation action could not be audited", requestID(r)))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_ACTION_FAILED", "The moderation action could not be committed", requestID(r)))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "data": map[string]any{
		"id": actionID, "report_id": reportID, "target_type": targetType, "target_id": targetID,
		"action": input.Action, "status": nextReportStatus, "expires_at": input.ExpiresAt,
	}, "error": nil, "request_id": requestID(r)})
}

func (s *service) socialModerationAppealsQueue(w http.ResponseWriter, r *http.Request) {
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "GET required", requestID(r)))
		return
	}
	reviewer, status, err := s.socialModerationReviewer(r)
	if err != nil {
		writeJSON(w, status, errorBody("MODERATION_ACCESS_DENIED", err.Error(), requestID(r)))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := s.db.Query(ctx, `SELECT appeal.id::text,appeal.action_id::text,appeal.appellant_id::text,
		appeal.reason,appeal.created_at,action.report_id::text,action.target_type,
		action.target_id::text,action.action,action.reason,action.reviewer_user_id::text,action.expires_at
		FROM testagram_local.social_moderation_appeals appeal
		JOIN testagram_local.social_moderation_actions action ON action.id=appeal.action_id
		WHERE appeal.status='pending'
		ORDER BY appeal.created_at,appeal.id
		LIMIT 100`)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEALS_QUEUE_UNAVAILABLE", "Appeals could not be loaded", requestID(r)))
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0, 100)
	for rows.Next() {
		var id, actionID, appellantID, reason, targetType, targetID, action, actionReason, originalReviewer string
		var createdAt time.Time
		var reportID, expiresAt any
		if err := rows.Scan(&id, &actionID, &appellantID, &reason, &createdAt, &reportID, &targetType, &targetID, &action, &actionReason, &originalReviewer, &expiresAt); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEALS_QUEUE_UNAVAILABLE", "Appeal data could not be decoded", requestID(r)))
			return
		}
		items = append(items, map[string]any{
			"id": id, "action_id": actionID, "appellant_id": appellantID, "reason": reason, "created_at": createdAt,
			"report_id": reportID, "target_type": targetType, "target_id": targetID, "action": action,
			"action_reason": actionReason, "original_reviewer_id": originalReviewer, "expires_at": expiresAt,
		})
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEALS_QUEUE_UNAVAILABLE", "Appeal data could not be read", requestID(r)))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items, "count": len(items), "reviewer_id": reviewer.ID}, "error": nil, "request_id": requestID(r)})
}

type socialModerationAppealDecisionInput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func (s *service) socialModerationAppealDecide(w http.ResponseWriter, r *http.Request) {
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "POST required", requestID(r)))
		return
	}
	reviewer, status, err := s.socialModerationReviewer(r)
	if err != nil {
		writeJSON(w, status, errorBody("MODERATION_ACCESS_DENIED", err.Error(), requestID(r)))
		return
	}
	appealID := strings.ToLower(strings.TrimSpace(r.PathValue("appeal_id")))
	if !socialUUIDPattern.MatchString(appealID) {
		writeJSON(w, http.StatusNotFound, errorBody("APPEAL_NOT_FOUND", "Appeal was not found", requestID(r)))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	defer r.Body.Close()
	var input socialModerationAppealDecisionInput
	if err := decodeSingleJSON(r.Body, &input); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_APPEAL_DECISION", "Appeal decision payload is invalid", requestID(r)))
		return
	}
	input.Decision = strings.ToLower(strings.TrimSpace(input.Decision))
	input.Reason = strings.TrimSpace(input.Reason)
	if (input.Decision != "upheld" && input.Decision != "reversed") || utf8.RuneCountInString(input.Reason) < 8 || utf8.RuneCountInString(input.Reason) > 2000 {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_APPEAL_DECISION", "Decision must be upheld or reversed with an 8 to 2000 character reason", requestID(r)))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_DECISION_FAILED", "Appeal decision could not be started", requestID(r)))
		return
	}
	defer tx.Rollback(context.Background())
	var actionID, appellantID, appealStatus, targetType, targetID, originalReviewer string
	var reportID *string
	var originalAction string
	err = tx.QueryRow(ctx, `SELECT appeal.action_id::text,appeal.appellant_id::text,appeal.status,
		action.target_type,action.target_id::text,action.reviewer_user_id::text,action.action,action.report_id::text
		FROM testagram_local.social_moderation_appeals appeal
		JOIN testagram_local.social_moderation_actions action ON action.id=appeal.action_id
		WHERE appeal.id=$1::uuid
		FOR UPDATE OF appeal`, appealID).Scan(&actionID, &appellantID, &appealStatus, &targetType, &targetID, &originalReviewer, &originalAction, &reportID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("APPEAL_NOT_FOUND", "Appeal was not found", requestID(r)))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_DECISION_FAILED", "Appeal could not be loaded", requestID(r)))
		return
	}
	if appealStatus != "pending" {
		writeJSON(w, http.StatusConflict, errorBody("APPEAL_ALREADY_DECIDED", "Only pending appeals can be decided", requestID(r)))
		return
	}
	if reviewer.ID == originalReviewer {
		writeJSON(w, http.StatusConflict, errorBody("INDEPENDENT_REVIEW_REQUIRED", "The original enforcement reviewer cannot decide the appeal", requestID(r)))
		return
	}
	if reviewer.ID == appellantID {
		writeJSON(w, http.StatusForbidden, errorBody("MODERATION_CONFLICT_OF_INTEREST", "A reviewer cannot decide their own appeal", requestID(r)))
		return
	}
	ownsTarget, ownershipErr := socialModerationReviewerOwnsTarget(ctx, tx, reviewer.ID, targetType, targetID)
	if ownershipErr != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_CONFLICT_CHECK_FAILED", "Reviewer conflict-of-interest could not be checked", requestID(r)))
		return
	}
	if ownsTarget {
		writeJSON(w, http.StatusForbidden, errorBody("MODERATION_CONFLICT_OF_INTEREST", "A reviewer cannot decide an appeal involving their own account or content", requestID(r)))
		return
	}
	var restorationID any
	if input.Decision == "reversed" {
		var active bool
		err = tx.QueryRow(ctx, `SELECT
			testagram_local.social_moderation_action_active($1,$2::uuid,'limit_reach')
			OR testagram_local.social_moderation_action_active($1,$2::uuid,'remove_content')
			OR testagram_local.social_moderation_action_active($1,$2::uuid,'suspend_account')`, targetType, targetID).Scan(&active)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_DECISION_FAILED", "Current enforcement state could not be verified", requestID(r)))
			return
		}
		if active {
			var id string
			err = tx.QueryRow(ctx, `INSERT INTO testagram_local.social_moderation_actions
				(report_id,target_type,target_id,action,reason,reviewer_user_id)
				VALUES($1::uuid,$2,$3::uuid,'restore_content',$4,$5::uuid)
				RETURNING id::text`, reportID, targetType, targetID, input.Reason, reviewer.ID).Scan(&id)
			if err != nil {
				writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_RESTORE_FAILED", "The appealed enforcement could not be reversed", requestID(r)))
				return
			}
			restorationID = id
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE testagram_local.social_moderation_appeals
		SET status=$2,decided_by=$3::uuid,decision_reason=$4,decided_at=now()
		WHERE id=$1::uuid AND status='pending'`, appealID, input.Decision, reviewer.ID, input.Reason); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_DECISION_FAILED", "Appeal decision could not be saved", requestID(r)))
		return
	}
	if reportID != nil {
		if _, err = tx.Exec(ctx, `UPDATE testagram_local.social_reports SET status='closed',updated_at=now() WHERE id=$1::uuid`, *reportID); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_DECISION_FAILED", "Related report could not be closed", requestID(r)))
			return
		}
	}
	if _, err = tx.Exec(ctx, `INSERT INTO testagram_local.social_safety_events
		(moderation_action_id,appeal_id,actor_kind,actor_id,event_type,payload,request_id)
		VALUES($1::uuid,$2::uuid,'staff',$3::uuid,'appeal_decided',
			jsonb_build_object('decision',$4,'reason',$5,'original_action',$6,'restoration_action_id',$7),$8)`,
		actionID, appealID, reviewer.ID, input.Decision, input.Reason, originalAction, restorationID, requestID(r)); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_AUDIT_FAILED", "Appeal decision could not be audited", requestID(r)))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("APPEAL_DECISION_FAILED", "Appeal decision could not be committed", requestID(r)))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{
		"id": appealID, "status": input.Decision, "restoration_action_id": restorationID, "decided_by": reviewer.ID,
	}, "error": nil, "request_id": requestID(r)})
}
