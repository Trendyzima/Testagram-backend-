package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func publicSnapshotTestPayload() json.RawMessage {
	return json.RawMessage(`{"feed":{"title":{"$t":"Blueski public posts"},"entry":[{"id":{"$t":"https://blueski.top/posts/post-123"},"provider":"testagram","title":{"$t":"A public post"},"content":{"$t":"Public content"},"published":{"$t":"2026-12-30T10:00:00Z"},"updated":{"$t":"2026-12-30T10:00:00Z"},"author":[{"name":{"$t":"Public creator"},"uri":{"$t":"https://blueski.top/@creator"},"gd$image":{"src":"https://cdn.blueski.top/avatar.jpg"}}],"category":[{"term":"community"}],"link":[{"rel":"alternate","type":"text/html","href":"https://blueski.top/posts/post-123"}]}],"openSearch$totalResults":{"$t":"1"}}}`)
}

func snapshotPutInput(key string, now time.Time) publicSnapshotPutInput {
	return publicSnapshotPutInput{Scope: "public-posts", Key: key, CreatedAt: now.Unix(), ExpiresAt: now.Add(2 * time.Minute).Unix(), Payload: publicSnapshotTestPayload()}
}

func TestPublicSnapshotStorePersistsAndExpiresIndependently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "public-snapshots.json")
	store, err := openPublicSnapshotStore(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	input := snapshotPutInput("public-posts:v1:20:1", now)
	if err := store.put(input, now); err != nil {
		t.Fatal(err)
	}
	reopened, err := openPublicSnapshotStore(path)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := reopened.get(publicSnapshotGetInput{Scope: "public-posts", Key: input.Key}, now.Add(time.Second))
	if err != nil || !found || string(got.Payload) != string(input.Payload) {
		t.Fatalf("snapshot read: found=%v err=%v", found, err)
	}
	_, found, err = reopened.get(publicSnapshotGetInput{Scope: "public-posts", Key: input.Key}, now.Add(3*time.Minute))
	if err != nil || found {
		t.Fatalf("expired snapshot survived: found=%v err=%v", found, err)
	}
}

