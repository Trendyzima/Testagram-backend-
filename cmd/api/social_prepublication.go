package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Trendyzima/Testagram-backend-/internal/platformclient"
	"github.com/jackc/pgx/v5"
)

type socialPrepublicationDecisionInput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func normalizeSocialPrepublicationDecision(in *socialPrepublicationDecisionInput) bool {
	in.Decision = strings.ToLower(strings.TrimSpace(in.Decision))
	in.Reason = strings.TrimSpace(in.Reason)
	return (in.Decision == "approve" || in.Decision == "reject") &&
		utf8.RuneCountInString(in.Reason) >= 8 && utf8.RuneCountInString(in.Reason) <= 2000
}

func socialPrepublicationAuthorCanPublish(accountStatus string, protectedAccount bool, visibility string) bool {
	return accountStatus == "active" && !(visibility == "public" && protectedAccount)
}

func existingSocialPrepublicationReview(ctx context.Context, queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, authorID, keyHash, requestHash string) (string, string, bool, error) {
	var reviewID, savedHash, status string
	err := queryer.QueryRow(ctx, `SELECT id::text,request_hash,status
		FROM testagram_local.social_prepublication_reviews
		WHERE author_id=$1::uuid AND key_hash=$2`, authorID, keyHash).Scan(&reviewID, &savedHash, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	if savedHash != requestHash {
		return "", "", false, errors.New("idempotency key already used with different content")
	}
	return reviewID, status, true, nil
}

func (s *service) enqueueSocialPrepublicationReview(ctx context.Context, authorID, keyHash, requestHash string, input socialPostCreateInput, moderation socialModerationResult, rid string) (string, bool, error) {
	moderationJSON, err := json.Marshal(moderation)
	if err != nil {
		return "", false, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", authorID+":"+keyHash); err != nil {
		return "", false, err
	}
	var reviewID, savedHash, status string
	err = tx.QueryRow(ctx, `SELECT id::text,request_hash,status FROM testagram_local.social_prepublication_reviews WHERE author_id=$1::uuid AND key_hash=$2 FOR UPDATE`, authorID, keyHash).Scan(&reviewID, &savedHash, &status)
	if err == nil {
		if savedHash != requestHash {
			return "", false, errors.New("idempotency key already used with different content")
		}
		if status == "rejected" || status == "cancelled" {
			return reviewID, false, errors.New("pre-publication review was rejected")
		}
		if status == "approved" {
			return reviewID, false, errors.New("approved review is missing its committed post idempotency record")
		}
		if err := tx.Commit(ctx); err != nil {
			return "", false, err
		}
		return reviewID, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", false, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO testagram_local.social_prepublication_reviews
		(author_id,key_hash,request_hash,content,requested_visibility,moderation)
		VALUES($1::uuid,$2,$3,$4,$5,$6::jsonb) RETURNING id::text`,
		authorID, keyHash, requestHash, input.Content, input.Visibility, string(moderationJSON)).Scan(&reviewID)
	if err != nil {
		return "", false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO testagram_local.social_prepublication_events
		(review_id,actor_kind,actor_id,event_type,payload,request_id)
		VALUES($1::uuid,'author',$2::uuid,'submitted',jsonb_build_object('visibility',$3),$4)`,
		reviewID, authorID, input.Visibility, rid); err != nil {
		return "", false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, err
	}
	return reviewID, true, nil
}

func socialPrepublicationPlatformEvent(reviewID, status, visibility string) platformclient.Event {
	return platformclient.Event{
		IdempotencyKey: "moderation-review-decision:" + reviewID,
		EventName:      "social.moderation.review.decided",
		Properties: map[string]any{
			"status":     status,
			"visibility": visibility,
			"source":     "backend_prepublication_review",
		},
	}
}

func (s *service) socialPrepublicationReviewStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	authorID, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	reviewID := strings.ToLower(strings.TrimSpace(r.PathValue("review_id")))
	if !socialUUIDPattern.MatchString(reviewID) {
		writeJSON(w, http.StatusNotFound, errorBody("REVIEW_NOT_FOUND", "Review was not found", rid))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	var status, publishedPostID, requestedVisibility string
	var createdAt, updatedAt time.Time
	err := s.db.QueryRow(ctx, `SELECT status,created_at,updated_at,COALESCE(published_post_id::text,''),requested_visibility
		FROM testagram_local.social_prepublication_reviews WHERE id=$1::uuid AND author_id=$2::uuid`, reviewID, authorID).
		Scan(&status, &createdAt, &updatedAt, &publishedPostID, &requestedVisibility)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("REVIEW_NOT_FOUND", "Review was not found", rid))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_STATUS_UNAVAILABLE", "Review status is unavailable", rid))
		return
	}
	var postID any
	if publishedPostID != "" {
		postID = publishedPostID
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": reviewID, "status": status, "post_id": postID, "visibility": requestedVisibility, "created_at": createdAt.UTC(), "updated_at": updatedAt.UTC()}, "error": nil, "request_id": rid})
}

func cursorTime(cursor *socialCursor) any {
	if cursor == nil {
		return nil
	}
	return cursor.CreatedAt
}

