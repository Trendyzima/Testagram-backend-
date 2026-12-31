package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/quota"
)

const (
	maxBodyBytes     = 64 * 1024
	maxStateBytes    = 1 << 20
	maxCommands      = 1000
	maxNonces        = 2000
	leaseDuration    = 2 * time.Minute
	commandRetention = 7 * 24 * time.Hour
	nonceRetention   = 10 * time.Minute
)

var (
	idPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{16,96}$`)
	actorPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	noncePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
)

type journalBlog struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
	Role string `json:"role"`
}

type commandInput struct {
	CommandID string        `json:"command_id"`
	Operation string        `json:"operation"`
	ActorID   string        `json:"actor_id"`
	PostKey   string        `json:"post_key"`
	Liked     bool          `json:"liked"`
	Blogs     []journalBlog `json:"blogs,omitempty"`
	CreatedAt int64         `json:"created_at"`
	ExpiresAt int64         `json:"expires_at"`
}

type commandRecord struct {
	commandInput
	PayloadSHA256 string `json:"payload_sha256"`
	Sequence      uint64 `json:"sequence"`
	Status        string `json:"status"`
	LeaseID       string `json:"lease_id,omitempty"`
	LeaseUntil    int64  `json:"lease_until,omitempty"`
	Attempts      int    `json:"attempts"`
	Reason        string `json:"reason,omitempty"`
	UpdatedAt     int64  `json:"updated_at"`
}

type nonceRecord struct {
	Value     string `json:"value"`
	ExpiresAt int64  `json:"expires_at"`
}

type journalState struct {
	Version      int             `json:"version"`
	NextSequence uint64          `json:"next_sequence"`
	Commands     []commandRecord `json:"commands"`
	Nonces       []nonceRecord   `json:"nonces"`
}

type journalStore struct {
	mu    sync.Mutex
	path  string
	state journalState
	lock  *os.File
}

var (
	errJournalFull = errors.New("journal capacity reached")
	errConflict    = errors.New("journal conflict")
	errLeaseBusy   = errors.New("journal lease busy")
)

func openJournal(path string) (*journalStore, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("journal state path must be absolute")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	lockPath := path + ".lock"
	if info, err := os.Lstat(lockPath); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return nil, errors.New("journal lock path is not a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lock.Chmod(0600); err != nil {
		lock.Close()
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("another journal process owns the state directory")
	}

	s := &journalStore{path: path, lock: lock, state: journalState{Version: 1, Commands: []commandRecord{}, Nonces: []nonceRecord{}}}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxStateBytes || info.Mode().Perm()&0077 != 0 {
			s.Close()
			return nil, errors.New("journal state file is unsafe or exceeds its size bound")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			s.Close()
			return nil, err
		}
		if err := decodeStrict(data, &s.state); err != nil {
			s.Close()
			return nil, err
		}
		if err := validateState(s.state); err != nil {
			s.Close()
			return nil, fmt.Errorf("unsafe journal state: %w", err)
		}
	} else if !os.IsNotExist(err) {
		s.Close()
		return nil, err
	} else if err := s.persist(s.state); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *journalStore) Close() {
	if s.lock != nil {
		_ = syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		_ = s.lock.Close()
		s.lock = nil
	}
}

func validateState(st journalState) error {
	if st.Version != 1 || st.Commands == nil || st.Nonces == nil {
		return errors.New("unsupported or incomplete journal state")
	}
	if len(st.Commands) > maxCommands || len(st.Nonces) > maxNonces {
		return errors.New("journal state exceeds record limits")
	}
	commandIDs := make(map[string]struct{}, len(st.Commands))
	sequences := make(map[uint64]struct{}, len(st.Commands))
	var maxSequence uint64
	for _, command := range st.Commands {
		if !idPattern.MatchString(command.CommandID) || !validJournalCommand(command.commandInput) ||
			command.ExpiresAt <= command.CreatedAt ||
			command.ExpiresAt-command.CreatedAt > int64(24*time.Hour/time.Second) ||
			command.Sequence == 0 || command.UpdatedAt <= 0 {
			return errors.New("invalid retained command")
		}
		if _, err := hex.DecodeString(command.PayloadSHA256); err != nil || len(command.PayloadSHA256) != 64 {
			return errors.New("invalid retained command digest")
		}
		if _, exists := commandIDs[command.CommandID]; exists {
			return errors.New("duplicate retained command ID")
		}
		if _, exists := sequences[command.Sequence]; exists {
			return errors.New("duplicate retained sequence")
		}
		commandIDs[command.CommandID] = struct{}{}
		sequences[command.Sequence] = struct{}{}
		if command.Sequence > maxSequence {
			maxSequence = command.Sequence
		}
		switch command.Status {
		case "pending":
			if command.LeaseID != "" || command.LeaseUntil != 0 {
				return errors.New("pending command has lease metadata")
			}
		case "leased":
			if !idPattern.MatchString(command.LeaseID) || command.LeaseUntil <= 0 {
				return errors.New("leased command lacks lease metadata")
			}
		case "applied", "rejected":
			if command.LeaseID != "" || command.LeaseUntil != 0 {
				return errors.New("terminal command retains lease metadata")
			}
		default:
			return errors.New("invalid retained command status")
		}
	}
	if st.NextSequence < maxSequence {
		return errors.New("journal sequence counter regressed")
	}
	nonces := make(map[string]struct{}, len(st.Nonces))
	for _, nonce := range st.Nonces {
		if !noncePattern.MatchString(nonce.Value) || nonce.ExpiresAt <= 0 {
			return errors.New("invalid retained nonce")
		}
		if _, exists := nonces[nonce.Value]; exists {
			return errors.New("duplicate retained nonce")
		}
		nonces[nonce.Value] = struct{}{}
	}
	return nil
}

func cloneState(in journalState) (journalState, error) {
	data, err := json.Marshal(in)
	if err != nil {
		return journalState{}, err
	}
	var out journalState
	if err := json.Unmarshal(data, &out); err != nil {
		return journalState{}, err
	}
	return out, nil
}

func (s *journalStore) update(fn func(*journalState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := cloneState(s.state)
	if err != nil {
		return err
	}
	pruneState(&next, time.Now().UTC())
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.persist(next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func pruneState(st *journalState, now time.Time) {
	nonceCutoff := now.Unix()
	nonces := st.Nonces[:0]
	for _, n := range st.Nonces {
		if n.ExpiresAt > nonceCutoff {
			nonces = append(nonces, n)
		}
	}
	st.Nonces = nonces
	commandCutoff := now.Add(-commandRetention).Unix()
	commands := st.Commands[:0]
	for _, c := range st.Commands {
		if (c.Status == "applied" || c.Status == "rejected") && c.UpdatedAt < commandCutoff {
			continue
		}
		commands = append(commands, c)
	}
	st.Commands = commands
}

func (s *journalStore) persist(st journalState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(data) > maxStateBytes {
		return errJournalFull
	}
	if info, err := os.Lstat(s.path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("journal state path changed to unsafe file")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".journal-state-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func commandDigest(in commandInput) (string, error) {
	// Match JavaScript JSON.stringify byte-for-byte. Go's default Marshal
	// escapes HTML-sensitive characters, while the Worker does not.
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(in); err != nil {
		return "", err
	}
	data := bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func validJournalCommand(in commandInput) bool {
	if !idPattern.MatchString(in.CommandID) || !actorPattern.MatchString(in.ActorID) {
		return false
	}
	switch in.Operation {
	case "reaction.set.v1":
		return in.PostKey != "" && len(in.PostKey) <= 2048 &&
			!strings.ContainsAny(in.PostKey, "\r\n\x00") && len(in.Blogs) == 0
	case "blogger.blogs.reconcile.v1":
		if in.PostKey != "" || in.Liked || len(in.Blogs) == 0 || len(in.Blogs) > 100 {
			return false
		}
		seen := make(map[string]struct{}, len(in.Blogs))
		for _, blog := range in.Blogs {
			if len(blog.ID) < 5 || len(blog.ID) > 30 || !regexp.MustCompile(`^[0-9]+package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/quota"
)