func TestPublicSnapshotStoreEvictsOnlyLeastRecentlyUsedSnapshots(t *testing.T) {
	store, err := openPublicSnapshotStore(filepath.Join(t.TempDir(), "snapshots.json"))
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Second)
	for i := 1; i <= publicSnapshotMaxCount; i++ {
		now := base.Add(time.Duration(i) * time.Second)
		key := "public-posts:v1:20:" + strconv.Itoa(i)
		if err := store.put(snapshotPutInput(key, now), now); err != nil {
			t.Fatalf("put %d: %v", i, err)
		}
	}
	hotKey := "public-posts:v1:20:1"
	if _, found, err := store.get(publicSnapshotGetInput{Scope: "public-posts", Key: hotKey}, base.Add(40*time.Second)); err != nil || !found {
		t.Fatalf("touch hot snapshot: found=%v err=%v", found, err)
	}
	newKey := "public-posts:v1:20:33"
	if err := store.put(snapshotPutInput(newKey, base.Add(41*time.Second)), base.Add(41*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.get(publicSnapshotGetInput{Scope: "public-posts", Key: hotKey}, base.Add(42*time.Second)); err != nil || !found {
		t.Fatalf("hot snapshot evicted: found=%v err=%v", found, err)
	}
	coldKey := "public-posts:v1:20:2"
	if _, found, err := store.get(publicSnapshotGetInput{Scope: "public-posts", Key: coldKey}, base.Add(42*time.Second)); err != nil || found {
		t.Fatalf("least-recently-used snapshot was retained: found=%v err=%v", found, err)
	}
}

func TestPublicSnapshotStoreRejectsPayloadDigestMismatch(t *testing.T) {
	store, err := openPublicSnapshotStore(filepath.Join(t.TempDir(), "snapshots.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	input := snapshotPutInput("public-posts:v1:20:1", now)
	if err := store.put(input, now); err != nil {
		t.Fatal(err)
	}
	store.state.Entries[0].Payload = append(store.state.Entries[0].Payload, ' ')
	_, found, err := store.get(publicSnapshotGetInput{Scope: "public-posts", Key: input.Key}, now.Add(time.Second))
	if err == nil || found {
		t.Fatalf("digest mismatch was served: found=%v err=%v", found, err)
	}
}

func TestPublicSnapshotRejectsPrivateOrUnboundedPayloadShapes(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name  string
		input publicSnapshotPutInput
	}{
		{name: "wrong scope", input: func() publicSnapshotPutInput {
			x := snapshotPutInput("public-posts:v1:20:1", now)
			x.Scope = "private-feed"
			return x
		}()},
		{name: "invalid key", input: func() publicSnapshotPutInput { x := snapshotPutInput("all-users", now); return x }()},
		{name: "unexpected private field", input: func() publicSnapshotPutInput {
			x := snapshotPutInput("public-posts:v1:20:1", now)
			x.Payload = json.RawMessage(`{"feed":{"title":{"$t":"Public"},"entry":[],"openSearch$totalResults":{"$t":"0"},"private":true}}`)
			return x
		}()},
		{name: "oversized ttl", input: func() publicSnapshotPutInput {
			x := snapshotPutInput("public-posts:v1:20:1", now)
			x.ExpiresAt = now.Add(6 * time.Minute).Unix()
			return x
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := openPublicSnapshotStore(filepath.Join(t.TempDir(), "snapshots.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := store.put(tc.input, now); err == nil {
				t.Fatal("unsafe snapshot accepted")
			}
		})
	}
}

func TestPublicSnapshotEndpointsRequireAccessAuthenticatedRequests(t *testing.T) {
	journal, err := openJournal(filepath.Join(t.TempDir(), "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	snapshots, err := openPublicSnapshotStore(filepath.Join(t.TempDir(), "public-snapshots.json"))
	if err != nil {
		t.Fatal(err)
	}
	h := handlers(journal, testJournalHMACKey, testAccessClientID, testAccessClientSecret, nil, snapshots)
	now := time.Now().UTC().Truncate(time.Second)
	input := snapshotPutInput("public-posts:v1:20:1", now)
	inputBody, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	put := accessRequest(t, http.MethodPost, "/v1/continuity/public-snapshots/put", inputBody, "nonce_snapshot_put_123", now)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, put)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("put status=%d body=%s", rec.Code, rec.Body.String())
	}
	getBody := []byte(`{"scope":"public-posts","key":"public-posts:v1:20:1"}`)
	get := accessRequest(t, http.MethodPost, "/v1/continuity/public-snapshots/get", getBody, "nonce_snapshot_get_123", now.Add(time.Second))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, get)
	if rec.Code != http.StatusOK {
		t.Fatalf("get status=%d body=%s", rec.Code, rec.Body.String())
	}
	unsigned := httptest.NewRequest(http.MethodPost, "/v1/continuity/public-snapshots/get", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, unsigned)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned get status=%d", rec.Code)
	}
}


func TestPublicSnapshotStoreAcceptsZeroBasedFirstPageKey(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	store, err := openPublicSnapshotStore(filepath.Join(t.TempDir(), "snapshots.json"))
	if err != nil { t.Fatal(err) }
	input := snapshotPutInput("public-posts:v1:20:0", now)
	if err := store.put(input, now); err != nil {
		t.Fatalf("zero-based first page snapshot rejected: %v", err)
	}
	got, found, err := store.get(publicSnapshotGetInput{Scope: "public-posts", Key: input.Key}, now.Add(time.Second))
	if err != nil || !found || string(got.Payload) != string(input.Payload) {
		t.Fatalf("zero-based first page snapshot unavailable: found=%v err=%v", found, err)
	}
}
