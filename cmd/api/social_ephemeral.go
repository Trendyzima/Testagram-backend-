package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type socialDraftPayload struct {
	Content     string         `json:"content"`
	Visibility  string         `json:"visibility"`
	MediaKeys   []string       `json:"media_keys"`
	PollPayload map[string]any `json:"poll_payload"`
}

type socialDraftCreateInput struct {
	Content       string         `json:"content"`
	Visibility    string         `json:"visibility"`
	MediaKeys     []string       `json:"media_keys"`
	PollPayload   map[string]any `json:"poll_payload"`
	ClientDraftID string         `json:"client_draft_id"`
}

type socialStoryCreateInput struct {
	ClientStoryID string `json:"client_story_id"`
	MediaKey      string `json:"media_key"`
	Caption       string `json:"caption"`
	Visibility    string `json:"visibility"`
}

type socialStoryReactionInput struct {
	Reaction string `json:"reaction"`
}

const socialStoryMediaVisibleSQL = `
SELECT EXISTS(
  SELECT 1
  FROM testagram_local.stories st
  JOIN testagram_local.accounts author ON author.user_id=st.author_id
  WHERE st.media_key=$1 AND st.author_id=$2::uuid
    AND st.status='active' AND st.deleted_at IS NULL AND st.expires_at>now()
    AND author.account_status='active'
    AND NOT testagram_local.social_moderation_action_active('account',author.user_id,'suspend_account')
    AND NOT testagram_local.social_moderation_action_active('story',st.id,'remove_content')
    AND (
      st.author_id=$3::uuid
      OR (
        (
          (st.visibility='public' AND NOT author.protected_account)
          OR (st.visibility='followers' AND EXISTS(
            SELECT 1 FROM testagram_local.follows f
            WHERE f.follower_id=$3::uuid AND f.following_id=st.author_id AND f.status='accepted'
          ))
        )
        AND (
          (NOT testagram_local.social_moderation_action_active('account',author.user_id,'limit_reach')
           AND NOT testagram_local.social_moderation_action_active('story',st.id,'limit_reach'))
          OR EXISTS(
            SELECT 1 FROM testagram_local.follows f
            WHERE f.follower_id=$3::uuid AND f.following_id=st.author_id AND f.status='accepted'
          )
        )
      )
    )
    AND NOT EXISTS(
      SELECT 1 FROM testagram_local.blocks b
      WHERE (b.blocker_id=$3::uuid AND b.blocked_id=st.author_id)
         OR (b.blocker_id=st.author_id AND b.blocked_id=$3::uuid)
    )
)`

const socialStoryVisibleSQL = `
SELECT EXISTS(
  SELECT 1
  FROM testagram_local.stories st
  JOIN testagram_local.accounts author ON author.user_id=st.author_id
  WHERE st.id=$1::uuid AND st.status='active' AND st.deleted_at IS NULL
    AND st.expires_at>now() AND author.account_status='active'
    AND NOT testagram_local.social_moderation_action_active('account',author.user_id,'suspend_account')
    AND NOT testagram_local.social_moderation_action_active('story',st.id,'remove_content')
    AND (
      st.author_id=$2::uuid
      OR (
        (
          (st.visibility='public' AND NOT author.protected_account)
          OR (st.visibility='followers' AND EXISTS(
            SELECT 1 FROM testagram_local.follows f
            WHERE f.follower_id=$2::uuid AND f.following_id=st.author_id AND f.status='accepted'
          ))
        )
        AND (
          (NOT testagram_local.social_moderation_action_active('account',author.user_id,'limit_reach')
           AND NOT testagram_local.social_moderation_action_active('story',st.id,'limit_reach'))
          OR EXISTS(
            SELECT 1 FROM testagram_local.follows f
            WHERE f.follower_id=$2::uuid AND f.following_id=st.author_id AND f.status='accepted'
          )
        )
      )
    )
    AND NOT EXISTS(
      SELECT 1 FROM testagram_local.blocks b
      WHERE (b.blocker_id=$2::uuid AND b.blocked_id=st.author_id)
         OR (b.blocker_id=st.author_id AND b.blocked_id=$2::uuid)
    )
)`

