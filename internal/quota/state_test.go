package quota

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQuotaStateStoreRoundTripAndPrivatePermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "quota.json")
	store := &QuotaStateStore{Path:path}
	doc, err := store.Load()
	if err != nil { t.Fatal(err) }
	if doc.Version != quotaStateVersion || doc.Evidence == nil || doc.Assessments == nil || doc.Transitions == nil { t.Fatalf("invalid initial state: %#v",doc) }
	now := time.Now().UTC()
	doc.Evidence["workers.requests/daily"] = QuotaEvidence{Resource:"workers.requests",Window:QuotaWindowDaily,Used:10,Limit:100,ObservedAt:now,WindowStart:now.Add(-time.Hour),ResetAt:now.Add(23*time.Hour),Source:"test",Exact:true}
	doc.Assessments["workers.requests/daily"] = QuotaAssessment{State:QuotaPrimary,Resource:"workers.requests",Window:QuotaWindowDaily,ObservedAt:now,Reason:"test"}
	doc.Transitions = append(doc.Transitions,QuotaTransition{ID:"transition-1",Resource:"workers.requests",Window:QuotaWindowDaily,From:QuotaUnknown,To:QuotaPrimary,Reason:"first observation",OccurredAt:now})
	if err := store.Save(doc); err != nil { t.Fatal(err) }
	loaded, err := store.Load()
	if err != nil { t.Fatal(err) }
	if loaded.Evidence["workers.requests/daily"].Used != 10 || len(loaded.Transitions) != 1 { t.Fatalf("state did not survive reload: %#v",loaded) }
	info, err := os.Stat(path)
	if err != nil { t.Fatal(err) }
	if info.Mode().Perm() != 0600 { t.Fatalf("state file permissions=%o, want 0600",info.Mode().Perm()) }
}

func TestQuotaStateStoreFailsClosedOnCorruptOrUnknownVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(),"quota.json")
	if err := os.WriteFile(path,[]byte("{broken"),0600); err != nil { t.Fatal(err) }
	store := &QuotaStateStore{Path:path}
	if _, err := store.Load(); err == nil { t.Fatal("corrupt state must not be silently reset") }
	if err := os.WriteFile(path,[]byte(`{"version":99,"evidence":{},"assessments":{},"transitions":[]}`),0600); err != nil { t.Fatal(err) }
	if _, err := store.Load(); err == nil { t.Fatal("unknown state version must fail closed") }
}

func TestQuotaStateStoreEnforcesPathAndSizeBounds(t *testing.T) {
	if _, err := (&QuotaStateStore{}).Load(); err == nil { t.Fatal("missing state path accepted") }
	path := filepath.Join(t.TempDir(),"large.json")
	if err := os.WriteFile(path,make([]byte,quotaStateMaxBytes+1),0600); err != nil { t.Fatal(err) }
	if _, err := (&QuotaStateStore{Path:path}).Load(); err == nil { t.Fatal("oversized state file accepted") }
}

func TestQuotaStateStoreBoundsTransitionHistory(t *testing.T) {
	doc := emptyQuotaState()
	doc.Transitions = make([]QuotaTransition, quotaStateMaxTransitions+1)
	store := &QuotaStateStore{Path:filepath.Join(t.TempDir(),"quota.json")}
	if err := store.Save(doc); err == nil { t.Fatal("oversized transition history accepted") }
}

func TestQuotaStateStoreRejectsSymlinksAndBroadPermissions(t *testing.T) {
	dir:=t.TempDir()
	target:=filepath.Join(dir,"target.json")
	if err:=os.WriteFile(target,[]byte(`{"version":1,"evidence":{},"assessments":{},"transitions":[]}`),0600);err!=nil{t.Fatal(err)}
	link:=filepath.Join(dir,"link.json")
	if err:=os.Symlink(target,link);err!=nil{t.Fatal(err)}
	if _,err:=(&QuotaStateStore{Path:link}).Load();err==nil{t.Fatal("symlinked quota state must be rejected")}
	if err:=os.Chmod(target,0644);err!=nil{t.Fatal(err)}
	if _,err:=(&QuotaStateStore{Path:target}).Load();err==nil{t.Fatal("world/group-readable quota state must be rejected")}
}
