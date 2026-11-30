package realtime

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
)

// TURNRESTCredentials creates time-limited coturn REST API credentials.
// The shared secret is server-only; returned credentials are short-lived and
// scoped to the authenticated Testagram user.
func TURNRESTCredentials(subject, secret string, now time.Time, ttl time.Duration) (string, string, error) {
	subject = strings.TrimSpace(subject)
	secret = strings.TrimSpace(secret)
	if subject == "" || len(subject) > 128 || strings.ContainsAny(subject, ":\r\n") {
		return "", "", errors.New("invalid TURN credential subject")
	}
	if len([]byte(secret)) < 32 || strings.ContainsAny(secret, "\r\n") {
		return "", "", errors.New("TURN shared secret must contain at least 32 bytes")
	}
	if ttl < time.Minute || ttl > 24*time.Hour {
		return "", "", errors.New("TURN credential lifetime must be between one minute and 24 hours")
	}
	username := fmt.Sprintf("%d:%s", now.Add(ttl).Unix(), subject)
	mac := hmac.New(sha1.New, []byte(secret))
	_, _ = mac.Write([]byte(username))
	credential := base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return username, credential, nil
}