func socialStoryVisibleWithLock(ctx context.Context, tx pgx.Tx, storyID, viewerID string) (bool, string, error) {
	var authorID string
	if err := tx.QueryRow(ctx, `SELECT author_id::text FROM testagram_local.stories
		WHERE id=$1::uuid AND status='active' AND deleted_at IS NULL AND expires_at>now()`, storyID).Scan(&authorID); err != nil {
		return false, "", err
	}
	rows, err := tx.Query(ctx, `SELECT user_id::text,account_status
		FROM testagram_local.accounts
		WHERE user_id IN ($1::uuid,$2::uuid)
		ORDER BY user_id FOR SHARE`, viewerID, authorID)
	if err != nil {
		return false, authorID, err
	}
	expectedLocked := 2
	if viewerID == authorID {
		expectedLocked = 1
	}
	locked := 0
	for rows.Next() {
		var userID, accountStatus string
		if err := rows.Scan(&userID, &accountStatus); err != nil {
			rows.Close()
			return false, authorID, err
		}
		if accountStatus != "active" {
			rows.Close()
			return false, authorID, nil
		}
		locked++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, authorID, err
	}
	rows.Close()
	if locked != expectedLocked {
		return false, authorID, nil
	}
	var visible bool
	if err := tx.QueryRow(ctx, socialStoryVisibleSQL, storyID, viewerID).Scan(&visible); err != nil {
		return false, authorID, err
	}
	return visible, authorID, nil
}

// socialStoryMediaVisibleAtDelivery rechecks the current story audience at the
// trusted CDN origin. A viewer assertion is short-lived, but a block, follow
// removal, story deletion or expiry can happen after it was minted. Rechecking
// here prevents a still-unexpired assertion from outliving the product policy.
func (s *service) socialStoryMediaVisibleAtDelivery(ctx context.Context, mediaKey, ownerID, viewerID string) (bool, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(context.Background())

	rows, err := tx.Query(ctx, `SELECT id::text FROM testagram_local.stories
		WHERE media_key=$1 AND author_id=$2::uuid AND status='active'
		  AND deleted_at IS NULL AND expires_at>now()
		ORDER BY created_at DESC,id DESC`, mediaKey, ownerID)
	if err != nil {
		return false, err
	}
	var storyIDs []string
	for rows.Next() {
		var storyID string
		if err := rows.Scan(&storyID); err != nil {
			rows.Close()
			return false, err
		}
		storyIDs = append(storyIDs, storyID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()

	for _, storyID := range storyIDs {
		visible, authorID, visibilityErr := socialStoryVisibleWithLock(ctx, tx, storyID, viewerID)
		if visibilityErr != nil {
			return false, visibilityErr
		}
		if authorID == ownerID && visible {
			if err := tx.Commit(ctx); err != nil {
				return false, err
			}
			return true, nil
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return false, nil
}

func normalizeSocialDraftPayload(in *socialDraftPayload) bool {
	in.Content = strings.TrimSpace(in.Content)
	in.Visibility = strings.ToLower(strings.TrimSpace(in.Visibility))
	if in.Visibility == "" {
		in.Visibility = "public"
	}
	if len([]rune(in.Content)) > 10000 || len(in.MediaKeys) > 16 {
		return false
	}
	if in.Visibility != "public" && in.Visibility != "followers" && in.Visibility != "private" {
		return false
	}
	if in.PollPayload == nil {
		in.PollPayload = map[string]any{}
	}
	seen := make(map[string]struct{}, len(in.MediaKeys))
	for i, key := range in.MediaKeys {
		key = strings.TrimSpace(key)
		if key == "" || len(key) > 512 {
			return false
		}
		if _, ok := seen[key]; ok {
			return false
		}
		seen[key] = struct{}{}
		in.MediaKeys[i] = key
	}
	return true
}

func (s *service) validateDraftMediaKeys(ctx context.Context, userID string, keys []string) bool {
	if len(keys) == 0 {
		return true
	}
	var count int
	err := s.db.QueryRow(ctx, `
SELECT count(*) FROM testagram_media.assets
WHERE object_key=ANY($1::text[]) AND owner_id=$2::uuid AND status='ready'`, keys, userID).Scan(&count)
	return err == nil && count == len(keys)
}

func (s *service) socialDraftsList(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	rows, err := s.db.Query(r.Context(), `
SELECT id::text,content,visibility,media_keys,poll_payload,client_draft_id,created_at,updated_at
FROM testagram_local.post_drafts
WHERE author_id=$1::uuid
ORDER BY updated_at DESC,id DESC
LIMIT 100`, uid)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("DRAFTS_UNAVAILABLE", "Drafts could not be loaded", rid))
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, content, visibility, clientDraftID string
		var mediaKeys, pollPayload []byte
		var createdAt, updatedAt time.Time
		if err := rows.Scan(&id, &content, &visibility, &mediaKeys, &pollPayload, &clientDraftID, &createdAt, &updatedAt); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("DRAFTS_UNAVAILABLE", "Draft data could not be decoded", rid))
			return
		}
		items = append(items, map[string]any{"id": id, "content": content, "visibility": visibility, "media_keys": json.RawMessage(mediaKeys), "poll_payload": json.RawMessage(pollPayload), "client_draft_id": clientDraftID, "created_at": createdAt, "updated_at": updatedAt})
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("DRAFTS_UNAVAILABLE", "Drafts could not be loaded", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}, "error": nil, "request_id": rid})
}

