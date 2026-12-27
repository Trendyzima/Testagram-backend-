package quota

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const quotaStateVersion = 1
const quotaStateMaxBytes = 1 << 20
const quotaStateMaxTransitions = 1000

type QuotaTransition struct {
	ID         string    `json:"id"`
	Resource   string    `json:"resource"`
	Window     QuotaWindow `json:"window"`
	From       QuotaState `json:"from"`
	To         QuotaState `json:"to"`
	Reason     string    `json:"reason"`
	OccurredAt time.Time `json:"occurredAt"`
}

type QuotaStateDocument struct {
	Version     int                         `json:"version"`
	UpdatedAt   time.Time                   `json:"updatedAt"`
	Evidence    map[string]QuotaEvidence    `json:"evidence"`
	Assessments map[string]QuotaAssessment  `json:"assessments"`
	Transitions []QuotaTransition           `json:"transitions"`
}

// QuotaStateStore persists only aggregate quota telemetry and controller
// transitions. It must never be used for API tokens, user data or D1 commands.
type QuotaStateStore struct {
	Path string
	mu   sync.Mutex
}

func emptyQuotaState() QuotaStateDocument {
	return QuotaStateDocument{
		Version: quotaStateVersion,
		Evidence: map[string]QuotaEvidence{},
		Assessments: map[string]QuotaAssessment{},
		Transitions: []QuotaTransition{},
	}
}

func (s *QuotaStateStore) Load() (QuotaStateDocument, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Path == "" { return QuotaStateDocument{}, errors.New("quota state path is required") }
	info, statErr := os.Lstat(s.Path)
	if errors.Is(statErr, os.ErrNotExist) { return emptyQuotaState(), nil }
	if statErr != nil { return QuotaStateDocument{}, statErr }
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > quotaStateMaxBytes || info.Mode().Perm()&0077 != 0 {
		return QuotaStateDocument{}, errors.New("quota state path must be a private regular file within the size bound")
	}
	f, err := os.Open(s.Path)
	if errors.Is(err, os.ErrNotExist) { return emptyQuotaState(), nil }
	if err != nil { return QuotaStateDocument{}, err }
	defer f.Close()
	openedInfo, err := f.Stat()
	if err != nil { return QuotaStateDocument{}, err }
	if !os.SameFile(info, openedInfo) || !openedInfo.Mode().IsRegular() || openedInfo.Size() > quotaStateMaxBytes || openedInfo.Mode().Perm()&0077 != 0 {
		return QuotaStateDocument{}, errors.New("quota state file changed during open or violates file bounds")
	}
	raw, err := io.ReadAll(io.LimitReader(f, quotaStateMaxBytes+1))
	if err != nil { return QuotaStateDocument{}, err }
	if len(raw) > quotaStateMaxBytes { return QuotaStateDocument{}, errors.New("quota state exceeds size bound") }
	var doc QuotaStateDocument
	if err := json.Unmarshal(raw, &doc); err != nil { return QuotaStateDocument{}, errors.New("quota state is corrupt") }
	if doc.Version != quotaStateVersion || doc.Evidence == nil || doc.Assessments == nil || doc.Transitions == nil || len(doc.Transitions) > quotaStateMaxTransitions {
		return QuotaStateDocument{}, errors.New("quota state version or required collections are invalid")
	}
	return doc, nil
}

func (s *QuotaStateStore) Save(doc QuotaStateDocument) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Path == "" { return errors.New("quota state path is required") }
	if doc.Version != quotaStateVersion || doc.Evidence == nil || doc.Assessments == nil || doc.Transitions == nil || len(doc.Transitions) > quotaStateMaxTransitions {
		return errors.New("quota state document is invalid or exceeds transition retention bound")
	}
	doc.UpdatedAt = time.Now().UTC()
	raw, err := json.Marshal(doc)
	if err != nil { return err }
	if len(raw) > quotaStateMaxBytes { return errors.New("quota state exceeds size bound") }
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0700); err != nil { return err }
	tmp, err := os.CreateTemp(dir, ".quota-state-*")
	if err != nil { return err }
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0600); err != nil { _ = tmp.Close(); return err }
	if _, err := tmp.Write(raw); err != nil { _ = tmp.Close(); return err }
	if err := tmp.Sync(); err != nil { _ = tmp.Close(); return err }
	if err := tmp.Close(); err != nil { return err }
	if err := os.Rename(tmpName, s.Path); err != nil { return err }
	d, err := os.Open(dir)
	if err != nil { return err }
	defer d.Close()
	return d.Sync()
}
