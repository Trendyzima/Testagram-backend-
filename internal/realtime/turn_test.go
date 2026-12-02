package realtime

import (
	"encoding/base64"
	"testing"
	"time"
)

func TestTURNRESTCredentialsAreTimeBoundAndVerifiable(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	username, credential, err := TURNRESTCredentials("user-123", "01234567890123456789012345678901", now, 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if username != "1800000600:user-123" {
		t.Fatalf("unexpected username: %q", username)
	}
	decoded, err := base64.StdEncoding.DecodeString(credential)
	if err != nil || len(decoded) != 20 {
		t.Fatalf("invalid HMAC-SHA1 credential: %v", err)
	}
}

func TestTURNRESTCredentialsRejectUnsafeInputs(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		subject, secret string
		ttl             time.Duration
	}{
		{"", "01234567890123456789012345678901", time.Minute},
		{"user:injected", "01234567890123456789012345678901", time.Minute},
		{"user", "short", time.Minute},
		{"user", "01234567890123456789012345678901", 30 * time.Second},
		{"user", "01234567890123456789012345678901", 25 * time.Hour},
	} {
		if _, _, err := TURNRESTCredentials(tc.subject, tc.secret, now, tc.ttl); err == nil {
			t.Fatalf("accepted invalid TURN input: %#v", tc)
		}
	}
}