func (s *service) socialDraftCreate(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_draft_write", 60) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input socialDraftCreateInput
	if err := decoder.Decode(&input); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_DRAFT", "Draft payload is invalid", rid))
		return
	}
	input.ClientDraftID = strings.TrimSpace(input.ClientDraftID)
	payload := socialDraftPayload{Content: input.Content, Visibility: input.Visibility, MediaKeys: input.MediaKeys, PollPayload: input.PollPayload}
	if len(input.ClientDraftID) < 8 || len(input.ClientDraftID) > 128 || !normalizeSocialDraftPayload(&payload) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_DRAFT", "Draft content, visibility or client_draft_id is invalid", rid))
		return
	}
	if !s.validateDraftMediaKeys(r.Context(), uid, payload.MediaKeys) {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("DRAFT_MEDIA_UNAVAILABLE", "Every draft media object must be ready and owned by the authenticated account", rid))
		return
	}
	mediaJSON, _ := json.Marshal(payload.MediaKeys)
	pollJSON, _ := json.Marshal(payload.PollPayload)
	if len(mediaJSON) > 16384 || len(pollJSON) > 8192 {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_DRAFT", "Draft media or poll data exceeds its storage limit", rid))
		return
	}
	var id string
	var createdAt, updatedAt time.Time
	err := s.db.QueryRow(r.Context(), `
INSERT INTO testagram_local.post_drafts(author_id,content,visibility,media_keys,poll_payload,client_draft_id)
VALUES($1::uuid,$2,$3,$4::jsonb,$5::jsonb,$6)
ON CONFLICT(author_id,client_draft_id) DO UPDATE
SET content=EXCLUDED.content,visibility=EXCLUDED.visibility,media_keys=EXCLUDED.media_keys,
    poll_payload=EXCLUDED.poll_payload,updated_at=now()
RETURNING id::text,created_at,updated_at`,
		uid, payload.Content, payload.Visibility, string(mediaJSON), string(pollJSON), input.ClientDraftID,
	).Scan(&id, &createdAt, &updatedAt)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("DRAFT_SAVE_FAILED", "Draft could not be saved", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": id, "client_draft_id": input.ClientDraftID, "created_at": createdAt, "updated_at": updatedAt}, "error": nil, "request_id": rid})
}