const (
	maxBodyBytes     = 64 * 1024
	maxStateBytes    = 1 << 20
	maxCommands      = 1000
	maxNonces        = 2000
	leaseDuration    = 2 * time.Minute
	commandRetention = 7 * 24 * time.Hour
	nonceRetention   = 10 * time.Minute
)

var (
	idPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{16,96}$`)
	actorPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	noncePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,128}$`)
)

type journalBlog struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
	Role string `json:"role"`
}

type commandInput struct {
	CommandID string        `json:"command_id"`
	Operation string        `json:"operation"`
	ActorID   string        `json:"actor_id"`
	PostKey   string        `json:"post_key"`
	Liked     bool          `json:"liked"`
	Blogs     []journalBlog `json:"blogs,omitempty"`
	CreatedAt int64         `json:"created_at"`
	ExpiresAt int64         `json:"expires_at"`
}

type commandRecord struct {
	commandInput
	PayloadSHA256 string `json:"payload_sha256"`
	Sequence      uint64 `json:"sequence"`
	Status        string `json:"status"`
	LeaseID       string `json:"lease_id,omitempty"`
	LeaseUntil    int64  `json:"lease_until,omitempty"`
	Attempts      int    `json:"attempts"`
	Reason        string `json:"reason,omitempty"`
	UpdatedAt     int64  `json:"updated_at"`
}

