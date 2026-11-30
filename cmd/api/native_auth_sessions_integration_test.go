package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestNativeAuthSessionSourceDoesNotDependOnIdentityProvisioningSchema(t *testing.T) {
	source, err := os.ReadFile("native_sessions.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for _, forbidden := range []string{
		"testagram_identity.native_registration_provisioning",
		"lockNativeProvisioningAllowsAccess",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("ordinary native session lifecycle still depends on optional identity provisioning: %s", forbidden)
		}
	}
	if !strings.Contains(text, "i.disabled_at IS NULL") {
		t.Fatal("native access-token validation must continue enforcing canonical account disablement")
	}
}

func TestNativeAuthSessionRotationReplayAndRevocation(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is required for native session lifecycle integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// This test owns the minimal push-device schema it exercises. Keep it
	// self-contained across the dedicated session job and the broader Backend
	// PostgreSQL integration matrix, whose migration subsets differ.
	_, err = db.Exec(ctx, `CREATE TABLE IF NOT EXISTS testagram_local.push_devices (
		id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
		user_id UUID NOT NULL REFERENCES testagram_local.accounts(user_id) ON DELETE CASCADE,
		platform TEXT NOT NULL CHECK(platform IN ('android','ios')),
		provider TEXT NOT NULL CHECK(provider IN ('fcm','apns')),
		token_hash BYTEA NOT NULL UNIQUE,
		token_ciphertext BYTEA NOT NULL,
		token_nonce BYTEA NOT NULL,
		enabled BOOLEAN NOT NULL DEFAULT TRUE,
		last_seen_at TIMESTAMPTZ NOT NULL DEFAULT now(),
		created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
		updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`)
	if err != nil {
		t.Fatalf("create push-device integration schema: %v", err)
	}

	t.Setenv("TESTAGRAM_AUTH_JWT_SECRET", strings.Repeat("native-auth-integration-secret-", 2))
	t.Setenv("TESTAGRAM_AUTH_PROVIDER", "native")
	t.Setenv("TESTAGRAM_PUSH_TOKEN_ENCRYPTION_KEY", strings.Repeat("ab", 32))

	suffix := fmt.Sprintf("%d", time.Now().UTC().UnixNano())
	email := "native-session-" + suffix + "@example.test"
	username := "ns_" + suffix[len(suffix)-16:]
	password := "NativeSession-Integration-Password-2026!"
	passwordHash, err := authPasswordHash(password)
	if err != nil {
		t.Fatal(err)
	}
	var userID string
	if err := db.QueryRow(ctx, "SELECT gen_random_uuid()::text").Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO testagram_auth.identities(user_id,email,username,password_hash,email_verified_at)
		VALUES($1::uuid,$2,$3,$4,now())
	`, userID, email, username, passwordHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO testagram_local.accounts(user_id,username,display_name)
		VALUES($1::uuid,$2,'Native Session Integration')
	`, userID, username); err != nil {
		t.Fatal(err)
	}

	router := (&service{db: db}).routes()
	request := func(method, path string, payload any, bearer string) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.RemoteAddr = "192.0.2.181:4567"
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	loginWithPassword := func(loginPassword string) nativeSessionTokens {
		t.Helper()
		rec := request(http.MethodPost, "/api/auth/login", map[string]string{
			"email": email, "password": loginPassword,
		}, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("native login status=%d body=%s", rec.Code, rec.Body.String())
		}
		var envelope struct {
			OK   bool                `json:"ok"`
			Data nativeSessionTokens `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if !envelope.OK || envelope.Data.AccessToken == "" || envelope.Data.RefreshToken == "" ||
			envelope.Data.TokenType != "Bearer" || envelope.Data.ExpiresIn != 900 {
			t.Fatalf("native login returned incomplete session: %#v", envelope)
		}
		return envelope.Data
	}
	login := func() nativeSessionTokens { return loginWithPassword(password) }

	unknownEmail := request(http.MethodPost, "/api/auth/login", map[string]string{
		"email": "unknown-" + suffix + "@example.test", "password": password,
	}, "")
	wrongPassword := request(http.MethodPost, "/api/auth/login", map[string]string{
		"email": email, "password": "WrongNativeSession-Password-2026!",
	}, "")
	if unknownEmail.Code != http.StatusUnauthorized || wrongPassword.Code != http.StatusUnauthorized {
		t.Fatalf("unknown email/wrong password status=%d/%d; both must return generic unauthorized responses", unknownEmail.Code, wrongPassword.Code)
	}

	refresh := func(token string) *httptest.ResponseRecorder {
		return request(http.MethodPost, "/api/auth/refresh", map[string]string{"refresh_token": token}, "")
	}
	profile := func(access string) *httptest.ResponseRecorder {
		return request(http.MethodGet, "/api/me/push-devices", nil, access)
	}

	// Rotation invalidates the old access token. Reusing the old refresh token
	// is treated as theft and revokes the entire refresh-token family.
	first := login()
	rotated := refresh(first.RefreshToken)
	if rotated.Code != http.StatusOK {
		t.Fatalf("first refresh rotation status=%d body=%s", rotated.Code, rotated.Body.String())
	}
	var rotatedEnvelope struct {
		OK   bool                `json:"ok"`
		Data nativeSessionTokens `json:"data"`
	}
	if err := json.Unmarshal(rotated.Body.Bytes(), &rotatedEnvelope); err != nil {
		t.Fatal(err)
	}
	if !rotatedEnvelope.OK || rotatedEnvelope.Data.RefreshToken == "" ||
		rotatedEnvelope.Data.RefreshToken == first.RefreshToken {
		t.Fatalf("refresh token was not rotated: %#v", rotatedEnvelope)
	}
	if rec := profile(first.AccessToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old access token survived rotation: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := profile(rotatedEnvelope.Data.AccessToken); rec.Code != http.StatusOK {
		t.Fatalf("rotated access token failed protected profile read: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := refresh(first.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed refresh token was accepted: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := refresh(rotatedEnvelope.Data.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh family was not revoked after replay: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Single-session logout revokes only the selected session.
	logoutSession := login()
	otherSession := login()
	logout := request(http.MethodPost, "/api/auth/logout", map[string]string{}, logoutSession.AccessToken)
	if logout.Code != http.StatusOK {
		t.Fatalf("single-session logout status=%d body=%s", logout.Code, logout.Body.String())
	}
	if rec := refresh(logoutSession.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out refresh token was accepted: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := profile(otherSession.AccessToken); rec.Code != http.StatusOK {
		t.Fatalf("single-session logout revoked another session: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Logout-all increments token_version, revokes every active session and
	// disables all registered push devices in the same database transaction.
	allSessionOne := login()
	allSessionTwo := login()
	pushToken := strings.Repeat("fcm-device-token-", 4)
	tokenHash := sha256.Sum256([]byte("fcm:" + pushToken))
	registerDevice := request(http.MethodPost, "/api/me/push-devices", map[string]string{
		"platform": "android", "provider": "fcm", "token": pushToken,
	}, allSessionOne.AccessToken)
	if registerDevice.Code != http.StatusOK {
		t.Fatalf("initial push-device registration status=%d body=%s", registerDevice.Code, registerDevice.Body.String())
	}
	logoutAll := request(http.MethodPost, "/api/auth/logout-all", map[string]string{}, allSessionOne.AccessToken)
	if logoutAll.Code != http.StatusOK {
		t.Fatalf("logout-all status=%d body=%s", logoutAll.Code, logoutAll.Body.String())
	}
	staleRegistration := request(http.MethodPost, "/api/me/push-devices", map[string]string{
		"platform": "android", "provider": "fcm", "token": strings.Repeat("fcm-device-token-", 4),
	}, allSessionOne.AccessToken)
	if staleRegistration.Code != http.StatusUnauthorized {
		t.Fatalf("revoked access token re-registered a push device: status=%d body=%s", staleRegistration.Code, staleRegistration.Body.String())
	}
	for label, token := range map[string]string{
		"logout-all caller":          allSessionOne.RefreshToken,
		"other active session":       allSessionTwo.RefreshToken,
		"pre-existing other session": otherSession.RefreshToken,
	} {
		if rec := refresh(token); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s survived logout-all: status=%d body=%s", label, rec.Code, rec.Body.String())
		}
	}
	if rec := profile(allSessionTwo.AccessToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logout-all left another access token active: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var pushEnabled bool
	var ciphertext, nonce []byte
	if err := db.QueryRow(ctx, "SELECT enabled,token_ciphertext,token_nonce FROM testagram_local.push_devices WHERE token_hash=$1", tokenHash[:]).Scan(&pushEnabled, &ciphertext, &nonce); err != nil {
		t.Fatalf("read push device after logout-all: %v", err)
	}
	if pushEnabled || len(ciphertext) != 0 || len(nonce) != 0 {
		t.Fatalf("logout-all did not revoke and erase the push token: enabled=%v ciphertext=%d nonce=%d", pushEnabled, len(ciphertext), len(nonce))
	}

	// The same installation may sign in to another account only after its old
	// registration has been explicitly revoked and its encrypted token erased.
	newUserID, err := func() (string, error) {
		var value string
		err := db.QueryRow(ctx, "SELECT gen_random_uuid()::text").Scan(&value)
		return value, err
	}()
	if err != nil {
		t.Fatal(err)
	}
	newEmail := "native-session-second-" + suffix + "@example.test"
	newUsername := "ns2_" + suffix[len(suffix)-16:]
	secondAccountPassword := "NativeSession-Second-Account-2026!"
	secondAccountPasswordHash, err := authPasswordHash(secondAccountPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO testagram_auth.identities(user_id,email,username,password_hash,email_verified_at)
		VALUES($1::uuid,$2,$3,$4,now())
	`, newUserID, newEmail, newUsername, secondAccountPasswordHash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `
		INSERT INTO testagram_local.accounts(user_id,username,display_name)
		VALUES($1::uuid,$2,'Second Native Session Account')
	`, newUserID, newUsername); err != nil {
		t.Fatal(err)
	}
	secondLogin := request(http.MethodPost, "/api/auth/login", map[string]string{
		"email": newEmail, "password": secondAccountPassword,
	}, "")
	if secondLogin.Code != http.StatusOK {
		t.Fatalf("second account login status=%d body=%s", secondLogin.Code, secondLogin.Body.String())
	}
	var secondEnvelope struct {
		OK   bool                `json:"ok"`
		Data nativeSessionTokens `json:"data"`
	}
	if err := json.Unmarshal(secondLogin.Body.Bytes(), &secondEnvelope); err != nil {
		t.Fatal(err)
	}
	reassigned := request(http.MethodPost, "/api/me/push-devices", map[string]string{
		"platform": "android", "provider": "fcm", "token": pushToken,
	}, secondEnvelope.Data.AccessToken)
	if reassigned.Code != http.StatusOK {
		t.Fatalf("new account could not claim explicitly revoked device token: status=%d body=%s", reassigned.Code, reassigned.Body.String())
	}
	var deviceOwner string
	if err := db.QueryRow(ctx, "SELECT user_id::text,enabled,token_ciphertext,token_nonce FROM testagram_local.push_devices WHERE token_hash=$1", tokenHash[:]).Scan(&deviceOwner, &pushEnabled, &ciphertext, &nonce); err != nil {
		t.Fatalf("read reassigned push device: %v", err)
	}
	if deviceOwner != newUserID || !pushEnabled || len(ciphertext) == 0 || len(nonce) == 0 {
		t.Fatalf("revoked device token was not safely reassigned: owner=%s expected=%s enabled=%v ciphertext=%d nonce=%d", deviceOwner, newUserID, pushEnabled, len(ciphertext), len(nonce))
	}

	// Password reset consumes a one-time token, increments token_version,
	// revokes every active session and permits a fresh login only with the new
	// password. This exercises the recovery-to-authentication boundary.
	preResetSession := login()
	resetToken := "native-password-reset-integration-token-" + suffix
	if _, err := db.Exec(ctx, `
		INSERT INTO testagram_auth.password_reset_tokens(token_hash,user_id,expires_at,request_ip_hash)
		VALUES($1,$2::uuid,now()+interval '30 minutes',$3)
	`, authTokenHash(resetToken), userID, authFingerprint("192.0.2.181")); err != nil {
		t.Fatalf("insert one-time password reset capability: %v", err)
	}
	newPassword := "NativeSession-Reset-Password-2026!"
	reset := request(http.MethodPost, "/api/auth/reset-password", map[string]string{
		"token": resetToken, "password": newPassword,
	}, "")
	if reset.Code != http.StatusOK {
		t.Fatalf("password reset status=%d body=%s", reset.Code, reset.Body.String())
	}
	if rec := refresh(preResetSession.RefreshToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("password reset left a pre-reset refresh token active: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec := profile(preResetSession.AccessToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("password reset left a pre-reset access token active: status=%d body=%s", rec.Code, rec.Body.String())
	}
	replayedReset := request(http.MethodPost, "/api/auth/reset-password", map[string]string{
		"token": resetToken, "password": "AnotherNativePassword-2026!",
	}, "")
	if replayedReset.Code != http.StatusBadRequest {
		t.Fatalf("consumed password reset token replay status=%d body=%s", replayedReset.Code, replayedReset.Body.String())
	}
	oldPasswordLogin := request(http.MethodPost, "/api/auth/login", map[string]string{
		"email": email, "password": password,
	}, "")
	if oldPasswordLogin.Code != http.StatusUnauthorized {
		t.Fatalf("old password remained valid after reset: status=%d body=%s", oldPasswordLogin.Code, oldPasswordLogin.Body.String())
	}
	newPasswordLogin := loginWithPassword(newPassword)
	if newPasswordLogin.AccessToken == "" || newPasswordLogin.RefreshToken == "" {
		t.Fatal("new password did not establish a native session")
	}
}

func TestEdgeRecoveryReadinessReportsLivePostgreSQL(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is required for edge recovery readiness integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	t.Setenv("TESTAGRAM_AUTH_JWT_SECRET", strings.Repeat("x", 32))
	token := strings.Repeat("a", 64)
	req := httptest.NewRequest(http.MethodGet, "/internal/edge/recovery-ready", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	(&service{db: db, edgeRecoveryReadinessToken: token}).routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("edge recovery readiness status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		OK      bool   `json:"ok"`
		Ready   bool   `json:"ready"`
		Service string `json:"service"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || !body.Ready || body.Service != "testagram-api" {
		t.Fatalf("edge recovery readiness body=%+v; want ready Testagram API", body)
	}
}
