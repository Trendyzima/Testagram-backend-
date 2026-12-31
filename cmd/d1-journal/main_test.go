package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func signedRequest(t *testing.T, method, path string, body []byte, nonce string, now time.Time) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	ts := strconv.FormatInt(now.Unix(), 10)
	sum := sha256.Sum256(body)
	canonical := strings.Join([]string{method, path, ts, nonce, hex.EncodeToString(sum[:])}, "\n")
	mac := hmac.New(sha256.New, []byte(testSecret))
	_, _ = mac.Write([]byte(canonical))
	req.Header.Set("X-Testagram-Timestamp", ts)
	req.Header.Set("X-Testagram-Nonce", nonce)
	req.Header.Set("X-Testagram-Signature", hex.EncodeToString(mac.Sum(nil)))
	return req
}

func testInput(now time.Time) commandInput {
	return commandInput{CommandID: "command_1234567890", Operation: "reaction.set.v1", ActorID: "user_1234567890", PostKey: "https://blog.example/2026/12/post.html", Liked: true, CreatedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix()}
}

func testBloggerInput(now time.Time) commandInput {
	return commandInput{
		CommandID: "blogger_command_123456789",
		Operation: "blogger.blogs.reconcile.v1",
		ActorID: "user_1234567890",
		GoogleSub: "google-subject-123456789",
		Blogs: []journalBlog{
			{ID: "123456789012345", Name: "Member blog", URL: "https://creator.example/blog", Role: "AUTHOR"},
			{ID: "223456789012345", Name: "Second blog", URL: "https://second.example/blog", Role: "ADMIN"},
		},
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(24 * time.Hour).Unix(),
	}
}

func TestBloggerReconciliationDigestMatchesWorkerJSONString(t *testing.T) {
	now := time.Now().UTC()
	in := testBloggerInput(now)
	got, err := commandDigest(in)
	if err != nil { t.Fatal(err) }
	canonical := []byte(`{"command_id":"blogger_command_123456789","operation":"blogger.blogs.reconcile.v1","actor_id":"user_1234567890","google_sub":"google-subject-123456789","post_key":"","liked":false,"blogs":[{"id":"123456789012345","name":"Member blog","url":"https://creator.example/blog","role":"AUTHOR"},{"id":"223456789012345","name":"Second blog","url":"https://second.example/blog","role":"ADMIN"}],"created_at":` + strconv.FormatInt(in.CreatedAt, 10) + `,"expires_at":` + strconv.FormatInt(in.ExpiresAt, 10) + `}`)
	sum := sha256.Sum256(canonical)
	if got != hex.EncodeToString(sum[:]) { t.Fatalf("digest mismatch: got %s want %s", got, hex.EncodeToString(sum[:])) }
}

func TestBloggerReconciliationCommandPersistsAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := openJournal(path)
	if err != nil { t.Fatal(err) }
	now := time.Now().UTC()
	in := testBloggerInput(now)
	first, duplicate, err := store.submit(in, now)
	if err != nil || duplicate || first.Status != "pending" { t.Fatalf("first submit: %#v duplicate=%v err=%v", first, duplicate, err) }
	store.Close()
	reopened, err := openJournal(path)
	if err != nil { t.Fatal(err) }
	defer reopened.Close()
	second, duplicate, err := reopened.submit(in, now.Add(3*time.Minute))
	if err != nil || !duplicate || second.PayloadSHA256 != first.PayloadSHA256 { t.Fatalf("duplicate submit: %#v duplicate=%v err=%v", second, duplicate, err) }
}

func TestBloggerReconciliationRejectsInvalidOwnershipMetadata(t *testing.T) {
	now := time.Now().UTC()
	valid := testBloggerInput(now)
	cases := []struct { name string; mutate func(*commandInput) }{
		{"reader role", func(in *commandInput) { in.Blogs[0].Role = "READER" }},
		{"duplicate blog", func(in *commandInput) { in.Blogs[1].ID = in.Blogs[0].ID }},
		{"missing Google subject", func(in *commandInput) { in.GoogleSub = "" }},
		{"URL credentials", func(in *commandInput) { in.Blogs[0].URL = "https://user:pass@creator.example/blog" }},
		{"reaction payload mixed in", func(in *commandInput) { in.PostKey = "https://example.test/post" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := valid
			in.Blogs = append([]journalBlog(nil), valid.Blogs...)
			tc.mutate(&in)
			if err := validateCommand(in, now); err == nil { t.Fatal("invalid Blogger reconciliation command accepted") }
		})
	}
}

func TestCommandDigestMatchesWorkerJSONStringForHTMLCharacters(t *testing.T) {
	now := time.Now().UTC()
	in := testInput(now)
	in.PostKey = "https://example.test/post?q=<x>&next=1"
	got, err := commandDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	canonical := []byte(`{"command_id":"command_1234567890","operation":"reaction.set.v1","actor_id":"user_1234567890","post_key":"https://example.test/post?q=<x>&next=1","liked":true,"created_at":` + strconv.FormatInt(in.CreatedAt, 10) + `,"expires_at":` + strconv.FormatInt(in.ExpiresAt, 10) + `}`)
	sum := sha256.Sum256(canonical)
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("digest mismatch: got %s want %s", got, hex.EncodeToString(sum[:]))
	}
}

