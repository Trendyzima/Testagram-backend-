package main

import (
	"bytes"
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

	"github.com/Trendyzima/Testagram-backend-/internal/quota"
)

const testAccessClientID = "testagram-access-client"
const testAccessClientSecret = "0123456789abcdef0123456789abcdef"
const testJournalHMACKey = "journal-hmac-test-key-0123456789abcdef0123456789"

func accessRequest(t *testing.T, method, path string, body []byte, nonce string, now time.Time) *http.Request {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	ts := strconv.FormatInt(now.Unix(), 10)
	req.Header.Set("X-Testagram-Timestamp", ts)
	req.Header.Set("X-Testagram-Nonce", nonce)
	req.Header.Set("X-Testagram-Signature", journalRequestSignature([]byte(testJournalHMACKey), method, path, ts, nonce, body))
	req.Header.Set("CF-Access-Client-Id", testAccessClientID)
	req.Header.Set("CF-Access-Client-Secret", testAccessClientSecret)
	return req
}

func testInput(now time.Time) commandInput {
	return commandInput{CommandID: "command_1234567890", Operation: "reaction.set.v1", ActorID: "user_1234567890", PostKey: "https://blog.example/2026/12/post.html", Liked: true, CreatedAt: now.Unix(), ExpiresAt: now.Add(time.Hour).Unix()}
}

func TestCommandDigestMatchesWorkerJSONStringForHTMLCharacters(t *testing.T) {
	now := time.Now().UTC()
	in := testInput(now)
	badReaction := in
	badReaction.GoogleSub = "unexpected-google-subject"
	if err := validateCommand(badReaction, now); err == nil {
		t.Fatal("reaction command accepted Blogger-only Google identity metadata")
	}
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

func TestHMACAndAccessAuthenticatedCommandLeaseAndAck(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	h := handlers(store, testJournalHMACKey, testAccessClientID, testAccessClientSecret, nil)
	now := time.Now().UTC()
	input := testInput(now)
	body, _ := json.Marshal(input)
	req := accessRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_submit_123456", now)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit status=%d body=%s", rec.Code, rec.Body.String())
	}
	leaseBody := []byte(`{"lease_id":"lease_123456789012","limit":10}`)
	req = accessRequest(t, http.MethodPost, "/v1/journal/lease", leaseBody, "nonce_lease_1234567", now.Add(time.Second))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), input.CommandID) {
		t.Fatalf("lease status=%d body=%s", rec.Code, rec.Body.String())
	}
	ackBody := []byte(`{"command_id":"command_1234567890","lease_id":"lease_123456789012","status":"applied","reason":""}`)
	req = accessRequest(t, http.MethodPost, "/v1/journal/ack", ackBody, "nonce_ack_12345678", now.Add(2*time.Second))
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
	h := handlers(store, testJournalHMACKey, testAccessClientID, testAccessClientSecret, nil)
	req := accessRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_replay_123456", now)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatal(rec.Code)
	}
	req = accessRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_replay_123456", now)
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
	h := handlers(store, testJournalHMACKey, testAccessClientID, testAccessClientSecret, nil)
	req := accessRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_bad_sig_123456", now)
	req.Header.Set("CF-Access-Client-Secret", strings.Repeat("0", 32))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad Access service token status=%d", rec.Code)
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

func TestBloggerReconcileCommandPersistsAndIsIdempotent(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	in := commandInput{
		CommandID: "blogger_cmd_123456789",
		Operation: "blogger.blogs.reconcile.v1",
		ActorID:   "user_1234567890",
		GoogleSub: "google-subject-123456789",
		PostKey:   "",
		Liked:     false,
		Blogs: []journalBlog{{
			ID:   "123456789012345",
			Name: "My Blog",
			URL:  "https://member.example.ke/",
			Role: "ADMIN",
		}},
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(time.Hour).Unix(),
	}
	first, duplicate, err := store.submit(in, now)
	if err != nil || duplicate || first.Status != "pending" {
		t.Fatalf("submit: %#v duplicate=%v err=%v", first, duplicate, err)
	}
	second, duplicate, err := store.submit(in, now)
	if err != nil || !duplicate || second.CommandID != first.CommandID {
		t.Fatalf("duplicate: %#v duplicate=%v err=%v", second, duplicate, err)
	}
	changed := in
	changed.Blogs = []journalBlog{{
		ID:   "987654321098765",
		Name: "Different",
		URL:  "https://other.example/",
		Role: "AUTHOR",
	}}
	if _, _, err := store.submit(changed, now); err != errConflict {
		t.Fatalf("changed payload must conflict, got %v", err)
	}
}