type nonceRecord struct {
	Value     string `json:"value"`
	ExpiresAt int64  `json:"expires_at"`
}

type journalState struct {
	Version      int             `json:"version"`
	NextSequence uint64          `json:"next_sequence"`
	Commands     []commandRecord `json:"commands"`
	Nonces       []nonceRecord   `json:"nonces"`
}

type journalStore struct {
	mu    sync.Mutex
	path  string
	state journalState
	lock  *os.File
}

var (
	errJournalFull = errors.New("journal capacity reached")
	errConflict    = errors.New("journal conflict")
	errLeaseBusy   = errors.New("journal lease busy")
)

func openJournal(path string) (*journalStore, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("journal state path must be absolute")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	lockPath := path + ".lock"
	if info, err := os.Lstat(lockPath); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return nil, errors.New("journal lock path is not a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lock.Chmod(0600); err != nil {
		lock.Close()
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("another journal process owns the state directory")
	}

	s := &journalStore{path: path, lock: lock, state: journalState{Version: 1, Commands: []commandRecord{}, Nonces: []nonceRecord{}}}
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxStateBytes || info.Mode().Perm()&0077 != 0 {
			s.Close()
			return nil, errors.New("journal state file is unsafe or exceeds its size bound")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			s.Close()
			return nil, err
		}
		if err := decodeStrict(data, &s.state); err != nil {
			s.Close()
			return nil, err
		}
		if err := validateState(s.state); err != nil {
			s.Close()
			return nil, fmt.Errorf("unsafe journal state: %w", err)
		}
	} else if !os.IsNotExist(err) {
		s.Close()
		return nil, err
	} else if err := s.persist(s.state); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *journalStore) Close() {
	if s.lock != nil {
		_ = syscall.Flock(int(s.lock.Fd()), syscall.LOCK_UN)
		_ = s.lock.Close()
		s.lock = nil
	}
}

