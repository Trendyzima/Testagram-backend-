package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxAuthNonceRecords      = 50000
	authNonceCleanupInterval = 30 * time.Second
)

var authNonceFilename = regexp.MustCompile(`^[a-f0-9]{64}\.nonce$`)

// nonceStore persists one-use request nonces in the same durable spool volume
// as temporary manifests. This prevents a process restart from reopening the
// five-minute signature replay window. Files contain only an expiry timestamp;
// the nonce itself is represented by a SHA-256 filename.
type nonceStore struct {
	dir         string
	mu          sync.Mutex
	count       int
	lastCleanup time.Time
}

func newNonceStore(dir string) (*nonceStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("nonce directory is required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	store := &nonceStore{dir: dir}
	if err := store.cleanup(time.Now()); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *nonceStore) cleanup(now time.Time) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	active := 0
	for _, entry := range entries {
		if entry.IsDir() || !authNonceFilename.MatchString(entry.Name()) {
			return fmt.Errorf("invalid replay nonce store entry")
		}
		path := filepath.Join(s.dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > 20 {
			return errors.New("invalid replay nonce record")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		expiresUnixNano, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if err != nil || expiresUnixNano <= 0 {
			return errors.New("invalid replay nonce expiry")
		}
		if !time.Unix(0, expiresUnixNano).After(now) {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			continue
		}
		active++
	}
	if active > maxAuthNonceRecords {
		return errors.New("replay nonce store exceeds its bounded capacity")
	}
	s.count = active
	s.lastCleanup = now
	return nil
}

func (s *nonceStore) consume(nonce string, expiresAt, now time.Time) bool {
	if s == nil || nonce == "" || !expiresAt.After(now) {
		return false
	}
	digest := sha256.Sum256([]byte(nonce))
	name := hex.EncodeToString(digest[:]) + ".nonce"
	path := filepath.Join(s.dir, name)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastCleanup.IsZero() || now.Sub(s.lastCleanup) >= authNonceCleanupInterval {
		if err := s.cleanup(now); err != nil {
			return false
		}
	}
	if s.count >= maxAuthNonceRecords {
		return false
	}

	create := func() (*os.File, error) {
		return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	}
	file, err := create()
	if errors.Is(err, os.ErrExist) {
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return false
		}
		oldExpiry, parseErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		if parseErr != nil || oldExpiry <= 0 {
			return false
		}
		if time.Unix(0, oldExpiry).After(now) {
			return false
		}
		if removeErr := os.Remove(path); removeErr != nil {
			return false
		}
		if s.count > 0 {
			s.count--
		}
		file, err = create()
	}
	if err != nil {
		return false
	}
	if _, err = io.WriteString(file, strconv.FormatInt(expiresAt.UnixNano(), 10)); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return false
	}
	if err = file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return false
	}
	if err = file.Close(); err != nil {
		_ = os.Remove(path)
		return false
	}
	directory, err := os.Open(s.dir)
	if err != nil {
		_ = os.Remove(path)
		return false
	}
	err = directory.Sync()
	closeErr := directory.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(path)
		return false
	}
	s.count++
	return true
}
