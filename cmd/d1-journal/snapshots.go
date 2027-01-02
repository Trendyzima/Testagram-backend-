package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	publicSnapshotStateVersion  = 1
	publicSnapshotStateMaxBytes = 8 << 20
	publicSnapshotMaxCount      = 32
	publicSnapshotMaxBytes      = 256 << 10
	publicSnapshotTTL           = 5 * time.Minute
	publicSnapshotMaxEntries    = 100
)

var publicSnapshotKeyPattern = regexp.MustCompile(`^public-posts:v1:([1-9][0-9]{0,2}):(0|[1-9][0-9]{0,5})$`)

type publicSnapshotText struct {
	Text string `json:"$t"`
}
type publicSnapshotImage struct {
	Src string `json:"src,omitempty"`
}
type publicSnapshotThumbnail struct {
	URL string `json:"url"`
}
type publicSnapshotAuthor struct {
	Name  publicSnapshotText   `json:"name"`
	URI   publicSnapshotText   `json:"uri"`
	Image *publicSnapshotImage `json:"gd$image,omitempty"`
}
type publicSnapshotCategory struct {
	Term string `json:"term"`
}
type publicSnapshotLink struct {
	Rel  string `json:"rel"`
	Type string `json:"type,omitempty"`
	Href string `json:"href"`
}
type publicSnapshotEntry struct {
	ID        publicSnapshotText       `json:"id"`
	Provider  string                   `json:"provider"`
	Title     publicSnapshotText       `json:"title"`
	Content   publicSnapshotText       `json:"content"`
	Published publicSnapshotText       `json:"published"`
	Updated   publicSnapshotText       `json:"updated"`
	Author    []publicSnapshotAuthor   `json:"author"`
	Category  []publicSnapshotCategory `json:"category"`
	Thumbnail *publicSnapshotThumbnail `json:"media$thumbnail,omitempty"`
	Link      []publicSnapshotLink     `json:"link"`
}
type publicSnapshotFeed struct {
	Title   publicSnapshotText    `json:"title"`
	Entries []publicSnapshotEntry `json:"entry"`
	Total   publicSnapshotText    `json:"openSearch$totalResults"`
}
type publicSnapshotPayload struct {
	Feed publicSnapshotFeed `json:"feed"`
}

type publicSnapshotRecord struct {
	Key           string          `json:"key"`
	PayloadSHA256 string          `json:"payload_sha256"`
	CreatedAt     int64           `json:"created_at"`
	ExpiresAt     int64           `json:"expires_at"`
	LastAccess    int64           `json:"last_access"`
	Payload       json.RawMessage `json:"payload"`
}
type publicSnapshotState struct {
	Version int                    `json:"version"`
	Entries []publicSnapshotRecord `json:"entries"`
}
type publicSnapshotStore struct {
	mu    sync.Mutex
	path  string
	state publicSnapshotState
}
type publicSnapshotPutInput struct {
	Scope     string          `json:"scope"`
	Key       string          `json:"key"`
	CreatedAt int64           `json:"created_at"`
	ExpiresAt int64           `json:"expires_at"`
	Payload   json.RawMessage `json:"payload"`
}
type publicSnapshotGetInput struct {
	Scope string `json:"scope"`
	Key   string `json:"key"`
}

func emptyPublicSnapshotState() publicSnapshotState {
	return publicSnapshotState{Version: publicSnapshotStateVersion, Entries: []publicSnapshotRecord{}}
}

func validatePublicSnapshotKey(key string) bool {
	match := publicSnapshotKeyPattern.FindStringSubmatch(key)
	if match == nil {
		return false
	}
	maxResults, err1 := strconv.Atoi(match[1])
	startIndex, err2 := strconv.Atoi(match[2])
	return err1 == nil && err2 == nil && maxResults <= 500 && startIndex <= 100000
}

func validatePublicURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Port() == ""
}