func validateState(st journalState) error {
	if st.Version != 1 || st.Commands == nil || st.Nonces == nil {
		return errors.New("unsupported or incomplete journal state")
	}
	if len(st.Commands) > maxCommands || len(st.Nonces) > maxNonces {
		return errors.New("journal state exceeds record limits")
	}
	commandIDs := make(map[string]struct{}, len(st.Commands))
	sequences := make(map[uint64]struct{}, len(st.Commands))
	var maxSequence uint64
	for _, command := range st.Commands {
		if !idPattern.MatchString(command.CommandID) || !validJournalCommand(command.commandInput) ||
			command.ExpiresAt <= command.CreatedAt ||
			command.ExpiresAt-command.CreatedAt > int64(24*time.Hour/time.Second) ||
			command.Sequence == 0 || command.UpdatedAt <= 0 {
			return errors.New("invalid retained command")
		}
		if _, err := hex.DecodeString(command.PayloadSHA256); err != nil || len(command.PayloadSHA256) != 64 {
			return errors.New("invalid retained command digest")
		}
		if _, exists := commandIDs[command.CommandID]; exists {
			return errors.New("duplicate retained command ID")
		}
		if _, exists := sequences[command.Sequence]; exists {
			return errors.New("duplicate retained sequence")
		}
		commandIDs[command.CommandID] = struct{}{}
		sequences[command.Sequence] = struct{}{}
		if command.Sequence > maxSequence {
			maxSequence = command.Sequence
		}
		switch command.Status {
		case "pending":
			if command.LeaseID != "" || command.LeaseUntil != 0 {
				return errors.New("pending command has lease metadata")
			}
		case "leased":
			if !idPattern.MatchString(command.LeaseID) || command.LeaseUntil <= 0 {
				return errors.New("leased command lacks lease metadata")
			}
		case "applied", "rejected":
			if command.LeaseID != "" || command.LeaseUntil != 0 {
				return errors.New("terminal command retains lease metadata")
			}
		default:
			return errors.New("invalid retained command status")
		}
	}
	if st.NextSequence < maxSequence {
		return errors.New("journal sequence counter regressed")
	}
	nonces := make(map[string]struct{}, len(st.Nonces))
	for _, nonce := range st.Nonces {
		if !noncePattern.MatchString(nonce.Value) || nonce.ExpiresAt <= 0 {
			return errors.New("invalid retained nonce")
		}
		if _, exists := nonces[nonce.Value]; exists {
			return errors.New("duplicate retained nonce")
		}
		nonces[nonce.Value] = struct{}{}
	}
	return nil
}

func cloneState(in journalState) (journalState, error) {
	data, err := json.Marshal(in)
	if err != nil {
		return journalState{}, err
	}
	var out journalState
	if err := json.Unmarshal(data, &out); err != nil {
		return journalState{}, err
	}
	return out, nil
}

func (s *journalStore) update(fn func(*journalState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := cloneState(s.state)
	if err != nil {
		return err
	}
	pruneState(&next, time.Now().UTC())
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.persist(next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func pruneState(st *journalState, now time.Time) {
	nonceCutoff := now.Unix()
	nonces := st.Nonces[:0]
	for _, n := range st.Nonces {
		if n.ExpiresAt > nonceCutoff {
			nonces = append(nonces, n)
		}
	}
	st.Nonces = nonces
	commandCutoff := now.Add(-commandRetention).Unix()
	commands := st.Commands[:0]
	for _, c := range st.Commands {
		if (c.Status == "applied" || c.Status == "rejected") && c.UpdatedAt < commandCutoff {
			continue
		}
		commands = append(commands, c)
	}
	st.Commands = commands
}

func (s *journalStore) persist(st journalState) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if len(data) > maxStateBytes {
		return errJournalFull
	}
	if info, err := os.Lstat(s.path); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("journal state path changed to unsafe file")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".journal-state-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func commandDigest(in commandInput) (string, error) {
	// Match JavaScript JSON.stringify byte-for-byte. Go's default Marshal
	// escapes HTML-sensitive characters, while the Worker does not.
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(in); err != nil {
		return "", err
	}
	data := bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

).MatchString(blog.ID) ||
				len(blog.Name) > 200 || len(blog.URL) > 2048 ||
				(blog.Role != "ADMIN" && blog.Role != "AUTHOR") {
				return false
			}
			parsed, err := url.Parse(blog.URL)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
				(parsed.Hostname() != "blogger.com" && !strings.HasSuffix(parsed.Hostname(), ".blogspot.com") &&
				 !strings.HasSuffix(parsed.Hostname(), ".blogspot.co.ke")) {
				return false
			}
			if _, exists := seen[blog.ID]; exists { return false }
			seen[blog.ID] = struct{}{}
		}
		return true
	default:
		return false
	}
}

func validateCommand(in commandInput, now time.Time) error {
	if !validJournalCommand(in) {
		return errors.New("invalid journal command")
	}
	if in.CreatedAt < now.Add(-2*time.Minute).Unix() || in.CreatedAt > now.Add(2*time.Minute).Unix() ||
		in.ExpiresAt <= now.Unix() || in.ExpiresAt-in.CreatedAt > int64(24*time.Hour/time.Second) ||
		in.ExpiresAt <= in.CreatedAt {
		return errors.New("invalid journal command lifetime")
	}
	return nil
}

