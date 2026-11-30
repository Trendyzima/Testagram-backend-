package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	pushAttemptLimit = 8
	pushBatchLimit   = 40
	pushLeaseSeconds = 45
)

type fcmServiceAccount struct {
	ProjectID    string `json:"project_id"`
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
}

type apnsProviderConfig struct {
	TeamID     string
	KeyID      string
	Topic      string
	PrivateKey *ecdsa.PrivateKey
	Host       string
}

type pushDeliveryWorker struct {
	db              *pgxpool.Pool
	aead            cipher.AEAD
	http            *http.Client
	fcm             fcmServiceAccount
	fcmKey          *rsa.PrivateKey
	apns            apnsProviderConfig
	fcmMu           sync.Mutex
	fcmToken        string
	fcmTokenExpiry  time.Time
	apnsMu          sync.Mutex
	apnsToken       string
	apnsTokenExpiry time.Time
}

type pushAttempt struct {
	ID         string
	DeliveryID string
	DeviceID   string
	UserID     string
	EventID    string
	EventType  string
	Provider   string
	Platform   string
	Ciphertext []byte
	Nonce      []byte
	LeaseToken string
	Attempts   int
}

type pushOutcome struct {
	MessageID    string
	ErrorCode    string
	Retryable    bool
	InvalidToken bool
	Uncertain    bool
}

func newPushDeliveryWorker(db *pgxpool.Pool) (*pushDeliveryWorker, error) {
	if db == nil {
		return nil, errors.New("push delivery requires the Backend database")
	}
	var schemaReady bool
	if err := db.QueryRow(context.Background(), `
		SELECT to_regclass('testagram_local.notification_push_attempts') IS NOT NULL
		   AND to_regclass('testagram_local.notification_deliveries') IS NOT NULL
		   AND to_regclass('testagram_local.notification_events') IS NOT NULL
		   AND to_regclass('testagram_local.push_devices') IS NOT NULL
		   AND to_regclass('testagram_local.notification_preferences') IS NOT NULL
	`).Scan(&schemaReady); err != nil || !schemaReady {
		return nil, errors.New("notification push schema is not installed; apply the approved push-attempt migration first")
	}
	aead, err := pushTokenAEAD()
	if err != nil {
		return nil, err
	}
	var account fcmServiceAccount
	if err := json.Unmarshal([]byte(strings.TrimSpace(env("TESTAGRAM_FCM_SERVICE_ACCOUNT_JSON", ""))), &account); err != nil {
		return nil, errors.New("TESTAGRAM_FCM_SERVICE_ACCOUNT_JSON must contain valid FCM service-account JSON")
	}
	if account.ProjectID == "" || account.ClientEmail == "" || account.PrivateKey == "" {
		return nil, errors.New("FCM project_id, client_email and private_key are required")
	}
	fcmKey, err := parsePushRSAPrivateKey(account.PrivateKey)
	if err != nil {
		return nil, errors.New("FCM service-account private key is invalid")
	}
	apns, err := loadAPNSProviderConfig(
		env("TESTAGRAM_APNS_TEAM_ID", ""),
		env("TESTAGRAM_APNS_KEY_ID", ""),
		env("TESTAGRAM_APNS_TOPIC", ""),
		env("TESTAGRAM_APNS_PRIVATE_KEY", ""),
		strings.EqualFold(env("TESTAGRAM_APNS_USE_SANDBOX", "false"), "true"),
	)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout:       12 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &pushDeliveryWorker{db: db, aead: aead, http: client, fcm: account, fcmKey: fcmKey, apns: apns}, nil
}