func (s *service) socialDraftRead(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("draft_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("DRAFT_NOT_FOUND", "Draft was not found", rid))
		return
	}
	var content, visibility, clientDraftID string
	var mediaKeys, pollPayload []byte
	var createdAt, updatedAt time.Time
	err := s.db.QueryRow(r.Context(), `
SELECT content,visibility,media_keys,poll_payload,client_draft_id,created_at,updated_at
FROM testagram_local.post_drafts
WHERE id=$1::uuid AND author_id=$2::uuid`, id, uid).Scan(
		&content, &visibility, &mediaKeys, &pollPayload, &clientDraftID, &createdAt, &updatedAt,
	)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errorBody("DRAFT_NOT_FOUND", "Draft was not found", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": id, "content": content, "visibility": visibility, "media_keys": json.RawMessage(mediaKeys), "poll_payload": json.RawMessage(pollPayload), "client_draft_id": clientDraftID, "created_at": createdAt, "updated_at": updatedAt}, "error": nil, "request_id": rid})
}

func (s *service) socialDraftUpdate(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_draft_write", 60) {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("draft_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("DRAFT_NOT_FOUND", "Draft was not found", rid))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input socialDraftPayload
	if err := decoder.Decode(&input); err != nil || decoder.Decode(&struct{}{}) != io.EOF || !normalizeSocialDraftPayload(&input) {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_DRAFT", "Draft payload is invalid", rid))
		return
	}
	if !s.validateDraftMediaKeys(r.Context(), uid, input.MediaKeys) {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("DRAFT_MEDIA_UNAVAILABLE", "Every draft media object must be ready and owned by the authenticated account", rid))
		return
	}
	mediaJSON, _ := json.Marshal(input.MediaKeys)
	pollJSON, _ := json.Marshal(input.PollPayload)
	if len(mediaJSON) > 16384 || len(pollJSON) > 8192 {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_DRAFT", "Draft media or poll data exceeds its storage limit", rid))
		return
	}
	tag, err := s.db.Exec(r.Context(), `
UPDATE testagram_local.post_drafts
SET content=$3,visibility=$4,media_keys=$5::jsonb,poll_payload=$6::jsonb,updated_at=now()
WHERE id=$1::uuid AND author_id=$2::uuid`, id, uid, input.Content, input.Visibility, string(mediaJSON), string(pollJSON))
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("DRAFT_SAVE_FAILED", "Draft could not be saved", rid))
		return
	}
	if tag.RowsAffected() != 1 {
		writeJSON(w, http.StatusNotFound, errorBody("DRAFT_NOT_FOUND", "Draft was not found", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": id, "updated": true}, "error": nil, "request_id": rid})
}

func (s *service) socialDraftDelete(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_draft_write", 60) {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("draft_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("DRAFT_NOT_FOUND", "Draft was not found", rid))
		return
	}
	tag, err := s.db.Exec(r.Context(), `DELETE FROM testagram_local.post_drafts WHERE id=$1::uuid AND author_id=$2::uuid`, id, uid)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("DRAFT_DELETE_FAILED", "Draft could not be deleted", rid))
		return
	}
	if tag.RowsAffected() != 1 {
		writeJSON(w, http.StatusNotFound, errorBody("DRAFT_NOT_FOUND", "Draft was not found", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": id, "deleted": true}, "error": nil, "request_id": rid})
}

func (s *service) socialStoriesList(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	rows, err := s.db.Query(r.Context(), `
SELECT st.id::text,st.author_id::text,st.media_key,st.media_type,st.caption,st.visibility,st.created_at,st.expires_at
FROM testagram_local.stories st
JOIN testagram_local.accounts author ON author.user_id=st.author_id
WHERE st.status='active' AND st.deleted_at IS NULL AND st.expires_at>now()
  AND author.account_status='active'
  AND NOT testagram_local.social_moderation_action_active('account',author.user_id,'suspend_account')
  AND NOT testagram_local.social_moderation_action_active('story',st.id,'remove_content')
  AND (
    st.author_id=$1::uuid
    OR (
      (
        (st.visibility='public' AND NOT author.protected_account)
        OR (st.visibility='followers' AND EXISTS(
          SELECT 1 FROM testagram_local.follows f
          WHERE f.follower_id=$1::uuid AND f.following_id=st.author_id AND f.status='accepted'
        ))
      )
      AND (
        (NOT testagram_local.social_moderation_action_active('account',author.user_id,'limit_reach')
         AND NOT testagram_local.social_moderation_action_active('story',st.id,'limit_reach'))
        OR EXISTS(
          SELECT 1 FROM testagram_local.follows f
          WHERE f.follower_id=$1::uuid AND f.following_id=st.author_id AND f.status='accepted'
        )
      )
    )
  )
  AND NOT EXISTS(
    SELECT 1 FROM testagram_local.blocks b
    WHERE (b.blocker_id=$1::uuid AND b.blocked_id=st.author_id)
       OR (b.blocker_id=st.author_id AND b.blocked_id=$1::uuid)
  )
ORDER BY st.created_at DESC,st.id DESC
LIMIT 100`, uid)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORIES_UNAVAILABLE", "Stories could not be loaded", rid))
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, authorID, mediaKey, mediaType, caption, visibility string
		var createdAt, expiresAt time.Time
		if err := rows.Scan(&id, &authorID, &mediaKey, &mediaType, &caption, &visibility, &createdAt, &expiresAt); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("STORIES_UNAVAILABLE", "Story data could not be decoded", rid))
			return
		}
		items = append(items, map[string]any{"id": id, "author_id": authorID, "media_key": mediaKey, "media_type": mediaType, "caption": caption, "visibility": visibility, "created_at": createdAt, "expires_at": expiresAt})
	}
	if err := rows.Err(); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORIES_UNAVAILABLE", "Stories could not be loaded", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}, "error": nil, "request_id": rid})
}