func (s *journalStore) submit(in commandInput, now time.Time) (commandRecord, bool, error) {
	digest, err := commandDigest(in)
	if err != nil {
		return commandRecord{}, false, err
	}
	var result commandRecord
	duplicate := false
	err = s.update(func(st *journalState) error {
		// Check stable command identity before the freshness window. A client may
		// retry after a lost response while the signed HTTP request itself is fresh.
		for _, existing := range st.Commands {
			if existing.CommandID == in.CommandID {
				if existing.PayloadSHA256 != digest {
					return errConflict
				}
				result, duplicate = existing, true
				return nil
			}
		}
		if err := validateCommand(in, now); err != nil {
			return err
		}
		if len(st.Commands) >= maxCommands {
			return errJournalFull
		}
		st.NextSequence++
		result = commandRecord{commandInput: in, PayloadSHA256: digest, Sequence: st.NextSequence, Status: "pending", Attempts: 0, UpdatedAt: now.Unix()}
		st.Commands = append(st.Commands, result)
		return nil
	})
	return result, duplicate, err
}

func (s *journalStore) consumeNonce(value string, now time.Time) error {
	if !noncePattern.MatchString(value) {
		return errors.New("invalid nonce")
	}
	return s.update(func(st *journalState) error {
		for _, n := range st.Nonces {
			if n.Value == value && n.ExpiresAt > now.Unix() {
				return errConflict
			}
		}
		if len(st.Nonces) >= maxNonces {
			return errJournalFull
		}
		st.Nonces = append(st.Nonces, nonceRecord{Value: value, ExpiresAt: now.Add(nonceRetention).Unix()})
		return nil
	})
}

func (s *journalStore) lease(leaseID string, limit int, now time.Time) ([]commandRecord, error) {
	if !idPattern.MatchString(leaseID) || limit < 1 || limit > 20 {
		return nil, errors.New("invalid lease request")
	}
	var leased []commandRecord
	err := s.update(func(st *journalState) error {
		for i := range st.Commands {
			c := &st.Commands[i]
			if c.Status == "leased" && c.LeaseUntil > now.Unix() {
				return errLeaseBusy
			}
			if c.Status == "leased" && c.LeaseUntil <= now.Unix() {
				c.Status, c.LeaseID, c.LeaseUntil = "pending", "", 0
			}
		}
		sort.Slice(st.Commands, func(i, j int) bool { return st.Commands[i].Sequence < st.Commands[j].Sequence })
		for i := range st.Commands {
			c := &st.Commands[i]
			if c.Status != "pending" {
				continue
			}
			// Expiry is evaluated by the Worker after it checks the D1 applied
			// ledger. A command may have committed to D1 before a crash but
			// missed its journal acknowledgement; never discard that recovery.
			if len(leased) >= limit {
				break
			}
			c.Status, c.LeaseID, c.LeaseUntil = "leased", leaseID, now.Add(leaseDuration).Unix()
			c.Attempts++
			c.UpdatedAt = now.Unix()
			leased = append(leased, *c)
		}
		return nil
	})
	return leased, err
}

func (s *journalStore) acknowledge(commandID, leaseID, status, reason string, now time.Time) error {
	if !idPattern.MatchString(commandID) || !idPattern.MatchString(leaseID) || (status != "applied" && status != "rejected") || len(reason) > 128 {
		return errors.New("invalid acknowledgement")
	}
	return s.update(func(st *journalState) error {
		for i := range st.Commands {
			c := &st.Commands[i]
			if c.CommandID != commandID {
				continue
			}
			if c.Status == status {
				return nil
			}
			if c.Status != "leased" || c.LeaseID != leaseID {
				return errConflict
			}
			c.Status, c.Reason, c.LeaseID, c.LeaseUntil, c.UpdatedAt = status, reason, "", 0, now.Unix()
			return nil
		}
		return errors.New("journal command not found")
	})
}

func (s *journalStore) snapshot() journalState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out, _ := cloneState(s.state)
	return out
}

func decodeStrict(data []byte, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("multiple JSON values are not allowed")
		}
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func readBody(r *http.Request) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBodyBytes {
		return nil, errors.New("request body too large")
	}
	return data, nil
}