func cursorID(cursor *socialCursor) any {
	if cursor == nil {
		return nil
	}
	return cursor.ID
}

func (s *service) socialPrepublicationQueue(w http.ResponseWriter, r *http.Request) {
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "GET required", requestID(r)))
		return
	}
	reviewer, status, err := s.socialModerationReviewer(r)
	if err != nil {
		writeJSON(w, status, errorBody("MODERATION_ACCESS_DENIED", err.Error(), requestID(r)))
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
	var cursor *socialCursor
	if raw := strings.TrimSpace(r.URL.Query().Get("cursor")); raw != "" {
		parsed, parseErr := decodeSocialCursor(raw)
		if parseErr != nil {
			writeJSON(w, http.StatusBadRequest, errorBody("INVALID_CURSOR", "Queue cursor is invalid", requestID(r)))
			return
		}
		cursor = &parsed
	}
	ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
	defer cancel()
	rows, err := s.db.Query(ctx, `SELECT id::text,author_id::text,content,requested_visibility,moderation,created_at
		FROM testagram_local.social_prepublication_reviews
		WHERE status='pending' AND ($2::timestamptz IS NULL OR (created_at,id)>($2::timestamptz,$3::uuid))
		ORDER BY created_at,id LIMIT $1`, limit+1, cursorTime(cursor), cursorID(cursor))
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Pre-publication queue is unavailable", requestID(r)))
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0, limit+1)
	for rows.Next() {
		var id, author, content, visibility string
		var moderationJSON []byte
		var created time.Time
		if err := rows.Scan(&id, &author, &content, &visibility, &moderationJSON, &created); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Queue item could not be read", requestID(r)))
			return
		}
		var moderation map[string]any
		if err := json.Unmarshal(moderationJSON, &moderation); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Moderation metadata is invalid", requestID(r)))
			return
		}
		items = append(items, map[string]any{"id": id, "author_id": author, "content": content, "requested_visibility": visibility, "moderation": moderation, "created_at": created.UTC()})
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MODERATION_QUEUE_UNAVAILABLE", "Queue could not be read", requestID(r)))
		return
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	nextCursor := ""
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		nextCursor = encodeSocialCursor(socialCursor{CreatedAt: last["created_at"].(time.Time), ID: last["id"].(string)})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items, "count": len(items), "has_more": hasMore, "next_cursor": nextCursor, "reviewer_id": reviewer.ID}, "error": nil, "request_id": requestID(r)})
}