func (s *service) existingSocialStory(ctx context.Context, userID string, input socialStoryCreateInput) (string, string, time.Time, time.Time, bool, bool, error) {
	var id, mediaKey, mediaType, caption, visibility string
	var createdAt, expiresAt time.Time
	err := s.db.QueryRow(ctx, `SELECT id::text,media_key,media_type,caption,visibility,created_at,expires_at
		FROM testagram_local.stories
		WHERE author_id=$1::uuid AND client_story_id=$2`, userID, input.ClientStoryID).Scan(
		&id, &mediaKey, &mediaType, &caption, &visibility, &createdAt, &expiresAt,
	)
	if err == pgx.ErrNoRows {
		return "", "", time.Time{}, time.Time{}, false, false, nil
	}
	if err != nil {
		return "", "", time.Time{}, time.Time{}, false, false, err
	}
	conflict := mediaKey != input.MediaKey || caption != input.Caption || visibility != input.Visibility
	return id, mediaType, createdAt, expiresAt, true, conflict, nil
}

func validStoryMediaKey(userID, key string) bool {
	parts := strings.Split(key, "/")
	if len(parts) != 3 || parts[0] != "users" || parts[1] != userID || len(parts[2]) != 32 {
		return false
	}
	for _, char := range parts[2] {
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f')) {
			return false
		}
	}
	return true
}

