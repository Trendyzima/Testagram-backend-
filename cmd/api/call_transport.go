package main

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/realtime"
)

func callTransportConfiguration(subject string, now time.Time) (string, []map[string]any, error) {
	publicRaw := strings.TrimSpace(os.Getenv("REALTIME_PUBLIC_URL"))
	publicURL, err := url.Parse(publicRaw)
	if err != nil || publicURL.Scheme != "https" || publicURL.Host == "" || publicURL.User != nil || publicURL.RawQuery != "" || publicURL.Fragment != "" {
		return "", nil, errors.New("secure realtime public URL is not configured")
	}
	basePath := strings.TrimRight(publicURL.EscapedPath(), "/")
	websocketBase := "wss://" + publicURL.Host + basePath

	turnSecret := strings.TrimSpace(os.Getenv("TURN_SHARED_SECRET"))
	turnRaw := strings.Split(strings.TrimSpace(os.Getenv("TURN_URLS")), ",")
	turnURLs := make([]string, 0, len(turnRaw))
	for _, raw := range turnRaw {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		separator := strings.IndexByte(value, ':')
		if separator < 0 {
			return "", nil, errors.New("TURN_URLS contains an invalid TURN endpoint")
		}
		scheme := strings.ToLower(value[:separator])
		u, parseErr := url.Parse("//" + strings.TrimPrefix(value[separator+1:], "//"))
		if parseErr != nil || (scheme != "turn" && scheme != "turns") || u.Host == "" || u.User != nil || u.Fragment != "" || u.Path != "" {
			return "", nil, errors.New("TURN_URLS contains an invalid TURN endpoint")
		}
		turnURLs = append(turnURLs, scheme+":"+strings.TrimPrefix(value[separator+1:], "//"))
	}
	if len(turnURLs) == 0 {
		return "", nil, errors.New("at least one TURN endpoint is required")
	}
	username, credential, err := realtime.TURNRESTCredentials(subject, turnSecret, now, 10*time.Minute)
	if err != nil {
		return "", nil, err
	}

	iceServers := make([]map[string]any, 0, 2)
	stunURLs := make([]string, 0)
	for _, raw := range strings.Split(strings.TrimSpace(os.Getenv("STUN_URLS")), ",") {
		value := strings.TrimSpace(raw)
		if value == "" {
			continue
		}
		separator := strings.IndexByte(value, ':')
		if separator < 0 || strings.ToLower(value[:separator]) != "stun" {
			return "", nil, errors.New("STUN_URLS contains an invalid STUN endpoint")
		}
		u, parseErr := url.Parse("//" + strings.TrimPrefix(value[separator+1:], "//"))
		if parseErr != nil || u.Host == "" || u.User != nil || u.Fragment != "" || u.Path != "" {
			return "", nil, errors.New("STUN_URLS contains an invalid STUN endpoint")
		}
		stunURLs = append(stunURLs, "stun:"+strings.TrimPrefix(value[separator+1:], "//"))
	}
	if len(stunURLs) > 0 {
		iceServers = append(iceServers, map[string]any{"urls": stunURLs})
	}
	iceServers = append(iceServers, map[string]any{
		"urls": turnURLs, "username": username, "credential": credential, "credentialType": "password",
	})
	return websocketBase, iceServers, nil
}

func (s *service) callMediaResponse(userID, callID string) (map[string]any, error) {
	secret := strings.TrimSpace(os.Getenv("REALTIME_TICKET_SECRET"))
	websocketBase, iceServers, err := callTransportConfiguration(userID, time.Now())
	if err != nil {
		return nil, err
	}
	ticket, err := realtime.IssueScoped(secret, userID, callID, "media:signal", time.Now(), 2*time.Minute)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"call_id":          callID,
		"ticket":           ticket,
		"websocket_url":    websocketBase + "/v1/realtime/rooms/" + callID,
		"expires_in":       120,
		"ice_servers":      iceServers,
		"provider":         "testagram-p2p",
		"media_encryption": "dtls-srtp_transport_encryption_only",
		"e2ee_enabled":     false,
	}, nil
}