// loadAPNSProviderConfig keeps direct APNs optional when both mobile
// platforms use FCM. Firebase forwards iOS messages to APNs using the APNs
// key configured in the Firebase project; the Backend only needs its FCM
// service account for that path. Direct APNs credentials are required only
// when an iOS device registers provider=apns.
func loadAPNSProviderConfig(teamID, keyID, topic, privateKey string, sandbox bool) (apnsProviderConfig, error) {
	teamID = strings.TrimSpace(teamID)
	keyID = strings.TrimSpace(keyID)
	topic = strings.TrimSpace(topic)
	privateKey = strings.TrimSpace(privateKey)
	if teamID == "" && keyID == "" && topic == "" && privateKey == "" {
		return apnsProviderConfig{}, nil
	}
	if teamID == "" || keyID == "" || topic == "" || privateKey == "" {
		return apnsProviderConfig{}, errors.New("direct APNs requires team ID, key ID, topic and P-256 signing key together")
	}
	key, err := parsePushECDSAPrivateKey(privateKey)
	if err != nil || key.Curve.Params().Name != "P-256" {
		return apnsProviderConfig{}, errors.New("TESTAGRAM_APNS_PRIVATE_KEY must be a valid P-256 EC private key")
	}
	host := "https://api.push.apple.com"
	if sandbox {
		host = "https://api.sandbox.push.apple.com"
	}
	return apnsProviderConfig{TeamID: teamID, KeyID: keyID, Topic: topic, PrivateKey: key, Host: host}, nil
}

func parsePushRSAPrivateKey(raw string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.ReplaceAll(raw, string([]byte{92, 110}), string([]byte{10}))))
	if block == nil {
		return nil, errors.New("missing PEM block")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rsaKey, ok := key.(*rsa.PrivateKey); ok {
			return rsaKey, nil
		}
	}
	return x509.ParsePKCS1PrivateKey(block.Bytes)
}

func parsePushECDSAPrivateKey(raw string) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(strings.ReplaceAll(strings.TrimSpace(raw), string([]byte{92, 110}), string([]byte{10}))))
	if block == nil {
		return nil, errors.New("missing PEM block")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if ecKey, ok := key.(*ecdsa.PrivateKey); ok {
			return ecKey, nil
		}
	}
	return x509.ParseECPrivateKey(block.Bytes)
}

func pushCompactJWT(header, claims map[string]any, signer any) (string, error) {
	h, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	c, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	var signature []byte
	switch key := signer.(type) {
	case *rsa.PrivateKey:
		signature, err = rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	case *ecdsa.PrivateKey:
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, key, digest[:])
		if err == nil {
			signature = make([]byte, 64)
			r.FillBytes(signature[:32])
			s.FillBytes(signature[32:])
		}
	default:
		return "", errors.New("unsupported JWT signing key")
	}
	if err != nil {
		return "", err
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

func (w *pushDeliveryWorker) fcmAccessToken(ctx context.Context) (string, error) {
	w.fcmMu.Lock()
	defer w.fcmMu.Unlock()
	if w.fcmToken != "" && time.Until(w.fcmTokenExpiry) > time.Minute {
		return w.fcmToken, nil
	}
	now := time.Now().UTC()
	assertion, err := pushCompactJWT(
		map[string]any{"alg": "RS256", "typ": "JWT", "kid": w.fcm.PrivateKeyID},
		map[string]any{"iss": w.fcm.ClientEmail, "scope": "https://www.googleapis.com/auth/firebase.messaging", "aud": "https://oauth2.googleapis.com/token", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()},
		w.fcmKey,
	)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := w.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("FCM OAuth returned HTTP %d", resp.StatusCode)
	}
	var token struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if json.Unmarshal(body, &token) != nil || token.AccessToken == "" || token.ExpiresIn < 60 {
		return "", errors.New("FCM OAuth response incomplete")
	}
	w.fcmToken, w.fcmTokenExpiry = token.AccessToken, now.Add(time.Duration(token.ExpiresIn)*time.Second)
	return w.fcmToken, nil
}

