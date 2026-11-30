package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
)

const maxPushTokenBytes = 4096

type pushDeviceRegistration struct {
	Platform string `json:"platform"`
	Provider string `json:"provider"`
	Token    string `json:"token"`
}

func pushTokenAEAD() (cipher.AEAD, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(env("TESTAGRAM_PUSH_TOKEN_ENCRYPTION_KEY", "")))
	if err != nil || len(raw) != 32 {
		return nil, errors.New("TESTAGRAM_PUSH_TOKEN_ENCRYPTION_KEY must be 64 hexadecimal characters")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func validPushDeviceRegistration(input pushDeviceRegistration) bool {
	if input.Platform != "android" && input.Platform != "ios" {
		return false
	}
	if (input.Platform == "android" && input.Provider != "fcm") ||
		(input.Platform == "ios" && input.Provider != "apns" && input.Provider != "fcm") {
		return false
	}
	token := input.Token
	if token != strings.TrimSpace(token) || len(token) < 32 || len(token) > maxPushTokenBytes {
		return false
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// pushDevices exposes only device metadata. Raw provider tokens are write-only
// API inputs and are never returned to the client or included in logs.
func (s *service) pushDevices(w http.ResponseWriter, r *http.Request) {
	userID, requestID, ok := s.socialAuth(w, r)
	if !ok {
		return
	}

	switch r.Method {
	case http.MethodGet:
		rows, err := s.db.Query(r.Context(), `
			SELECT id::text,platform,provider,enabled,last_seen_at
			FROM testagram_local.push_devices
			WHERE user_id=$1
			ORDER BY last_seen_at DESC,id
		`, userID)
		if err != nil {
			log.Printf("push device list query failed: %v", err)
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_LIST_UNAVAILABLE", "Push devices could not be loaded", requestID))
			return
		}
		defer rows.Close()
		devices := make([]map[string]any, 0)
		for rows.Next() {
			var id, platform, provider string
			var enabled bool
			var lastSeen any
			if err := rows.Scan(&id, &platform, &provider, &enabled, &lastSeen); err != nil {
				log.Printf("push device list scan failed: %v", err)
				writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_LIST_UNAVAILABLE", "Push devices could not be loaded", requestID))
				return
			}
			devices = append(devices, map[string]any{
				"id": id, "platform": platform, "provider": provider,
				"enabled": enabled, "last_seen_at": lastSeen,
			})
		}
		if err := rows.Err(); err != nil {
			log.Printf("push device list iteration failed: %v", err)
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_LIST_UNAVAILABLE", "Push devices could not be loaded", requestID))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"devices": devices}, "error": nil, "request_id": requestID})

	case http.MethodPost:
		var input pushDeviceRegistration
		if err := decodeMediaJSON(w, r, &input); err != nil || !validPushDeviceRegistration(input) {
			writeJSON(w, http.StatusBadRequest, errorBody("INVALID_PUSH_DEVICE", "A valid platform, provider and device token are required", requestID))
			return
		}
		allowed, err := s.socialRateLimit(r.Context(), userID, "push_device_register", 10)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_RATE_LIMIT_UNAVAILABLE", "Device registration is temporarily unavailable", requestID))
			return
		}
		if !allowed {
			writeJSON(w, http.StatusTooManyRequests, errorBody("PUSH_DEVICE_RATE_LIMITED", "Too many device registration attempts", requestID))
			return
		}
		aead, err := pushTokenAEAD()
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_ENCRYPTION_UNAVAILABLE", "Secure device registration is not configured", requestID))
			return
		}
		token := input.Token
		tokenHash := sha256.Sum256([]byte(input.Provider + ":" + token))
		nonce := make([]byte, aead.NonceSize())
		if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_ENCRYPTION_UNAVAILABLE", "Secure device registration is temporarily unavailable", requestID))
			return
		}
		ciphertext := aead.Seal(nil, nonce, []byte(token), []byte(userID))
		tx, err := s.db.Begin(r.Context())
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_REGISTER_FAILED", "Push device could not be registered", requestID))
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(r.Context(), "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", userID); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_REGISTER_FAILED", "Push device could not be registered", requestID))
			return
		}
		// Revalidate after acquiring the same per-account lock as logout-all.
		currentUserID, currentRequestID, authenticated := s.socialAuth(w, r)
		if !authenticated {
			return
		}
		if currentUserID != userID {
			writeJSON(w, http.StatusUnauthorized, errorBody("AUTH_REQUIRED", "A valid authenticated session is required", currentRequestID))
			return
		}
		var deviceID string
		err = tx.QueryRow(r.Context(), `
			INSERT INTO testagram_local.push_devices(
				user_id,platform,provider,token_hash,token_ciphertext,token_nonce,enabled,last_seen_at,updated_at
			) VALUES($1,$2,$3,$4,$5,$6,TRUE,now(),now())
			ON CONFLICT(token_hash) DO UPDATE SET
				user_id=EXCLUDED.user_id,
				platform=EXCLUDED.platform,provider=EXCLUDED.provider,
				token_ciphertext=EXCLUDED.token_ciphertext,token_nonce=EXCLUDED.token_nonce,
				enabled=TRUE,last_seen_at=now(),updated_at=now()
			WHERE testagram_local.push_devices.user_id=EXCLUDED.user_id
			   OR (testagram_local.push_devices.enabled=FALSE
			       AND octet_length(testagram_local.push_devices.token_ciphertext)=0
			       AND octet_length(testagram_local.push_devices.token_nonce)=0)
			RETURNING id::text
		`, userID, input.Platform, input.Provider, tokenHash[:], ciphertext, nonce).Scan(&deviceID)
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusConflict, errorBody("PUSH_DEVICE_OWNERSHIP_CONFLICT", "This device token is already registered to another account", requestID))
			return
		}
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_REGISTER_FAILED", "Push device could not be registered", requestID))
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_REGISTER_FAILED", "Push device could not be registered", requestID))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "data": map[string]any{"id": deviceID, "platform": input.Platform, "provider": input.Provider, "enabled": true},
			"error": nil, "request_id": requestID,
		})

	case http.MethodDelete:
		deviceID := r.PathValue("device_id")
		if !socialUUIDPattern.MatchString(deviceID) {
			writeJSON(w, http.StatusBadRequest, errorBody("INVALID_PUSH_DEVICE_ID", "A valid device_id is required", requestID))
			return
		}
		tag, err := s.db.Exec(r.Context(), `
			UPDATE testagram_local.push_devices
			SET enabled=FALSE,token_ciphertext='',token_nonce='',updated_at=now()
			WHERE id=$1::uuid AND user_id=$2 AND enabled=TRUE
		`, deviceID, userID)
		if err != nil {
			writeJSON(w, http.StatusServiceUnavailable, errorBody("PUSH_DEVICE_REVOKE_FAILED", "Push device could not be revoked", requestID))
			return
		}
		if tag.RowsAffected() == 0 {
			writeJSON(w, http.StatusNotFound, errorBody("PUSH_DEVICE_NOT_FOUND", "Push device was not found", requestID))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"revoked": true}, "error": nil, "request_id": requestID})

	default:
		w.Header().Set("Allow", "GET, POST, DELETE, OPTIONS")
		writeJSON(w, http.StatusMethodNotAllowed, errorBody("METHOD_NOT_ALLOWED", "GET, POST or DELETE required", requestID))
	}
}