func TestDecodeStrictRejectsTrailingJSON(t *testing.T) {
	var input commandInput
	if err := decodeStrict([]byte(`{"command_id":"command_1234567890"} {}`), &input); err == nil {
		t.Fatal("trailing JSON value accepted")
	}
}

func TestJournalSubmitPersistsAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	in := testInput(now)
	first, duplicate, err := store.submit(in, now)
	if err != nil || duplicate || first.Status != "pending" {
		t.Fatalf("first submit: %#v duplicate=%v err=%v", first, duplicate, err)
	}
	store.Close()
	reopened, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	second, duplicate, err := reopened.submit(in, now)
	if err != nil || !duplicate || second.CommandID != in.CommandID {
		t.Fatalf("duplicate submit: %#v duplicate=%v err=%v", second, duplicate, err)
	}
	// A fresh signed HTTP retry can arrive after the original command timestamp
	// has left the new-command freshness window. Its stable ID and digest must
	// still return the durable record rather than reject or enqueue a second one.
	retryAt := now.Add(3 * time.Minute)
	retried, duplicate, err := reopened.submit(in, retryAt)
	if err != nil || !duplicate || retried.Sequence != first.Sequence {
		t.Fatalf("late idempotent retry: %#v duplicate=%v err=%v", retried, duplicate, err)
	}
	changed := in
	changed.Liked = false
	if _, _, err := reopened.submit(changed, now); err != errConflict {
		t.Fatalf("changed command ID payload must conflict, got %v", err)
	}
}

func TestExpiredPendingCommandStillLeasesForD1RecoveryCheck(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	in := testInput(now)
	if _, _, err := store.submit(in, now); err != nil {
		t.Fatal(err)
	}
	leased, err := store.lease("lease_123456789012", 10, now.Add(25*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(leased) != 1 || leased[0].CommandID != in.CommandID {
		t.Fatalf("expired command was not offered for D1 reconciliation: %#v", leased)
	}
}

func TestSignedCommandLeaseAndAck(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := handlers(store, testSecret)
	now := time.Now().UTC()
	input := testInput(now)
	body, _ := json.Marshal(input)
	req := signedRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_submit_123456", now)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit status=%d body=%s", rec.Code, rec.Body.String())
	}
	leaseBody := []byte(`{"lease_id":"lease_123456789012","limit":10}`)
	req = signedRequest(t, http.MethodPost, "/v1/journal/lease", leaseBody, "nonce_lease_1234567", now.Add(time.Second))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), input.CommandID) {
		t.Fatalf("lease status=%d body=%s", rec.Code, rec.Body.String())
	}
	ackBody := []byte(`{"command_id":"command_1234567890","lease_id":"lease_123456789012","status":"applied","reason":""}`)
	req = signedRequest(t, http.MethodPost, "/v1/journal/ack", ackBody, "nonce_ack_12345678", now.Add(2*time.Second))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ack status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestNonceReplayRejected(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	body, _ := json.Marshal(testInput(now))
	h := handlers(store, testSecret)
	req := signedRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_replay_123456", now)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatal(rec.Code)
	}
	req = signedRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_replay_123456", now)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed nonce status=%d", rec.Code)
	}
}

func TestJournalRejectsInvalidSignatureAndExpiredCommand(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	body, _ := json.Marshal(testInput(now))
	h := handlers(store, testSecret)
	req := signedRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_bad_sig_123456", now)
	req.Header.Set("X-Testagram-Signature", strings.Repeat("0", 64))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad signature status=%d", rec.Code)
	}
	in := testInput(now)
	in.ExpiresAt = now.Add(-time.Second).Unix()
	if _, _, err := store.submit(in, now); err == nil {
		t.Fatal("expired command accepted")
	}
}

func TestJournalRejectsInvalidRetainedState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	state := journalState{Version: 1, NextSequence: 1, Commands: []commandRecord{{commandInput: commandInput{CommandID: "command_1234567890", Operation: "reaction.set.v1", ActorID: "user_1234567890", PostKey: "post", Liked: true, CreatedAt: 1, ExpiresAt: 3601}, PayloadSHA256: strings.Repeat("a", 64), Sequence: 1, Status: "mystery", UpdatedAt: 2}}, Nonces: []nonceRecord{}}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openJournal(path); err == nil {
		t.Fatal("invalid retained state status accepted")
	}
}

func TestJournalRejectsSymlinkState(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.json")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := openJournal(path); err == nil {
		t.Fatal("symlink state path accepted")
	}
}

func TestOnlyLiteralLoopbackAddressesAccepted(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:8791", "[::1]:8791", "0.0.0.0:8791", ":8791", "localhost:8791", "192.0.2.1:8791"} {
		host, _, err := net.SplitHostPort(addr)
		got := err == nil && net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
		want := addr == "127.0.0.1:8791" || addr == "[::1]:8791"
		if got != want {
			t.Fatalf("%s got %v want %v", addr, got, want)
		}
	}
}