func (w *pushDeliveryWorker) apnsBearer() (string, error) {
	w.apnsMu.Lock()
	defer w.apnsMu.Unlock()
	if w.apnsToken != "" && time.Until(w.apnsTokenExpiry) > 5*time.Minute {
		return w.apnsToken, nil
	}
	now := time.Now().UTC()
	token, err := pushCompactJWT(map[string]any{"alg": "ES256", "kid": w.apns.KeyID, "typ": "JWT"}, map[string]any{"iss": w.apns.TeamID, "iat": now.Unix()}, w.apns.PrivateKey)
	if err != nil {
		return "", err
	}
	w.apnsToken, w.apnsTokenExpiry = token, now.Add(50*time.Minute)
	return token, nil
}

func safePushData(eventID, eventType string) map[string]string {
	return map[string]string{"event_id": eventID, "event_type": eventType, "route": "/notifications"}
}

func (w *pushDeliveryWorker) send(ctx context.Context, provider, platform, token, eventID, eventType string) pushOutcome {
	switch provider {
	case "fcm":
		return w.sendFCM(ctx, platform, token, eventID, eventType)
	case "apns":
		return w.sendAPNS(ctx, token, eventID, eventType)
	default:
		return pushOutcome{ErrorCode: "unsupported_provider"}
	}
}

func fcmMessage(platform, deviceToken, eventID, eventType string) map[string]any {
	// Include a generic notification envelope so Android can display the
	// message while the app is backgrounded or terminated. Never put event
	// content, account data, wallet amounts or message previews in the push.
	message := map[string]any{
		"token": deviceToken,
		"data":  safePushData(eventID, eventType),
		"notification": map[string]string{
			"title": "Testagram",
			"body":  "You have new activity",
		},
	}
	switch platform {
	case "android":
		message["android"] = map[string]any{"priority": "HIGH"}
	case "ios":
		message["apns"] = map[string]any{
			"headers": map[string]string{"apns-push-type": "alert", "apns-priority": "10"},
			"payload": map[string]any{"aps": map[string]any{
				"alert": map[string]string{"title": "Testagram", "body": "You have new activity"},
				"sound": "default",
			}},
		}
	}
	return map[string]any{"message": message}
}

func apnsInvalidToken(status int, reason string) bool {
	return status == 410 || reason == "Unregistered"
}

func (w *pushDeliveryWorker) sendFCM(ctx context.Context, platform, deviceToken, eventID, eventType string) pushOutcome {
	if platform != "android" && platform != "ios" {
		return pushOutcome{ErrorCode: "fcm_unsupported_platform"}
	}
	access, err := w.fcmAccessToken(ctx)
	if err != nil {
		return pushOutcome{ErrorCode: "fcm_auth_unavailable", Retryable: true}
	}
	body, err := json.Marshal(fcmMessage(platform, deviceToken, eventID, eventType))
	if err != nil {
		return pushOutcome{ErrorCode: "fcm_payload_invalid"}
	}
	endpoint := "https://fcm.googleapis.com/v1/projects/" + url.PathEscape(w.fcm.ProjectID) + "/messages:send"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return pushOutcome{ErrorCode: "fcm_request_invalid"}
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.http.Do(req)
	if err != nil {
		return pushOutcome{ErrorCode: "fcm_transport_outcome_unknown", Uncertain: true}
	}
	defer resp.Body.Close()
	responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		var result struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(responseBody, &result); err != nil || strings.TrimSpace(result.Name) == "" {
			return pushOutcome{ErrorCode: "fcm_success_response_invalid", Uncertain: true}
		}
		return pushOutcome{MessageID: result.Name}
	}
	var result struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(responseBody, &result)
	if strings.EqualFold(result.Error.Status, "UNREGISTERED") || strings.Contains(strings.ToUpper(result.Error.Message), "UNREGISTERED") {
		return pushOutcome{ErrorCode: "fcm_unregistered", InvalidToken: true}
	}
	if resp.StatusCode == 429 || resp.StatusCode >= 500 || resp.StatusCode == 401 || resp.StatusCode == 403 {
		return pushOutcome{ErrorCode: fmt.Sprintf("fcm_http_%d", resp.StatusCode), Retryable: true}
	}
	return pushOutcome{ErrorCode: fmt.Sprintf("fcm_http_%d", resp.StatusCode)}
}

