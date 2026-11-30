package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
)

func TestSafePushDataContainsOnlyOpaqueFetchPointers(t *testing.T) {
	data := safePushData("event-123", "message.received")
	if len(data) != 3 || data["event_id"] != "event-123" || data["event_type"] != "message.received" || data["route"] != "/notifications" {
		t.Fatalf("unexpected push data: %#v", data)
	}
	for _, forbidden := range []string{"body", "text", "content", "message", "amount", "token", "email", "phone"} {
		if _, ok := data[forbidden]; ok {
			t.Fatalf("push payload contains sensitive field %q", forbidden)
		}
	}
}

func TestPushCompactJWTSignsRS256AndES256(t *testing.T) {
	t.Run("RS256", func(t *testing.T) {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		token, err := pushCompactJWT(map[string]any{"alg": "RS256"}, map[string]any{"iss": "testagram"}, key)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			t.Fatalf("JWT has %d segments", len(parts))
		}
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		signature, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatal(err)
		}
		if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
			t.Fatalf("RS256 signature invalid: %v", err)
		}
	})
	t.Run("ES256", func(t *testing.T) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		token, err := pushCompactJWT(map[string]any{"alg": "ES256"}, map[string]any{"iss": "TESTAGRAM"}, key)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			t.Fatalf("JWT has %d segments", len(parts))
		}
		signature, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatal(err)
		}
		if len(signature) != 64 {
			t.Fatalf("ES256 signature length = %d, want 64", len(signature))
		}
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		r := new(big.Int).SetBytes(signature[:32])
		s := new(big.Int).SetBytes(signature[32:])
		if !ecdsa.Verify(&key.PublicKey, digest[:], r, s) {
			t.Fatal("ES256 signature invalid")
		}
	})
}

func TestPushProviderJWTClaimsAreJSON(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	token, err := pushCompactJWT(map[string]any{"alg": "RS256"}, map[string]any{"iss": "testagram", "scope": "push"}, key)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	claims, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(claims, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["iss"] != "testagram" || decoded["scope"] != "push" {
		t.Fatalf("unexpected claims: %#v", decoded)
	}
}

func TestFCMMessageUsesPlatformSpecificPayload(t *testing.T) {
	android := fcmMessage("android", "device-token", "event-1", "message.received")["message"].(map[string]any)
	if _, ok := android["android"]; !ok {
		t.Fatal("Android FCM payload is missing Android delivery options")
	}
	if _, ok := android["apns"]; ok {
		t.Fatal("Android FCM payload must not contain APNs options")
	}
	androidNotification := android["notification"].(map[string]string)
	if androidNotification["title"] != "Testagram" || androidNotification["body"] != "You have new activity" {
		t.Fatalf("Android background notification must use generic privacy-safe text: %#v", androidNotification)
	}

	ios := fcmMessage("ios", "device-token", "event-2", "message.received")["message"].(map[string]any)
	if _, ok := ios["apns"]; !ok {
		t.Fatal("iOS FCM payload is missing APNs alert options")
	}
	if _, ok := ios["android"]; ok {
		t.Fatal("iOS FCM payload must not contain Android options")
	}
	data := ios["data"].(map[string]string)
	if data["event_id"] != "event-2" || data["route"] != "/notifications" {
		t.Fatalf("iOS payload lost authenticated inbox pointer: %#v", data)
	}
	if _, ok := data["body"]; ok {
		t.Fatal("iOS FCM payload must not include notification body")
	}
}

func TestAPNSOnlyRevokesConfirmedUnregisteredTokens(t *testing.T) {
	if !apnsInvalidToken(410, "Unregistered") {
		t.Fatal("APNs 410 Unregistered must revoke the device token")
	}
	if !apnsInvalidToken(400, "Unregistered") {
		t.Fatal("APNs Unregistered reason must revoke the device token")
	}
	if apnsInvalidToken(400, "BadDeviceToken") {
		t.Fatal("BadDeviceToken can indicate environment/topic mismatch and must not revoke the token")
	}
	if apnsInvalidToken(403, "InvalidProviderToken") {
		t.Fatal("provider authentication failures must not revoke device tokens")
	}
}

func TestLoadAPNSProviderConfigIsOptionalForFCMOnlyDeployments(t *testing.T) {
	config, err := loadAPNSProviderConfig("", "", "", "", false)
	if err != nil {
		t.Fatalf("empty direct APNs config must be allowed for FCM-backed iOS: %v", err)
	}
	if config.PrivateKey != nil {
		t.Fatal("empty direct APNs config must not create a signing key")
	}
	if _, err := loadAPNSProviderConfig("TEAM", "KEY", "com.testagram.app", "", false); err == nil {
		t.Fatal("partial direct APNs configuration must fail closed")
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	production, err := loadAPNSProviderConfig("TEAM", "KEY", "com.testagram.app", pemKey, false)
	if err != nil {
		t.Fatalf("complete direct APNs config rejected: %v", err)
	}
	if production.Host != "https://api.push.apple.com" || production.PrivateKey == nil {
		t.Fatalf("unexpected production APNs config: %#v", production)
	}
	sandbox, err := loadAPNSProviderConfig("TEAM", "KEY", "com.testagram.app", pemKey, true)
	if err != nil {
		t.Fatal(err)
	}
	if sandbox.Host != "https://api.sandbox.push.apple.com" {
		t.Fatalf("sandbox APNs host = %q", sandbox.Host)
	}
}

func TestDirectAPNSWithoutCredentialsIsRetryableNotSent(t *testing.T) {
	worker := &pushDeliveryWorker{}
	outcome := worker.sendAPNS(context.Background(), "device-token", "event-1", "message.received")
	if outcome.ErrorCode != "apns_provider_not_configured" || !outcome.Retryable || outcome.InvalidToken {
		t.Fatalf("unexpected unconfigured APNs outcome: %#v", outcome)
	}
}