func (s *service) socialStoryCreate(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_story_write", 30) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input socialStoryCreateInput
	if err := decoder.Decode(&input); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_STORY", "Story payload is invalid", rid))
		return
	}
	input.ClientStoryID = strings.TrimSpace(input.ClientStoryID)
	input.MediaKey = strings.TrimSpace(input.MediaKey)
	input.Caption = strings.TrimSpace(input.Caption)
	input.Visibility = strings.ToLower(strings.TrimSpace(input.Visibility))
	if input.Visibility == "" {
		input.Visibility = "followers"
	}
	if len(input.ClientStoryID) < 8 || len(input.ClientStoryID) > 128 ||
		!validStoryMediaKey(uid, input.MediaKey) || len([]rune(input.Caption)) > 1000 {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_STORY", "Story media key or caption is invalid", rid))
		return
	}
	if input.Visibility == "close_friends" {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("CLOSE_FRIENDS_NOT_CONFIGURED", "Close-friends story visibility is unavailable until close-friends membership is configured", rid))
		return
	}
	if input.Visibility != "public" && input.Visibility != "followers" {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_STORY_VISIBILITY", "Story visibility must be public or followers", rid))
		return
	}
	if id, mediaType, createdAt, expiresAt, found, conflict, err := s.existingSocialStory(r.Context(), uid, input); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_CREATE_FAILED", "Story idempotency could not be checked", rid))
		return
	} else if found {
		if conflict {
			writeJSON(w, http.StatusConflict, errorBody("STORY_IDEMPOTENCY_CONFLICT", "This client_story_id was already used with different story content", rid))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": id, "client_story_id": input.ClientStoryID, "author_id": uid, "media_key": input.MediaKey, "media_type": mediaType, "caption": input.Caption, "visibility": input.Visibility, "created_at": createdAt, "expires_at": expiresAt, "idempotent_replay": true}, "error": nil, "request_id": rid})
		return
	}
	if input.Caption != "" {
		if s.moderation == nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_MODERATION_UNAVAILABLE", "Story publishing is paused because text moderation is not configured", rid))
			return
		}
		moderationCtx, cancelModeration := context.WithTimeout(r.Context(), 12*time.Second)
		moderation, moderationErr := s.moderation.Analyze(moderationCtx, input.Caption)
		cancelModeration()
		if moderationErr != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_MODERATION_UNAVAILABLE", "Story moderation is unavailable; no story was published", rid))
			return
		}
		if moderation.Action != "pass" {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"ok": false, "data": moderation, "error": map[string]string{"code": "STORY_REQUIRES_REVIEW", "message": moderation.Reason}, "request_id": rid})
			return
		}
	}
	var mediaVisibility, contentType, storageProvider string
	err := s.db.QueryRow(r.Context(), `
SELECT visibility,content_type,storage_provider
FROM testagram_media.assets
WHERE object_key=$1 AND owner_id=$2::uuid AND status='ready'`, input.MediaKey, uid).Scan(&mediaVisibility, &contentType, &storageProvider)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("STORY_MEDIA_UNAVAILABLE", "Story media must be a ready object owned by the authenticated account", rid))
		return
	}
	mediaType := ""
	if strings.HasPrefix(strings.ToLower(contentType), "image/") {
		mediaType = "image"
	} else if strings.HasPrefix(strings.ToLower(contentType), "video/") {
		mediaType = "video"
	} else {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("STORY_MEDIA_TYPE_UNSUPPORTED", "Stories support image and video media only", rid))
		return
	}
	if mediaVisibility != "private" {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("STORY_MEDIA_VISIBILITY_MISMATCH", "Story media must remain private so story expiry and audience visibility cannot be bypassed by a public object URL", rid))
		return
	}
	if storageProvider != "data-centre" {
		writeJSON(w, http.StatusUnprocessableEntity, errorBody("STORY_MEDIA_PROVIDER_UNSUPPORTED", "Story media must use the Data Centre private delivery path so viewer authorization can be enforced", rid))
		return
	}
	var id string
	var createdAt, expiresAt time.Time
	err = s.db.QueryRow(r.Context(), `
INSERT INTO testagram_local.stories(author_id,media_key,media_type,caption,visibility,expires_at,client_story_id)
VALUES($1::uuid,$2,$3,$4,$5,now()+interval '24 hours',$6)
ON CONFLICT(author_id,client_story_id) WHERE client_story_id IS NOT NULL DO NOTHING
RETURNING id::text,created_at,expires_at`, uid, input.MediaKey, mediaType, input.Caption, input.Visibility, input.ClientStoryID).Scan(&id, &createdAt, &expiresAt)
	if err == pgx.ErrNoRows {
		if existingID, existingMediaType, existingCreated, existingExpires, found, conflict, lookupErr := s.existingSocialStory(r.Context(), uid, input); lookupErr == nil && found && !conflict {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": existingID, "client_story_id": input.ClientStoryID, "author_id": uid, "media_key": input.MediaKey, "media_type": existingMediaType, "caption": input.Caption, "visibility": input.Visibility, "created_at": existingCreated, "expires_at": existingExpires, "idempotent_replay": true}, "error": nil, "request_id": rid})
			return
		} else if lookupErr == nil && found && conflict {
			writeJSON(w, http.StatusConflict, errorBody("STORY_IDEMPOTENCY_CONFLICT", "This client_story_id was already used with different story content", rid))
			return
		}
	}
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_CREATE_FAILED", "Story could not be created", rid))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "data": map[string]any{"id": id, "client_story_id": input.ClientStoryID, "author_id": uid, "media_key": input.MediaKey, "media_type": mediaType, "caption": input.Caption, "visibility": input.Visibility, "created_at": createdAt, "expires_at": expiresAt}, "error": nil, "request_id": rid})
}