func TestBloggerReconcileDigestMatchesWorkerJSON(t *testing.T) {
	now := time.Unix(1798700000, 0).UTC()
	in := commandInput{
		CommandID: "blogger_cmd_123456789",
		Operation: "blogger.blogs.reconcile.v1",
		ActorID:   "user_1234567890",
		GoogleSub: "google-subject-123456789",
		PostKey:   "",
		Liked:     false,
		Blogs: []journalBlog{{
			ID:   "123456789012345",
			Name: "My Blog",
			URL:  "https://member.example.ke/",
			Role: "ADMIN",
		}},
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(time.Hour).Unix(),
	}
	got, err := commandDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	canonical := []byte(`{"command_id":"blogger_cmd_123456789","operation":"blogger.blogs.reconcile.v1","actor_id":"user_1234567890","google_sub":"google-subject-123456789","post_key":"","liked":false,"blogs":[{"id":"123456789012345","name":"My Blog","url":"https://member.example.ke/","role":"ADMIN"}],"created_at":` + strconv.FormatInt(in.CreatedAt, 10) + `,"expires_at":` + strconv.FormatInt(in.ExpiresAt, 10) + `}`)
	sum := sha256.Sum256(canonical)
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("digest mismatch: got %s want %s", got, hex.EncodeToString(sum[:]))
	}
}

func TestBloggerReconcileCommandRejectsUnsafePayload(t *testing.T) {
	now := time.Now().UTC()
	base := commandInput{
		CommandID: "blogger_cmd_123456789",
		Operation: "blogger.blogs.reconcile.v1",
		ActorID:   "user_1234567890",
		GoogleSub: "google-subject-123456789",
		Blogs: []journalBlog{{
			ID:   "123456789012345",
			Name: "My Blog",
			URL:  "https://member.example/",
			Role: "ADMIN",
		}},
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(time.Hour).Unix(),
	}
	cases := []commandInput{base}
	badRole := base
	badRole.Blogs = []journalBlog{{ID: "123456789012345", Name: "Blog", URL: "https://example.com", Role: "READER"}}
	cases = append(cases, badRole)
	badURL := base
	badURL.Blogs = []journalBlog{{ID: "123456789012345", Name: "Blog", URL: "javascript:alert(1)", Role: "ADMIN"}}
	cases = append(cases, badURL)
	badID := base
	badID.Blogs = []journalBlog{{ID: "not-a-blog", Name: "Blog", URL: "https://example.com", Role: "ADMIN"}}
	cases = append(cases, badID)
	duplicate := base
	duplicate.Blogs = []journalBlog{
		{ID: "123456789012345", Name: "A", URL: "https://a.example", Role: "ADMIN"},
		{ID: "123456789012345", Name: "B", URL: "https://b.example", Role: "AUTHOR"},
	}
	cases = append(cases, duplicate)
	for i, in := range cases {
		if i == 0 {
			continue
		}
		if err := validateCommand(in, now); err == nil {
			t.Fatalf("unsafe payload %d accepted", i)
		}
	}
	missingSubject := base
	missingSubject.GoogleSub = ""
	if err := validateCommand(missingSubject, now); err == nil {
		t.Fatal("Blogger command without verified Google subject accepted")
	}
	httpCustomDomain := base
	httpCustomDomain.Blogs = []journalBlog{{ID: "123456789012345", Name: "Custom domain", URL: "http://creator.example/blog", Role: "AUTHOR"}}
	if err := validateCommand(httpCustomDomain, now); err != nil {
		t.Fatalf("valid Blogger custom-domain HTTP URL rejected: %v", err)
	}
}

func testBloggerSyncInput(now time.Time) commandInput {
	return commandInput{
		CommandID: "blogger_sync_123456789",
		Operation: "blogger.blog.sync.v1",
		ActorID:   "user_1234567890",
		GoogleSub: "google-subject-123456789",
		BlogID:    "123456789012345",
		PostKey:   "",
		Liked:     false,
		CreatedAt: now.Unix(),
		ExpiresAt: now.Add(24 * time.Hour).Unix(),
	}
}

func TestBloggerSyncCommandPersistsAndIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	in := testBloggerSyncInput(now)
	first, duplicate, err := store.submit(in, now)
	if err != nil || duplicate || first.Status != "pending" {
		t.Fatalf("first submit: %#v duplicate=%v err=%v", first, duplicate, err)
	}
	second, duplicate, err := store.submit(in, now.Add(3*time.Minute))
	if err != nil || !duplicate || second.PayloadSHA256 != first.PayloadSHA256 {
		t.Fatalf("duplicate submit: %#v duplicate=%v err=%v", second, duplicate, err)
	}
}

func TestBloggerSyncDigestMatchesWorkerJSON(t *testing.T) {
	now := time.Unix(1798700000, 0).UTC()
	in := testBloggerSyncInput(now)
	got, err := commandDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	canonical := []byte("{\"command_id\":\"blogger_sync_123456789\",\"operation\":\"blogger.blog.sync.v1\",\"actor_id\":\"user_1234567890\",\"google_sub\":\"google-subject-123456789\",\"blog_id\":\"123456789012345\",\"post_key\":\"\",\"liked\":false,\"created_at\":" + strconv.FormatInt(in.CreatedAt, 10) + ",\"expires_at\":" + strconv.FormatInt(in.ExpiresAt, 10) + "}")
	sum := sha256.Sum256(canonical)
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("digest mismatch: got %s want %s", got, hex.EncodeToString(sum[:]))
	}
}

func TestBloggerSyncRejectsUnsafePayload(t *testing.T) {
	now := time.Now().UTC()
	base := testBloggerSyncInput(now)
	cases := []commandInput{base}
	badID := base
	badID.BlogID = "not-a-blog"
	cases = append(cases, badID)
	missingSubject := base
	missingSubject.GoogleSub = ""
	cases = append(cases, missingSubject)
	mixedPost := base
	mixedPost.PostKey = "https://example.test/post"
	cases = append(cases, mixedPost)
	mixedBlogs := base
	mixedBlogs.Blogs = []journalBlog{{ID: "123456789012345", Name: "Blog", URL: "https://example.test", Role: "AUTHOR"}}
	cases = append(cases, mixedBlogs)
	for i, in := range cases {
		if i == 0 {
			continue
		}
		if err := validateCommand(in, now); err == nil {
			t.Fatalf("unsafe Blogger sync payload %d accepted", i)
		}
	}
}

func testBloggerGrantInput(now time.Time) commandInput {
	return commandInput{
		CommandID:             "blogger_grant_123456789",
		Operation:             "blogger.blogs.reconcile.v1",
		ActorID:               "user_1234567890",
		GoogleSub:             "google-subject-123456789",
		EncryptedRefreshToken: strings.Repeat("A", 64),
		PostKey:               "",
		Liked:                 false,
		CreatedAt:             now.Unix(),
		ExpiresAt:             now.Add(24 * time.Hour).Unix(),
	}
}