func (s *service) issueCallMediaToken(w http.ResponseWriter, r *http.Request, requestID, userID string, body capabilityRequest) bool {
	callID, _ := body.Input["call_id"].(string)
	callID = strings.TrimSpace(callID)
	if !socialUUIDPattern.MatchString(callID) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_CALL", "A valid call ID is required", requestID))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var active bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS(
		SELECT 1 FROM testagram_local.call_sessions c
		JOIN testagram_local.call_participants cp ON cp.call_id=c.id
		WHERE c.id=$1 AND c.status IN ('ringing','active')
		  AND cp.user_id=$2 AND cp.left_at IS NULL
	)`, callID, userID).Scan(&active)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_MEDIA_AUTHORIZATION_FAILED", "Could not verify active call participation", requestID))
		return true
	}
	if !active {
		writeJSON(w, http.StatusForbidden, errorBody("CALL_PARTICIPATION_REQUIRED", "An active call participant is required", requestID))
		return true
	}
	response, err := s.callMediaResponse(userID, callID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_MEDIA_NOT_CONFIGURED", "Authenticated realtime and TURN transport are not configured", requestID))
		return true
	}
	writeJSON(w, http.StatusOK, response)
	return true
}

func (s *service) createCallSession(w http.ResponseWriter, r *http.Request, requestID, userID string, body capabilityRequest) bool {
	conversationID, _ := body.Input["conversation_id"].(string)
	conversationID = strings.TrimSpace(conversationID)
	kind, _ := body.Input["kind"].(string)
	kind = strings.TrimSpace(kind)
	if !socialUUIDPattern.MatchString(conversationID) || (kind != "voice" && kind != "video") {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_CALL", "A valid conversation and call kind are required", requestID))
		return true
	}
	// Refuse to create a ringing session unless the complete media path can
	// issue short-lived authenticated signaling and TURN credentials.
	if _, _, err := callTransportConfiguration(userID, time.Now()); err != nil || len(strings.TrimSpace(os.Getenv("REALTIME_TICKET_SECRET"))) < 32 {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_MEDIA_NOT_CONFIGURED", "Authenticated realtime and TURN transport are not configured", requestID))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not begin call creation", requestID))
		return true
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var conversationKind string
	if err = tx.QueryRow(ctx, "SELECT kind FROM testagram_local.conversations WHERE id=$1 FOR UPDATE", conversationID).Scan(&conversationKind); err != nil {
		writeJSON(w, http.StatusNotFound, errorBody("CONVERSATION_NOT_FOUND", "Conversation was not found", requestID))
		return true
	}
	if conversationKind != "direct" {
		writeJSON(w, http.StatusConflict, errorBody("CALL_REQUIRES_DIRECT_CONVERSATION", "Peer-to-peer calls currently support one-to-one conversations only", requestID))
		return true
	}
	var memberCount int
	var callerIsMember bool
	if err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE left_at IS NULL),
		COALESCE(bool_or(user_id=$2 AND left_at IS NULL),FALSE)
		FROM testagram_local.conversation_members WHERE conversation_id=$1`, conversationID, userID).Scan(&memberCount, &callerIsMember); err != nil || memberCount != 2 || !callerIsMember {
		writeJSON(w, http.StatusForbidden, errorBody("CONVERSATION_ACCESS_DENIED", "An active one-to-one conversation is required", requestID))
		return true
	}
	var activeCall bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM testagram_local.call_sessions WHERE conversation_id=$1 AND status IN ('ringing','active'))", conversationID).Scan(&activeCall); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not check existing calls", requestID))
		return true
	}
	if activeCall {
		writeJSON(w, http.StatusConflict, errorBody("CALL_ALREADY_ACTIVE", "This conversation already has an active or ringing call", requestID))
		return true
	}
	var peerID string
	if err = tx.QueryRow(ctx, "SELECT user_id::text FROM testagram_local.conversation_members WHERE conversation_id=$1 AND user_id<>$2 AND left_at IS NULL LIMIT 1", conversationID, userID).Scan(&peerID); err != nil {
		writeJSON(w, http.StatusForbidden, errorBody("CALL_PEER_UNAVAILABLE", "The other conversation participant is unavailable", requestID))
		return true
	}
	roomName := newCallRoom()
	if roomName == "" {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not allocate a call room", requestID))
		return true
	}
	var callID string
	err = tx.QueryRow(ctx, `INSERT INTO testagram_local.call_sessions(
		conversation_id,created_by,provider,room_name,kind,status,e2ee_enabled,e2ee_epoch,metadata
	) VALUES($1,$2,'testagram-p2p',$3,$4,'ringing',FALSE,0,
		jsonb_build_object('transport','webrtc-p2p','media_encryption','dtls-srtp','e2ee_enabled',FALSE))
		RETURNING id::text`, conversationID, userID, roomName, kind).Scan(&callID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not create call session", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, "INSERT INTO testagram_local.call_participants(call_id,user_id) VALUES($1,$2)", callID, userID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not register call initiator", requestID))
		return true
	}
	if err = publishNotificationEvent(ctx, tx, notificationEvent{
		RecipientID: peerID, ActorID: userID, Type: "call.incoming",
		Key: "call:" + callID + ":incoming:" + peerID, EntityType: "call", EntityID: callID,
		Payload: map[string]any{"call_id": callID, "conversation_id": conversationID, "kind": kind},
	}); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not queue incoming call notification", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, `INSERT INTO testagram_local.communication_outbox(event_key,event_type,conversation_id,payload)
		VALUES($1,'call.created',$2,jsonb_build_object('call_id',$3,'kind',$4,'caller_id',$5))
		ON CONFLICT(event_key) DO NOTHING`, "call:"+callID+":created", conversationID, callID, kind, userID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not queue call signaling event", requestID))
		return true
	}
	media, err := s.callMediaResponse(userID, callID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_MEDIA_NOT_CONFIGURED", "Could not issue scoped call credentials", requestID))
		return true
	}
	if err = tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_CREATE_FAILED", "Could not commit call session", requestID))
		return true
	}
	media["conversation_id"] = conversationID
	media["kind"] = kind
	media["status"] = "ringing"
	writeJSON(w, http.StatusCreated, media)
	return true
}

func (s *service) joinCallSession(w http.ResponseWriter, r *http.Request, requestID, userID string, body capabilityRequest) bool {
	callID, _ := body.Input["call_id"].(string)
	callID = strings.TrimSpace(callID)
	if !socialUUIDPattern.MatchString(callID) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_CALL", "A valid call ID is required", requestID))
		return true
	}
	if _, _, err := callTransportConfiguration(userID, time.Now()); err != nil || len(strings.TrimSpace(os.Getenv("REALTIME_TICKET_SECRET"))) < 32 {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_MEDIA_NOT_CONFIGURED", "Authenticated realtime and TURN transport are not configured", requestID))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_JOIN_FAILED", "Could not begin call join", requestID))
		return true
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var conversationID, state string
	if err = tx.QueryRow(ctx, "SELECT conversation_id::text,status FROM testagram_local.call_sessions WHERE id=$1 FOR UPDATE", callID).Scan(&conversationID, &state); err != nil {
		writeJSON(w, http.StatusNotFound, errorBody("CALL_NOT_FOUND", "Call was not found", requestID))
		return true
	}
	if state != "ringing" && state != "active" {
		writeJSON(w, http.StatusConflict, errorBody("CALL_NOT_JOINABLE", "This call is no longer accepting participants", requestID))
		return true
	}
	var member bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM testagram_local.conversation_members WHERE conversation_id=$1 AND user_id=$2 AND left_at IS NULL)", conversationID, userID).Scan(&member); err != nil || !member {
		writeJSON(w, http.StatusForbidden, errorBody("CONVERSATION_ACCESS_DENIED", "Active conversation membership is required", requestID))
		return true
	}
	var alreadyJoined bool
	var participantCount int
	if err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE left_at IS NULL),
		COALESCE(bool_or(user_id=$2 AND left_at IS NULL),FALSE)
		FROM testagram_local.call_participants WHERE call_id=$1`, callID, userID).Scan(&participantCount, &alreadyJoined); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_JOIN_FAILED", "Could not check call participants", requestID))
		return true
	}
	if !alreadyJoined && participantCount >= 2 {
		writeJSON(w, http.StatusConflict, errorBody("CALL_FULL", "This peer-to-peer call already has two participants", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, `INSERT INTO testagram_local.call_participants(call_id,user_id)
		VALUES($1,$2) ON CONFLICT(call_id,user_id) DO UPDATE
		SET joined_at=CASE WHEN testagram_local.call_participants.left_at IS NOT NULL THEN now() ELSE testagram_local.call_participants.joined_at END,
		    left_at=NULL`, callID, userID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_JOIN_FAILED", "Could not register call participant", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, "UPDATE testagram_local.call_sessions SET status='active',started_at=COALESCE(started_at,now()) WHERE id=$1 AND status IN ('ringing','active')", callID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_JOIN_FAILED", "Could not activate call session", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, `INSERT INTO testagram_local.communication_outbox(event_key,event_type,conversation_id,payload)
		VALUES($1,'call.participant.joined',$2,jsonb_build_object('call_id',$3,'participant_id',$4))
		ON CONFLICT(event_key) DO NOTHING`, "call:"+callID+":joined:"+userID+":"+time.Now().UTC().Format("20060102150405"), conversationID, callID, userID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_JOIN_FAILED", "Could not queue participant event", requestID))
		return true
	}
	media, err := s.callMediaResponse(userID, callID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_MEDIA_NOT_CONFIGURED", "Could not issue scoped call credentials", requestID))
		return true
	}
	if err = tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_JOIN_FAILED", "Could not commit call participation", requestID))
		return true
	}
	media["conversation_id"] = conversationID
	media["status"] = "active"
	writeJSON(w, http.StatusOK, media)
	return true
}