func (s *service) socialStoryRead(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("story_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	var authorID, mediaKey, mediaType, caption, visibility string
	var createdAt, expiresAt time.Time
	err := s.db.QueryRow(r.Context(), `
SELECT st.author_id::text,st.media_key,st.media_type,st.caption,st.visibility,st.created_at,st.expires_at
FROM testagram_local.stories st
JOIN testagram_local.accounts author ON author.user_id=st.author_id
WHERE st.id=$1::uuid AND st.status='active' AND st.deleted_at IS NULL AND st.expires_at>now()
  AND author.account_status='active'
  AND NOT testagram_local.social_moderation_action_active('account',author.user_id,'suspend_account')
  AND NOT testagram_local.social_moderation_action_active('story',st.id,'remove_content')
  AND (
    st.author_id=$2::uuid
    OR (
      (
        (st.visibility='public' AND NOT author.protected_account)
        OR (st.visibility='followers' AND EXISTS(
          SELECT 1 FROM testagram_local.follows f
          WHERE f.follower_id=$2::uuid AND f.following_id=st.author_id AND f.status='accepted'
        ))
      )
      AND (
        (NOT testagram_local.social_moderation_action_active('account',author.user_id,'limit_reach')
         AND NOT testagram_local.social_moderation_action_active('story',st.id,'limit_reach'))
        OR EXISTS(
          SELECT 1 FROM testagram_local.follows f
          WHERE f.follower_id=$2::uuid AND f.following_id=st.author_id AND f.status='accepted'
        )
      )
    )
  )
  AND NOT EXISTS(
    SELECT 1 FROM testagram_local.blocks b
    WHERE (b.blocker_id=$2::uuid AND b.blocked_id=st.author_id)
       OR (b.blocker_id=st.author_id AND b.blocked_id=$2::uuid)
  )`, id, uid).Scan(
		&authorID, &mediaKey, &mediaType, &caption, &visibility, &createdAt, &expiresAt,
	)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": id, "author_id": authorID, "media_key": mediaKey, "media_type": mediaType, "caption": caption, "visibility": visibility, "created_at": createdAt, "expires_at": expiresAt}, "error": nil, "request_id": rid})
}

func (s *service) socialStoryView(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_story_view", 120) {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("story_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_VIEW_FAILED", "Story view could not be recorded", rid))
		return
	}
	defer tx.Rollback(context.Background())
	visible, authorID, visibilityErr := socialStoryVisibleWithLock(r.Context(), tx, id, uid)
	if visibilityErr != nil || !visible {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	if authorID == uid {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"viewed": false, "is_owner": true}, "error": nil, "request_id": rid})
		return
	}
	_, err = tx.Exec(r.Context(), `
INSERT INTO testagram_local.story_views(story_id,viewer_id)
VALUES($1::uuid,$2::uuid) ON CONFLICT(story_id,viewer_id) DO NOTHING`, id, uid)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_VIEW_FAILED", "Story view could not be recorded", rid))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_VIEW_FAILED", "Story view could not be recorded", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"viewed": true}, "error": nil, "request_id": rid})
}