func validatePublicSnapshotPayload(raw []byte) error {
	if len(raw) == 0 || len(raw) > publicSnapshotMaxBytes || !json.Valid(raw) {
		return errors.New("invalid public snapshot payload size or JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var payload publicSnapshotPayload
	if err := decoder.Decode(&payload); err != nil {
		return errors.New("public snapshot schema is invalid")
	}
	if payload.Feed.Title.Text == "" || len(payload.Feed.Title.Text) > 160 ||
		len(payload.Feed.Entries) > publicSnapshotMaxEntries ||
		payload.Feed.Total.Text == "" || len(payload.Feed.Total.Text) > 12 {
		return errors.New("public snapshot feed bounds are invalid")
	}
	if _, err := strconv.ParseUint(payload.Feed.Total.Text, 10, 64); err != nil {
		return errors.New("public snapshot total is invalid")
	}
	for _, entry := range payload.Feed.Entries {
		if entry.ID.Text == "" || len(entry.ID.Text) > 2048 || !validatePublicURL(entry.ID.Text) ||
			(entry.Provider != "blogger" && entry.Provider != "testagram" && entry.Provider != "youtube") ||
			len(entry.Title.Text) > 600 || len(entry.Content.Text) > 128*1024 ||
			entry.Published.Text == "" || len(entry.Published.Text) > 64 ||
			len(entry.Updated.Text) == 0 || len(entry.Updated.Text) > 64 ||
			len(entry.Author) == 0 || len(entry.Author) > 2 ||
			len(entry.Category) > 50 || len(entry.Link) == 0 || len(entry.Link) > 4 {
			return errors.New("public snapshot entry violates schema bounds")
		}
		for _, author := range entry.Author {
			if len(author.Name.Text) == 0 || len(author.Name.Text) > 160 || !validatePublicURL(author.URI.Text) {
				return errors.New("public snapshot author is invalid")
			}
			if author.Image != nil && author.Image.Src != "" && !validatePublicURL(author.Image.Src) {
				return errors.New("public snapshot author image is invalid")
			}
		}
		for _, category := range entry.Category {
			if len(category.Term) > 48 || strings.ContainsAny(category.Term, "\r\n\x00") {
				return errors.New("public snapshot category is invalid")
			}
		}
		if entry.Thumbnail != nil && !validatePublicURL(entry.Thumbnail.URL) {
			return errors.New("public snapshot thumbnail is invalid")
		}
		for _, link := range entry.Link {
			if link.Rel == "" || len(link.Rel) > 32 || !validatePublicURL(link.Href) {
				return errors.New("public snapshot link is invalid")
			}
		}
	}
	return nil
}

func openPublicSnapshotStore(path string) (*publicSnapshotStore, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("public snapshot state path must be absolute")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	state := emptyPublicSnapshotState()
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 ||
			info.Size() > publicSnapshotStateMaxBytes || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("public snapshot state file is unsafe or exceeds its size bound")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err := decodeStrict(raw, &state); err != nil {
			return nil, errors.New("public snapshot state is corrupt")
		}
		if state.Version != publicSnapshotStateVersion || state.Entries == nil || len(state.Entries) > publicSnapshotMaxCount {
			return nil, errors.New("public snapshot state version or entry count is invalid")
		}
		total := 0
		seen := map[string]bool{}
		for _, entry := range state.Entries {
			digest := sha256.Sum256(entry.Payload)
			if !validatePublicSnapshotKey(entry.Key) || seen[entry.Key] ||
				len(entry.PayloadSHA256) != 64 ||
				subtle.ConstantTimeCompare([]byte(entry.PayloadSHA256), []byte(hex.EncodeToString(digest[:]))) != 1 ||
				entry.CreatedAt <= 0 || entry.ExpiresAt <= entry.CreatedAt ||
				entry.ExpiresAt-entry.CreatedAt > int64(publicSnapshotTTL/time.Second) ||
				entry.LastAccess <= 0 || validatePublicSnapshotPayload(entry.Payload) != nil {
				return nil, errors.New("public snapshot state contains an invalid entry or digest")
			}
			seen[entry.Key] = true
			total += len(entry.Payload)
		}
		if total > publicSnapshotStateMaxBytes {
			return nil, errors.New("public snapshot state exceeds its aggregate byte bound")
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	store := &publicSnapshotStore{path: path, state: state}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		if err := store.persist(state); err != nil {
			return nil, err
		}
	}
	return store, nil
}

func (s *publicSnapshotStore) persist(state publicSnapshotState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	if len(raw) > publicSnapshotStateMaxBytes {
		return errors.New("public snapshot state capacity reached")
	}
	if info, err := os.Lstat(s.path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("public snapshot state path is unsafe")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".public-snapshots-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (s *publicSnapshotStore) prune(now time.Time) {
	kept := s.state.Entries[:0]
	for _, entry := range s.state.Entries {
		if entry.ExpiresAt > now.Unix() {
			kept = append(kept, entry)
		}
	}
	s.state.Entries = kept
}

func (s *publicSnapshotStore) put(input publicSnapshotPutInput, now time.Time) error {
	if input.Scope != "public-posts" || !validatePublicSnapshotKey(input.Key) ||
		input.CreatedAt < now.Add(-time.Minute).Unix() || input.CreatedAt > now.Add(time.Minute).Unix() ||
		input.ExpiresAt <= now.Unix() || input.ExpiresAt-input.CreatedAt > int64(publicSnapshotTTL/time.Second) ||
		validatePublicSnapshotPayload(input.Payload) != nil {
		return errors.New("public snapshot rejected")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := publicSnapshotState{Version: publicSnapshotStateVersion, Entries: append([]publicSnapshotRecord(nil), s.state.Entries...)}
	kept := next.Entries[:0]
	for _, entry := range next.Entries {
		if entry.ExpiresAt <= now.Unix() || entry.Key == input.Key {
			continue
		}
		kept = append(kept, entry)
	}
	next.Entries = kept
	digest := sha256.Sum256(input.Payload)
	next.Entries = append(next.Entries, publicSnapshotRecord{Key: input.Key, PayloadSHA256: hex.EncodeToString(digest[:]), CreatedAt: input.CreatedAt, ExpiresAt: input.ExpiresAt, LastAccess: now.Unix(), Payload: append(json.RawMessage(nil), input.Payload...)})
	for {
		total := 0
		for _, entry := range next.Entries {
			total += len(entry.Payload)
		}
		if len(next.Entries) <= publicSnapshotMaxCount && total <= publicSnapshotStateMaxBytes-(1<<20) {
			break
		}
		if len(next.Entries) <= 1 {
			return errors.New("public snapshot capacity reached")
		}
		sort.Slice(next.Entries, func(i, j int) bool { return next.Entries[i].LastAccess < next.Entries[j].LastAccess })
		next.Entries = next.Entries[1:]
	}
	if err := s.persist(next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func (s *publicSnapshotStore) get(input publicSnapshotGetInput, now time.Time) (publicSnapshotRecord, bool, error) {
	if input.Scope != "public-posts" || !validatePublicSnapshotKey(input.Key) {
		return publicSnapshotRecord{}, false, errors.New("invalid public snapshot lookup")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := publicSnapshotState{Version: publicSnapshotStateVersion, Entries: append([]publicSnapshotRecord(nil), s.state.Entries...)}
	kept := next.Entries[:0]
	var found *publicSnapshotRecord
	for i := range next.Entries {
		entry := &next.Entries[i]
		if entry.ExpiresAt <= now.Unix() {
			continue
		}
		kept = append(kept, *entry)
	}
	next.Entries = kept
	for i := range next.Entries {
		if next.Entries[i].Key == input.Key {
			digest := sha256.Sum256(next.Entries[i].Payload)
			if len(next.Entries[i].PayloadSHA256) != 64 ||
				subtle.ConstantTimeCompare([]byte(next.Entries[i].PayloadSHA256), []byte(hex.EncodeToString(digest[:]))) != 1 ||
				validatePublicSnapshotPayload(next.Entries[i].Payload) != nil {
				return publicSnapshotRecord{}, false, errors.New("public snapshot integrity check failed")
			}
			next.Entries[i].LastAccess = now.Unix()
			copy := next.Entries[i]
			found = &copy
			break
		}
	}
	if err := s.persist(next); err != nil {
		return publicSnapshotRecord{}, false, err
	}
	s.state = next
	if found == nil {
		return publicSnapshotRecord{}, false, nil
	}
	return *found, true, nil
}

func readSnapshotBody(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, publicSnapshotMaxBytes+8*1024+1))
	if err != nil {
		return nil, err
	}
	if len(data) > publicSnapshotMaxBytes+8*1024 {
		return nil, errors.New("snapshot request too large")
	}
	return data, nil
}