func TestBloggerGrantCommandPersistsAndRedactsEncryptedTokenAfterAck(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store, err := openJournal(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	in := testBloggerGrantInput(now)
	first, duplicate, err := store.submit(in, now)
	if err != nil || duplicate || first.Status != "pending" {
		t.Fatalf("submit: %#v duplicate=%v err=%v", first, duplicate, err)
	}
	second, duplicate, err := store.submit(in, now.Add(3*time.Minute))
	if err != nil || !duplicate || second.PayloadSHA256 != first.PayloadSHA256 {
		t.Fatalf("duplicate: %#v duplicate=%v err=%v", second, duplicate, err)
	}
	leased, err := store.lease("lease_123456789012", 1, now.Add(4*time.Minute))
	if err != nil || len(leased) != 1 || leased[0].EncryptedRefreshToken != in.EncryptedRefreshToken {
		t.Fatalf("lease: %#v err=%v", leased, err)
	}
	if err := store.acknowledge(in.CommandID, "lease_123456789012", "applied", "", now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	record := store.snapshot().Commands[0]
	if record.EncryptedRefreshToken != "" || !record.SensitivePayloadRedacted {
		t.Fatalf("terminal grant retained ciphertext: %#v", record)
	}
	store.Close()
	reopened, err := openJournal(path)
	if err != nil {
		t.Fatalf("redacted journal state must reopen safely: %v", err)
	}
	defer reopened.Close()
	if got := reopened.snapshot().Commands[0]; got.EncryptedRefreshToken != "" || !got.SensitivePayloadRedacted {
		t.Fatalf("reopened terminal record retained ciphertext: %#v", got)
	}
}

func TestBloggerGrantCommandDigestMatchesWorkerJSON(t *testing.T) {
	now := time.Unix(1798700000, 0).UTC()
	in := testBloggerGrantInput(now)
	got, err := commandDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	canonical := []byte("{\"command_id\":\"blogger_grant_123456789\",\"operation\":\"blogger.blogs.reconcile.v1\",\"actor_id\":\"user_1234567890\",\"google_sub\":\"google-subject-123456789\",\"encrypted_refresh_token\":\"" + in.EncryptedRefreshToken + "\",\"post_key\":\"\",\"liked\":false,\"created_at\":" + strconv.FormatInt(in.CreatedAt, 10) + ",\"expires_at\":" + strconv.FormatInt(in.ExpiresAt, 10) + "}")
	sum := sha256.Sum256(canonical)
	if got != hex.EncodeToString(sum[:]) {
		t.Fatalf("digest mismatch: got %s want %s", got, hex.EncodeToString(sum[:]))
	}
}

func TestBloggerGrantCommandRejectsPlaintextAndMixedPayloads(t *testing.T) {
	now := time.Now().UTC()
	base := testBloggerGrantInput(now)
	badPlaintext := base
	badPlaintext.EncryptedRefreshToken = "plain-google-refresh-token"
	mixedBlogs := base
	mixedBlogs.Blogs = []journalBlog{{ID: "123456789012345", Name: "Blog", URL: "https://example.test", Role: "ADMIN"}}
	missingSubject := base
	missingSubject.GoogleSub = ""
	for i, in := range []commandInput{badPlaintext, mixedBlogs, missingSubject} {
		if err := validateCommand(in, now); err == nil {
			t.Fatalf("unsafe grant payload %d accepted", i)
		}
	}
}

func TestBloggerGrantCommandLifetimeMatchesBoundedJournalRetention(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	in := testBloggerGrantInput(now)
	in.ExpiresAt = in.CreatedAt + int64(commandRetention/time.Second)
	if err := validateCommand(in, now); err != nil {
		t.Fatalf("seven-day encrypted Blogger grant command should be accepted: %v", err)
	}
	in.ExpiresAt++
	if err := validateCommand(in, now); err == nil {
		t.Fatal("command lifetime beyond journal retention must be rejected")
	}
}

func TestJournalRejectsInvalidHMACSignature(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now().UTC()
	body, err := json.Marshal(testInput(now))
	if err != nil {
		t.Fatal(err)
	}
	req := accessRequest(t, http.MethodPost, "/v1/journal/commands", body, "nonce_bad_hmac_123456", now)
	req.Header.Set("X-Testagram-Signature", strings.Repeat("0", 64))
	recorder := httptest.NewRecorder()
	handlers(store, testJournalHMACKey, testAccessClientID, testAccessClientSecret, nil).ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("bad HMAC status=%d", recorder.Code)
	}
}

func TestLoadD1JournalAccessCredentialsFromProtectedFiles(t *testing.T) {
	dir := t.TempDir()
	idPath := filepath.Join(dir, "access-client-id")
	secretPath := filepath.Join(dir, "access-client-secret")
	if err := os.WriteFile(idPath, []byte("journal-client-id\n"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretPath, []byte("journal-client-secret-value\n"), 0400); err != nil {
		t.Fatal(err)
	}
	t.Setenv("D1_JOURNAL_ACCESS_CLIENT_ID", "")
	t.Setenv("D1_JOURNAL_ACCESS_CLIENT_SECRET", "")
	t.Setenv("D1_JOURNAL_ACCESS_CLIENT_ID_FILE", idPath)
	t.Setenv("D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE", secretPath)
	id, err := loadProtectedSecret("D1_JOURNAL_ACCESS_CLIENT_ID", "D1_JOURNAL_ACCESS_CLIENT_ID_FILE")
	if err != nil || id != "journal-client-id" {
		t.Fatalf("journal Access ID load mismatch: %q %v", id, err)
	}
	secret, err := loadProtectedSecret("D1_JOURNAL_ACCESS_CLIENT_SECRET", "D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE")
	if err != nil || secret != "journal-client-secret-value" {
		t.Fatalf("journal Access secret load mismatch: %q %v", secret, err)
	}
}

func TestLoadD1JournalAccessCredentialsRejectUnsafeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unsafe-secret")
	if err := os.WriteFile(path, []byte("secret"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("D1_JOURNAL_ACCESS_CLIENT_SECRET", "")
	t.Setenv("D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE", path)
	if _, err := loadProtectedSecret("D1_JOURNAL_ACCESS_CLIENT_SECRET", "D1_JOURNAL_ACCESS_CLIENT_SECRET_FILE"); err == nil {
		t.Fatal("group/world-readable credential file was accepted")
	}
}

func TestSafeListenAddress(t *testing.T) {
	cases := []struct {
		name                string
		address             string
		allowPrivateNetwork bool
		want                bool
	}{
		{name: "IPv4 loopback by default", address: "127.0.0.1:8791", want: true},
		{name: "IPv6 loopback by default", address: "[::1]:8791", want: true},
		{name: "wildcard denied by default", address: "0.0.0.0:8791", want: false},
		{name: "wildcard allowed only with private-network opt-in", address: "0.0.0.0:8791", allowPrivateNetwork: true, want: true},
		{name: "public IPv4 never allowed", address: "203.0.113.10:8791", allowPrivateNetwork: true, want: false},
		{name: "IPv6 wildcard never allowed", address: "[::]:8791", allowPrivateNetwork: true, want: false},
		{name: "hostname never allowed", address: "d1-journal:8791", allowPrivateNetwork: true, want: false},
		{name: "malformed address rejected", address: ":8791", allowPrivateNetwork: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeListenAddress(tc.address, tc.allowPrivateNetwork); got != tc.want {
				t.Fatalf("safeListenAddress(%q, %v) = %v, want %v", tc.address, tc.allowPrivateNetwork, got, tc.want)
			}
		})
	}
}


func TestContinuityStatusAndRecoveryRoutesAreAccessAndHMACProtected(t *testing.T) {
	store, err := openJournal(filepath.Join(t.TempDir(), "state.json"))
	if err != nil { t.Fatal(err) }
	defer store.Close()
	quotaStore := &quota.QuotaStateStore{Path: filepath.Join(t.TempDir(), "quota.json")}
	controller := &quota.LifecycleController{Store: quotaStore, Policy: quota.QuotaPolicy{WarningFraction: .70, CriticalFraction: .90, MaxSampleAge: 20*time.Minute}}
	now := time.Now().UTC()
	if err := controller.Activate("d1.rows_read", quota.QuotaWindowDaily, "worker.d1-error-classifier", now); err != nil { t.Fatal(err) }
	h := handlers(store, testJournalHMACKey, testAccessClientID, testAccessClientSecret, controller)
	statusBody := []byte("{\"resource\":\"d1.rows_read\"}")
	req := accessRequest(t, http.MethodPost, "/v1/continuity/status", statusBody, "nonce_status_123456", now)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\"state\":\"takeover\"") {
		t.Fatalf("status response=%d %s", rec.Code, rec.Body.String())
	}
	windowStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Unix()
	recoveryBody := []byte("{\"resource\":\"d1.rows_read\",\"window_start\":" + strconv.FormatInt(windowStart, 10) + ",\"observed_at\":" + strconv.FormatInt(now.Unix(), 10) + ",\"healthy_probes\":3,\"reconciliation_complete\":true}")
	req = accessRequest(t, http.MethodPost, "/v1/continuity/recovery", recoveryBody, "nonce_recovery_1234", now)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "\"restored\":false") {
		t.Fatalf("same-window recovery must remain in takeover: %d %s", rec.Code, rec.Body.String())
	}
	unauthorized := httptest.NewRequest(http.MethodPost, "/v1/continuity/status", bytes.NewReader(statusBody))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, unauthorized)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned status request accepted: %d", rec.Code)
	}
}