func (s *service) socialPrepublicationDecision(w http.ResponseWriter, r *http.Request) {
	if !s.cors(w, r) {
		writeJSON(w, http.StatusForbidden, errorBody("ORIGIN_NOT_ALLOWED", "Origin is not allowed", requestID(r)))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "POST required", requestID(r)))
		return
	}
	reviewer, status, err := s.socialModerationReviewer(r)
	if err != nil {
		writeJSON(w, status, errorBody("MODERATION_ACCESS_DENIED", err.Error(), requestID(r)))
		return
	}
	reviewID := strings.ToLower(strings.TrimSpace(r.PathValue("review_id")))
	if !socialUUIDPattern.MatchString(reviewID) {
		writeJSON(w, http.StatusNotFound, errorBody("REVIEW_NOT_FOUND", "Review was not found", requestID(r)))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	defer r.Body.Close()
	var input socialPrepublicationDecisionInput
	if err := decodeSingleJSON(r.Body, &input); err != nil || !normalizeSocialPrepublicationDecision(&input) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_REVIEW_DECISION", "Decision must be approve or reject with an 8-2000 character reason", requestID(r)))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_DECISION_FAILED", "Review decision could not start", requestID(r)))
		return
	}
	defer tx.Rollback(context.Background())
	var authorID, keyHash string
	err = tx.QueryRow(ctx, `SELECT author_id::text,key_hash FROM testagram_local.social_prepublication_reviews WHERE id=$1::uuid`, reviewID).Scan(&authorID, &keyHash)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("REVIEW_NOT_FOUND", "Review was not found", requestID(r)))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_DECISION_FAILED", "Review could not be loaded", requestID(r)))
		return
	}
	if authorID == reviewer.ID {
		writeJSON(w, http.StatusForbidden, errorBody("REVIEWER_CONFLICT_OF_INTEREST", "Reviewers cannot decide their own submissions", requestID(r)))
		return
	}
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", authorID+":"+keyHash); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_DECISION_FAILED", "Submission could not be locked", requestID(r)))
		return
	}
	var requestHash, content, visibility, previousStatus string
	err = tx.QueryRow(ctx, `SELECT request_hash,content,requested_visibility,status FROM testagram_local.social_prepublication_reviews WHERE id=$1::uuid FOR UPDATE`, reviewID).Scan(&requestHash, &content, &visibility, &previousStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusNotFound, errorBody("REVIEW_NOT_FOUND", "Review was not found", requestID(r)))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_DECISION_FAILED", "Review could not be loaded", requestID(r)))
		return
	}
	if previousStatus != "pending" {
		writeJSON(w, http.StatusConflict, errorBody("REVIEW_ALREADY_DECIDED", "This submission has already been decided", requestID(r)))
		return
	}
	// A review can remain pending while an account is suspended or made
	// private. Revalidate publication eligibility under a row lock so an
	// approval cannot publish on behalf of an account whose state changed
	// after submission. The lock serializes this decision with account-state
	// changes until the post and review decision commit together.
	var accountStatus string
	var protectedAccount bool
	err = tx.QueryRow(ctx, `SELECT account_status,protected_account
		FROM testagram_local.accounts WHERE user_id=$1::uuid FOR SHARE`, authorID).
		Scan(&accountStatus, &protectedAccount)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusConflict, errorBody("REVIEW_AUTHOR_UNAVAILABLE", "The author account is no longer available for publication", requestID(r)))
		return
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_AUTHOR_CHECK_FAILED", "The author account could not be revalidated", requestID(r)))
		return
	}
	if input.Decision == "approve" && !socialPrepublicationAuthorCanPublish(accountStatus, protectedAccount, visibility) {
		writeJSON(w, http.StatusConflict, errorBody("REVIEW_AUTHOR_NOT_ELIGIBLE", "The author account is no longer eligible for the requested publication visibility", requestID(r)))
		return
	}
	var postID string
	if input.Decision == "approve" {
		var createdAt time.Time
		if err := tx.QueryRow(ctx, `INSERT INTO testagram_local.posts(author_id,text,visibility) VALUES($1::uuid,$2,$3) RETURNING id::text,created_at`, authorID, content, visibility).Scan(&postID, &createdAt); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_PUBLISH_FAILED", "Approved post could not be created", requestID(r)))
			return
		}
		if _, err := tx.Exec(ctx, `INSERT INTO testagram_local.post_create_idempotency(author_id,key_hash,request_hash,post_id) VALUES($1::uuid,$2,$3,$4::uuid)`, authorID, keyHash, requestHash, postID); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_PUBLISH_FAILED", "Post idempotency record could not be created", requestID(r)))
			return
		}
		if visibility == "public" {
			if err := s.enqueueFederationCreateTx(ctx, tx, authorID, postID, content, createdAt); err != nil {
				writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_PUBLISH_FAILED", "Federation activity could not be durably queued", requestID(r)))
				return
			}
		}
		if err := createSocialMentionNotifications(ctx, tx, authorID, postID, visibility, content); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_PUBLISH_FAILED", "Mention notifications could not be saved", requestID(r)))
			return
		}
		if err := createFollowerPostNotifications(ctx, tx, authorID, postID, visibility); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_PUBLISH_FAILED", "Follower notifications could not be saved", requestID(r)))
			return
		}
		if err := enqueueNewPostActivityEmails(ctx, tx, authorID, visibility, content); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_PUBLISH_FAILED", "Consented email notifications could not be queued", requestID(r)))
			return
		}
	}
	newStatus := "rejected"
	if input.Decision == "approve" {
		newStatus = "approved"
	}
	_, err = tx.Exec(ctx, `UPDATE testagram_local.social_prepublication_reviews SET status=$2,reviewer_user_id=$3::uuid,decision_reason=$4,published_post_id=NULLIF($5,'')::uuid,decided_at=now(),updated_at=now() WHERE id=$1::uuid`, reviewID, newStatus, reviewer.ID, input.Reason, postID)
	eventType := "rejected"
	if input.Decision == "approve" {
		eventType = "approved"
	}
	if err == nil {
		_, err = tx.Exec(ctx, `INSERT INTO testagram_local.social_prepublication_events(review_id,actor_kind,actor_id,event_type,payload,request_id) VALUES($1::uuid,'staff',$2::uuid,$3,jsonb_build_object('reason',$4),$5)`, reviewID, reviewer.ID, eventType, input.Reason, requestID(r))
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_DECISION_FAILED", "Decision audit could not be saved", requestID(r)))
		return
	}
	entityType, entityID := "moderation_review", reviewID
	if newStatus == "approved" {
		entityType, entityID = "post", postID
	}
	if err := publishNotificationEvent(ctx, tx, notificationEvent{
		RecipientID: authorID,
		Type:        "social.moderation.review." + newStatus,
		Key:         "social-prepublication-review:" + reviewID + ":" + newStatus,
		EntityType:  entityType,
		EntityID:    entityID,
		Payload:     map[string]any{"review_id": reviewID, "status": newStatus, "post_id": postID},
	}); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_DECISION_FAILED", "Author notification could not be saved", requestID(r)))
		return
	}
	if err := tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("REVIEW_DECISION_FAILED", "Decision could not be committed", requestID(r)))
		return
	}
	// PostgreSQL's append-only review event is the authoritative audit record.
	// Data Centre receives a best-effort operational signal only; its outage
	// must never roll back or misreport an already committed moderation decision.
	if s.platformAPI != nil {
		platformCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := s.platformAPI.PublishEvent(platformCtx, socialPrepublicationPlatformEvent(reviewID, newStatus, visibility)); err != nil {
			log.Printf("platform moderation decision event delivery failed: %v", err)
		}
		cancel()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": reviewID, "status": newStatus, "post_id": postID}, "error": nil, "request_id": requestID(r)})
}