func (s *service) endCallSession(w http.ResponseWriter, r *http.Request, requestID, userID string, body capabilityRequest) bool {
	callID, _ := body.Input["call_id"].(string)
	callID = strings.TrimSpace(callID)
	if !socialUUIDPattern.MatchString(callID) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_CALL", "A valid call ID is required", requestID))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_END_FAILED", "Could not begin call termination", requestID))
		return true
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var conversationID string
	if err = tx.QueryRow(ctx, "SELECT conversation_id::text FROM testagram_local.call_sessions WHERE id=$1 FOR UPDATE", callID).Scan(&conversationID); err != nil {
		writeJSON(w, http.StatusNotFound, errorBody("CALL_NOT_FOUND", "Call was not found or access is denied", requestID))
		return true
	}
	authorized, err := communicationCallEndAuthorized(ctx, tx, callID, userID)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_END_FAILED", "Could not verify active call participation", requestID))
		return true
	}
	if !authorized {
		writeJSON(w, http.StatusNotFound, errorBody("CALL_NOT_FOUND", "Call was not found or access is denied", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, "UPDATE testagram_local.call_sessions SET status='ended',ended_at=COALESCE(ended_at,now()) WHERE id=$1 AND status IN ('ringing','active')", callID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_END_FAILED", "Could not end call session", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, "UPDATE testagram_local.call_participants SET left_at=COALESCE(left_at,now()) WHERE call_id=$1 AND left_at IS NULL", callID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_END_FAILED", "Could not close call participants", requestID))
		return true
	}
	if _, err = tx.Exec(ctx, `INSERT INTO testagram_local.communication_outbox(event_key,event_type,conversation_id,payload)
		VALUES($1,'call.ended',$2,jsonb_build_object('call_id',$3,'ended_by',$4))
		ON CONFLICT(event_key) DO NOTHING`, "call:"+callID+":ended", conversationID, callID, userID); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_END_FAILED", "Could not queue call termination event", requestID))
		return true
	}
	if err = tx.Commit(ctx); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("CALL_END_FAILED", "Could not commit call termination", requestID))
		return true
	}
	writeJSON(w, http.StatusOK, map[string]any{"call_id": callID, "ended": true})
	return true
}