func (w *pushDeliveryWorker) sendAPNS(ctx context.Context, deviceToken, eventID, eventType string) pushOutcome {
	if w.apns.PrivateKey == nil {
		return pushOutcome{ErrorCode: "apns_provider_not_configured", Retryable: true}
	}
	bearer, err := w.apnsBearer()
	if err != nil {
		return pushOutcome{ErrorCode: "apns_auth_unavailable", Retryable: true}
	}
	payload := map[string]any{
		"aps":      map[string]any{"alert": map[string]string{"title": "Testagram", "body": "You have new activity"}, "sound": "default"},
		"event_id": eventID, "event_type": eventType, "route": "/notifications",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return pushOutcome{ErrorCode: "apns_payload_invalid"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.apns.Host+"/3/device/"+url.PathEscape(deviceToken), bytes.NewReader(body))
	if err != nil {
		return pushOutcome{ErrorCode: "apns_request_invalid"}
	}
	req.Header.Set("Authorization", "bearer "+bearer)
	req.Header.Set("apns-topic", w.apns.Topic)
	req.Header.Set("apns-push-type", "alert")
	req.Header.Set("apns-priority", "10")
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.http.Do(req)
	if err != nil {
		return pushOutcome{ErrorCode: "apns_transport_outcome_unknown", Uncertain: true}
	}
	defer resp.Body.Close()
	responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return pushOutcome{MessageID: resp.Header.Get("apns-id")}
	}
	var result struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(responseBody, &result)
	if apnsInvalidToken(resp.StatusCode, result.Reason) {
		return pushOutcome{ErrorCode: "apns_unregistered", InvalidToken: true}
	}
	if resp.StatusCode == 429 || resp.StatusCode >= 500 || resp.StatusCode == 401 || resp.StatusCode == 403 {
		return pushOutcome{ErrorCode: fmt.Sprintf("apns_http_%d", resp.StatusCode), Retryable: true}
	}
	return pushOutcome{ErrorCode: fmt.Sprintf("apns_http_%d", resp.StatusCode)}
}

func (w *pushDeliveryWorker) seedAttempts(ctx context.Context) error {
	_, err := w.db.Exec(ctx, `
		INSERT INTO testagram_local.notification_push_attempts(delivery_id,device_id,status)
		SELECT d.id,pd.id,'pending'
		FROM testagram_local.notification_deliveries d
		JOIN testagram_local.notification_events e ON e.id=d.event_id
		JOIN testagram_local.push_devices pd ON pd.user_id=d.recipient_id AND pd.enabled=TRUE
		LEFT JOIN testagram_local.notification_preferences pref ON pref.user_id=d.recipient_id
		WHERE d.channel='push' AND d.status IN ('pending','failed') AND d.available_at<=now()
		  AND COALESCE(CASE WHEN e.event_type LIKE 'wallet.%' THEN pref.push_wallet_enabled
		                    WHEN e.event_type LIKE 'message.%' THEN pref.push_messages_enabled
		                    ELSE pref.push_social_enabled END,TRUE)
		ON CONFLICT(delivery_id,device_id) DO NOTHING
	`)
	if err != nil {
		return err
	}
	_, err = w.db.Exec(ctx, `
		UPDATE testagram_local.notification_deliveries d SET status='cancelled',updated_at=now()
		WHERE d.channel='push' AND d.status IN ('pending','failed')
		  AND NOT EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id)
	`)
	return err
}