func authorizeRequest(r *http.Request, body []byte, secret string, store *journalStore, now time.Time) error {
	if secret == "" || len(secret) < 32 {
		return errors.New("journal authentication is not configured")
	}
	ts := r.Header.Get("X-Testagram-Timestamp")
	nonce := r.Header.Get("X-Testagram-Nonce")
	signature := strings.ToLower(r.Header.Get("X-Testagram-Signature"))
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || now.Sub(time.Unix(unix, 0)) > 5*time.Minute || time.Unix(unix, 0).Sub(now) > 5*time.Minute {
		return errors.New("request timestamp outside allowed window")
	}
	if !noncePattern.MatchString(nonce) {
		return errors.New("invalid request nonce")
	}
	bodyHash := sha256.Sum256(body)
	canonical := strings.Join([]string{r.Method, r.URL.EscapedPath(), ts, nonce, hex.EncodeToString(bodyHash[:])}, "\n")
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(signature), []byte(expected)) {
		return errors.New("invalid request signature")
	}
	return store.consumeNonce(nonce, now)
}

func handlers(store *journalStore, secret string, lifecycle *quota.LifecycleController, snapshotStores ...*publicSnapshotStore) http.Handler {
	mux := http.NewServeMux()
	var snapshots *publicSnapshotStore
	if len(snapshotStores) > 0 {
		snapshots = snapshotStores[0]
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		if store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	})
	mux.HandleFunc("/v1/continuity/public-snapshots/put", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		if snapshots == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "public_snapshot_store_not_configured"})
			return
		}
		body, err := readSnapshotBody(r.Body)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "snapshot_body_too_large"})
			return
		}
		now := time.Now().UTC()
		if err := authorizeRequest(r, body, secret, store, now); err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var input publicSnapshotPutInput
		if err := decodeStrict(body, &input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_public_snapshot"})
			return
		}
		if err := snapshots.put(input, now); err != nil {
			if strings.Contains(err.Error(), "capacity") {
				writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": "public_snapshot_capacity_reached"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_public_snapshot"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"stored": true, "key": input.Key, "scope": "public-posts"})
	})
	mux.HandleFunc("/v1/continuity/public-snapshots/get", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		if snapshots == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "public_snapshot_store_not_configured"})
			return
		}
		body, err := readBody(r)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
			return
		}
		now := time.Now().UTC()
		if err := authorizeRequest(r, body, secret, store, now); err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var input publicSnapshotGetInput
		if err := decodeStrict(body, &input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_public_snapshot_lookup"})
			return
		}
		record, found, err := snapshots.get(input, now)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_public_snapshot_lookup"})
			return
		}
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "public_snapshot_not_found"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"scope": "public-posts", "key": record.Key, "created_at": record.CreatedAt, "expires_at": record.ExpiresAt, "payload": record.Payload})
	})
	mux.HandleFunc("/v1/continuity/quota-signal", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		if lifecycle == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "continuity_lifecycle_not_configured"})
			return
		}
		body, err := readBody(r)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
			return
		}
		now := time.Now().UTC()
		if err := authorizeRequest(r, body, secret, store, now); err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var input struct {
			Resource   string `json:"resource"`
			Window     string `json:"window"`
			ObservedAt int64  `json:"observed_at"`
		}
		if err := decodeStrict(body, &input); err != nil || input.ObservedAt <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_quota_signal"})
			return
		}
		if err := lifecycle.Activate(input.Resource, quota.QuotaWindow(input.Window), "worker.d1-error-classifier", time.Unix(input.ObservedAt, 0).UTC()); err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "quota_signal_rejected"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"resource": input.Resource, "state": quota.QuotaTakeover, "accepted": true})
	})
	mux.HandleFunc("/v1/journal/commands", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		body, err := readBody(r)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
			return
		}
		now := time.Now().UTC()
		if err := authorizeRequest(r, body, secret, store, now); err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var input commandInput
		if err := decodeStrict(body, &input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_command"})
			return
		}
		record, duplicate, err := store.submit(input, now)
		if err != nil {
			if errors.Is(err, errJournalFull) {
				writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": "journal_full"})
				return
			}
			if errors.Is(err, errConflict) {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "command_conflict"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_command"})
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"command_id": record.CommandID, "status": record.Status, "duplicate": duplicate})
	})
	mux.HandleFunc("/v1/journal/lease", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		body, err := readBody(r)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
			return
		}
		now := time.Now().UTC()
		if err := authorizeRequest(r, body, secret, store, now); err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var input struct {
			LeaseID string `json:"lease_id"`
			Limit   int    `json:"limit"`
		}
		if err := decodeStrict(body, &input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_lease"})
			return
		}
		commands, err := store.lease(input.LeaseID, input.Limit, now)
		if errors.Is(err, errLeaseBusy) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "lease_busy"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_lease"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"lease_id": input.LeaseID, "commands": commands})
	})
	mux.HandleFunc("/v1/journal/ack", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		body, err := readBody(r)
		if err != nil {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "body_too_large"})
			return
		}
		now := time.Now().UTC()
		if err := authorizeRequest(r, body, secret, store, now); err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		var input struct {
			CommandID string `json:"command_id"`
			LeaseID   string `json:"lease_id"`
			Status    string `json:"status"`
			Reason    string `json:"reason"`
		}
		if err := decodeStrict(body, &input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_ack"})
			return
		}
		if err := store.acknowledge(input.CommandID, input.LeaseID, input.Status, input.Reason, now); err != nil {
			if errors.Is(err, errConflict) {
				writeJSON(w, http.StatusConflict, map[string]string{"error": "ack_conflict"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_ack"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
	})
	return mux
}

func loopbackAddress(value string) bool {
	host, _, err := net.SplitHostPort(value)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func run() error {
	path := strings.TrimSpace(os.Getenv("D1_JOURNAL_STATE_PATH"))
	quotaPath := strings.TrimSpace(os.Getenv("D1_QUOTA_STATE_PATH"))
	secret := strings.TrimSpace(os.Getenv("D1_JOURNAL_HMAC_KEY"))
	if secret == "" {
		if keyPath := strings.TrimSpace(os.Getenv("D1_JOURNAL_HMAC_KEY_FILE")); keyPath != "" {
			keyBytes, err := os.ReadFile(keyPath)
			if err != nil {
				return errors.New("read D1 journal HMAC secret file failed")
			}
			secret = strings.TrimSpace(string(keyBytes))
		}
	}
	addr := strings.TrimSpace(os.Getenv("D1_JOURNAL_LISTEN_ADDR"))
	if addr == "" {
		addr = "127.0.0.1:8791"
	}
	if path == "" || len(secret) < 32 || !loopbackAddress(addr) {
		return errors.New("absolute state path, 32-byte HMAC key and loopback listener are required")
	}
	store, err := openJournal(path)
	if err != nil {
		return fmt.Errorf("open journal: %w", err)
	}
	defer store.Close()
	snapshotPath := strings.TrimSpace(os.Getenv("D1_PUBLIC_SNAPSHOT_STATE_PATH"))
	if snapshotPath == "" {
		snapshotPath = filepath.Join(filepath.Dir(path), "public-snapshots.json")
	}
	if filepath.Clean(snapshotPath) == filepath.Clean(path) {
		return errors.New("public snapshot state must be separate from journal command state")
	}
	if quotaPath != "" && (filepath.Clean(quotaPath) == filepath.Clean(path) || filepath.Clean(quotaPath) == filepath.Clean(snapshotPath)) {
		return errors.New("D1 quota state must be separate from journal and public snapshot state")
	}
	snapshots, err := openPublicSnapshotStore(snapshotPath)
	if err != nil {
		return fmt.Errorf("open public snapshot store: %w", err)
	}
	var lifecycle *quota.LifecycleController
	if quotaPath != "" {
		if !filepath.IsAbs(quotaPath) {
			return errors.New("D1 quota state path must be absolute")
		}
		quotaStore := &quota.QuotaStateStore{Path: quotaPath}
		if _, err := quotaStore.Load(); err != nil {
			return fmt.Errorf("open D1 quota state: %w", err)
		}
		lifecycle = &quota.LifecycleController{Store: quotaStore, Policy: quota.QuotaPolicy{WarningFraction: 0.70, CriticalFraction: 0.90, MaxSampleAge: 20 * time.Minute}}
	}
	server := &http.Server{Addr: addr, Handler: handlers(store, secret, lifecycle, snapshots), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