func (s *service) socialStoryReact(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_story_reaction", 60) {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("story_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input socialStoryReactionInput
	if err := decoder.Decode(&input); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_STORY_REACTION", "Story reaction is invalid", rid))
		return
	}
	input.Reaction = strings.TrimSpace(input.Reaction)
	if len([]rune(input.Reaction)) < 1 || len([]rune(input.Reaction)) > 32 {
		writeJSON(w, http.StatusBadRequest, errorBody("INVALID_STORY_REACTION", "Story reaction is invalid", rid))
		return
	}
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_REACTION_FAILED", "Story reaction could not be saved", rid))
		return
	}
	defer tx.Rollback(context.Background())
	visible, authorID, visibilityErr := socialStoryVisibleWithLock(r.Context(), tx, id, uid)
	if visibilityErr != nil || !visible {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	if authorID == uid {
		writeJSON(w, http.StatusBadRequest, errorBody("STORY_SELF_REACTION", "You cannot react to your own story", rid))
		return
	}
	_, err = tx.Exec(r.Context(), `
INSERT INTO testagram_local.story_reactions(story_id,user_id,reaction)
VALUES($1::uuid,$2::uuid,$3)
ON CONFLICT(story_id,user_id) DO UPDATE SET reaction=EXCLUDED.reaction,created_at=now()`, id, uid, input.Reaction)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_REACTION_FAILED", "Story reaction could not be saved", rid))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_REACTION_FAILED", "Story reaction could not be saved", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"story_id": id, "reaction": input.Reaction}, "error": nil, "request_id": rid})
}

func (s *service) socialStoryUnreact(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_story_reaction", 60) {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("story_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	tx, err := s.db.Begin(r.Context())
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_REACTION_FAILED", "Story reaction could not be removed", rid))
		return
	}
	defer tx.Rollback(context.Background())
	visible, _, visibilityErr := socialStoryVisibleWithLock(r.Context(), tx, id, uid)
	if visibilityErr != nil || !visible {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	tag, err := tx.Exec(r.Context(), `
DELETE FROM testagram_local.story_reactions
WHERE story_id=$1::uuid AND user_id=$2::uuid`, id, uid)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_REACTION_FAILED", "Story reaction could not be removed", rid))
		return
	}
	if tag.RowsAffected() == 0 {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_REACTION_NOT_FOUND", "Story reaction was not found", rid))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_REACTION_FAILED", "Story reaction could not be removed", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"story_id": id, "removed": true}, "error": nil, "request_id": rid})
}

func (s *service) socialStoryDelete(w http.ResponseWriter, r *http.Request) {
	uid, rid, ok := s.socialAuth(w, r)
	if !ok {
		return
	}
	if !s.socialWriteAllowed(w, r, uid, rid, "social_story_delete", 30) {
		return
	}
	id := strings.ToLower(strings.TrimSpace(r.PathValue("story_id")))
	if !socialUUIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	tag, err := s.db.Exec(r.Context(), `
UPDATE testagram_local.stories
SET status='deleted',deleted_at=now()
WHERE id=$1::uuid AND author_id=$2::uuid AND status='active' AND deleted_at IS NULL`, id, uid)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("STORY_DELETE_FAILED", "Story could not be deleted", rid))
		return
	}
	if tag.RowsAffected() != 1 {
		writeJSON(w, http.StatusNotFound, errorBody("STORY_NOT_FOUND", "Story was not found", rid))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"id": id, "deleted": true}, "error": nil, "request_id": rid})
}