func (w *pushDeliveryWorker) claim(ctx context.Context) ([]pushAttempt, error) {
	_, err := w.db.Exec(ctx, `
		UPDATE testagram_local.notification_push_attempts
		SET status='uncertain',lease_token=NULL,lease_expires_at=NULL,
		    last_error_code='worker_lease_expired_outcome_unknown',updated_at=now()
		WHERE status='processing' AND lease_expires_at<now()
	`)
	if err != nil {
		return nil, err
	}
	_, err = w.db.Exec(ctx, `
		UPDATE testagram_local.notification_push_attempts a
		SET status='dead',last_error_code='maximum_attempts_exceeded',updated_at=now()
		WHERE a.status IN ('pending','failed') AND a.attempts >= $1
	`, pushAttemptLimit)
	if err != nil {
		return nil, err
	}
	_, err = w.db.Exec(ctx, `
		UPDATE testagram_local.notification_deliveries d
		SET status=CASE
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status IN ('pending','processing')) THEN 'processing'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='failed') THEN 'failed'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='uncertain') THEN 'uncertain'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='sent') THEN 'sent'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='dead') THEN 'dead'
		      ELSE 'cancelled' END,
		    attempts=COALESCE((SELECT SUM(a.attempts) FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id),0),
		    available_at=COALESCE((SELECT MIN(a.available_at) FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='failed'),now()),
		    updated_at=now()
		WHERE d.channel='push' AND EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id)
	`)
	if err != nil {
		return nil, err
	}
	_, err = w.db.Exec(ctx, `
		UPDATE testagram_local.notification_push_attempts a
		SET status='cancelled',lease_token=NULL,lease_expires_at=NULL,
		    last_error_code='device_or_preference_revoked',updated_at=now()
		FROM testagram_local.push_devices pd,
		     testagram_local.notification_deliveries d
		JOIN testagram_local.notification_events e ON e.id=d.event_id
		LEFT JOIN testagram_local.notification_preferences pref ON pref.user_id=d.recipient_id
		WHERE a.device_id=pd.id AND a.delivery_id=d.id AND a.status IN ('pending','failed')
		  AND (pd.enabled=FALSE OR NOT COALESCE(CASE WHEN e.event_type LIKE 'wallet.%' THEN pref.push_wallet_enabled
		                                               WHEN e.event_type LIKE 'message.%' THEN pref.push_messages_enabled
		                                               ELSE pref.push_social_enabled END,TRUE))
	`)
	if err != nil {
		return nil, err
	}
	rows, err := w.db.Query(ctx, `
		WITH picked AS (
			SELECT a.id,d.id AS delivery_id,pd.id AS device_id,d.recipient_id,e.id AS event_id,e.event_type,
			       pd.provider,pd.platform,pd.token_ciphertext,pd.token_nonce
			FROM testagram_local.notification_push_attempts a
			JOIN testagram_local.notification_deliveries d ON d.id=a.delivery_id
			JOIN testagram_local.notification_events e ON e.id=d.event_id
			JOIN testagram_local.push_devices pd ON pd.id=a.device_id AND pd.enabled=TRUE
			LEFT JOIN testagram_local.notification_preferences pref ON pref.user_id=d.recipient_id
			WHERE a.status IN ('pending','failed') AND a.available_at<=now() AND a.attempts<$1
			  AND COALESCE(CASE WHEN e.event_type LIKE 'wallet.%' THEN pref.push_wallet_enabled
			                    WHEN e.event_type LIKE 'message.%' THEN pref.push_messages_enabled
			                    ELSE pref.push_social_enabled END,TRUE)
			ORDER BY a.available_at,a.created_at,a.id
			LIMIT $2 FOR UPDATE OF a SKIP LOCKED
		)
		UPDATE testagram_local.notification_push_attempts a
		SET status='processing',attempts=a.attempts+1,lease_token=gen_random_uuid()::text,
		    lease_expires_at=now()+($3*interval '1 second'),updated_at=now()
		FROM picked
		WHERE a.id=picked.id
		RETURNING a.id::text,picked.delivery_id::text,picked.device_id::text,picked.recipient_id::text,
		          picked.event_id::text,picked.event_type,picked.provider,picked.platform,picked.token_ciphertext,picked.token_nonce,
		          a.lease_token,a.attempts
	`, pushAttemptLimit, pushBatchLimit, pushLeaseSeconds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]pushAttempt, 0, pushBatchLimit)
	for rows.Next() {
		var item pushAttempt
		if err := rows.Scan(&item.ID, &item.DeliveryID, &item.DeviceID, &item.UserID, &item.EventID, &item.EventType, &item.Provider, &item.Platform, &item.Ciphertext, &item.Nonce, &item.LeaseToken, &item.Attempts); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (w *pushDeliveryWorker) finishAttempt(ctx context.Context, item pushAttempt, outcome pushOutcome) error {
	status := "dead"
	if outcome.Uncertain {
		status = "uncertain"
	} else if outcome.Retryable {
		status = "failed"
	} else if outcome.ErrorCode == "" {
		status = "sent"
	}

	tx, err := w.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE testagram_local.notification_push_attempts
		SET status=$3,provider_message_id=$4,last_error_code=$5,
		    available_at=CASE WHEN $3='failed' THEN now()+(LEAST(900.0,(1 << LEAST(attempts,10))::double precision*(0.5+random()))*interval '1 second') ELSE available_at END,
		    lease_token=NULL,lease_expires_at=NULL,updated_at=now()
		WHERE id=$1::uuid AND status='processing' AND lease_token=$2
	`, item.ID, item.LeaseToken, status, outcome.MessageID, outcome.ErrorCode)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("push attempt lease is no longer owned")
	}

	if outcome.InvalidToken {
		if _, err := tx.Exec(ctx, `
			UPDATE testagram_local.push_devices
			SET enabled=FALSE,token_ciphertext='',token_nonce='',updated_at=now()
			WHERE id=$1::uuid AND enabled=TRUE
		`, item.DeviceID); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE testagram_local.notification_deliveries d
		SET status=CASE
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status IN ('pending','processing')) THEN 'processing'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='failed') THEN 'failed'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='uncertain') THEN 'uncertain'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='sent') THEN 'sent'
		      WHEN EXISTS(SELECT 1 FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='dead') THEN 'dead'
		      ELSE 'cancelled' END,
		    attempts=COALESCE((SELECT SUM(a.attempts) FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id),0),
		    available_at=COALESCE((SELECT MIN(a.available_at) FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='failed'),now()),
		    provider_message_id=COALESCE((SELECT a.provider_message_id FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.status='sent' AND a.provider_message_id<>'' ORDER BY a.updated_at DESC LIMIT 1),''),
		    last_error_code=COALESCE((SELECT a.last_error_code FROM testagram_local.notification_push_attempts a WHERE a.delivery_id=d.id AND a.last_error_code<>'' ORDER BY a.updated_at DESC LIMIT 1),''),
		    updated_at=now()
		WHERE d.id=$1::uuid
	`, item.DeliveryID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (w *pushDeliveryWorker) processBatch(ctx context.Context) (int, error) {
	if err := w.seedAttempts(ctx); err != nil {
		return 0, err
	}
	attempts, err := w.claim(ctx)
	if err != nil {
		return 0, err
	}
	for _, item := range attempts {
		token, decryptErr := w.aead.Open(nil, item.Nonce, item.Ciphertext, []byte(item.UserID))
		var outcome pushOutcome
		if decryptErr != nil {
			outcome = pushOutcome{ErrorCode: "push_token_decryption_failed", Retryable: true}
		} else {
			sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			outcome = w.send(sendCtx, item.Provider, item.Platform, string(token), item.EventID, item.EventType)
			cancel()
			for i := range token {
				token[i] = 0
			}
		}
		if err := w.finishAttempt(ctx, item, outcome); err != nil {
			return len(attempts), err
		}
	}
	return len(attempts), nil
}

func (w *pushDeliveryWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		batchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := w.processBatch(batchCtx)
		cancel()
		if err != nil {
			log.Printf("native push delivery batch failed; durable attempts remain eligible for recovery")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
