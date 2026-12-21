package core

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestOperationStoreReserveReplayAndConflict(t *testing.T) {
	s := newTestStore(t)
	rid := uuid.NewString()
	a, owned, err := s.Reserve("scale", "cluster-a", rid, "hash", "scope")
	if err != nil || !owned || a.Result.Status != "preparing" {
		t.Fatalf("reserve = %#v, %v, %v", a, owned, err)
	}
	b, owned, err := s.Reserve("scale", "cluster-a", rid, "hash", "scope")
	if err != nil || owned || b.ID != a.ID {
		t.Fatalf("replay = %#v, %v, %v", b, owned, err)
	}
	if _, _, err = s.Reserve("delete", "cluster-a", rid, "hash", "scope"); err == nil {
		t.Fatal("expected request binding conflict")
	}
}

func TestOperationStoreConcurrentReserveHasOneOwner(t *testing.T) {
	s := newTestStore(t)
	rid := uuid.NewString()
	var wg sync.WaitGroup
	var mu sync.Mutex
	owners := 0
	ids := map[string]bool{}
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, own, err := s.Reserve("scale", "cluster", rid, "hash", "scope")
			if err != nil {
				t.Errorf("reserve: %v", err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if own {
				owners++
			}
			ids[r.ID] = true
		}()
	}
	wg.Wait()
	if owners != 1 || len(ids) != 1 {
		t.Fatalf("owners=%d ids=%v", owners, ids)
	}
}

func TestOperationStoreRestartRecovery(t *testing.T) {
	d := t.TempDir()
	s := newTestStoreAt(t, d)
	a, _, err := s.Reserve("scale", "cluster", uuid.NewString(), "h1", "scope")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := s.Reserve("scale", "cluster", uuid.NewString(), "h2", "scope")
	if err != nil {
		t.Fatal(err)
	}
	b.Result.Status = "running"
	if err := s.Update(b); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := NewOperationStore(d)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	ra, err := s2.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ra.Result.Status != "unknown" {
		t.Fatalf("preparing status = %q", ra.Result.Status)
	}
	rb, err := s2.Get(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rb.Result.Status != "running" {
		t.Fatalf("running status = %q", rb.Result.Status)
	}
}

func TestOperationStoreMalformedAndPermissions(t *testing.T) {
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, operationLedgerFile), []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewOperationStore(d); err == nil {
		t.Fatal("expected malformed ledger failure")
	}
	d2 := t.TempDir()
	s := newTestStoreAt(t, d2)
	_, _, err := s.Reserve("scale", "cluster", uuid.NewString(), "hash", "scope")
	if err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(d2, operationLedgerFile))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0600 {
		t.Fatalf("ledger mode %o", st.Mode().Perm())
	}
	b, err := os.ReadFile(filepath.Join(d2, operationLedgerFile))
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, secret := range []string{"password", "raw-request-body", "token-value"} {
		if strings.Contains(text, secret) {
			t.Fatalf("persisted secret %q", secret)
		}
	}
}

func TestValidateRequestID(t *testing.T) {
	if ValidateRequestID("not-a-uuid") == nil {
		t.Fatal("expected UUID validation error")
	}
	if ValidateRequestID(uuid.NewString()) != nil {
		t.Fatal("valid UUID rejected")
	}
}

func TestOperationStoreLiveSecondOwnerFails(t *testing.T) {
	d := t.TempDir()
	s := newTestStoreAt(t, d)
	defer func() { _ = s.Close() }()
	if _, err := NewOperationStore(d); err == nil {
		t.Fatal("expected second live owner to fail")
	}
}

func TestOperationStorePollingReferenceSurvivesRestart(t *testing.T) {
	d := t.TempDir()
	s := newTestStoreAt(t, d)
	r, _, err := s.Reserve("scale", "cluster", uuid.NewString(), "hash", "scope")
	if err != nil {
		t.Fatal(err)
	}
	r.PollReference = "provider-operation/123?api-version=2024-01-01"
	r.Result.Status = "running"
	if err := s.Update(r); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := NewOperationStore(d)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	got, err := s2.Get(r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PollReference != r.PollReference {
		t.Fatalf("poll reference changed: %q", got.PollReference)
	}
}

func TestOperationStoreTerminalStateCannotRegress(t *testing.T) {
	s := newTestStore(t)
	r, _, err := s.Reserve("scale", "cluster", uuid.NewString(), "hash", "scope")
	if err != nil {
		t.Fatal(err)
	}
	r.Result.Status = "succeeded"
	if err := s.Update(r); err != nil {
		t.Fatal(err)
	}
	r.Result.Status = "running"
	if err := s.Update(r); err == nil {
		t.Fatal("expected terminal regression rejection")
	}
}

func newTestStore(t *testing.T) *OperationStore { return newTestStoreAt(t, t.TempDir()) }
func newTestStoreAt(t *testing.T, d string) *OperationStore {
	t.Helper()
	s, err := NewOperationStore(d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestOperationStoreTerminalRetention(t *testing.T) {
	s := newTestStore(t)
	active, _, e := s.Reserve("scale", "cluster", uuid.NewString(), "h1", "scope")
	if e != nil {
		t.Fatal(e)
	}
	expired, _, e := s.Reserve("scale", "cluster", uuid.NewString(), "h2", "scope")
	if e != nil {
		t.Fatal(e)
	}
	if e = s.transaction(func(records map[string]OperationRecord) error {
		a := records[active.ID]
		a.Result.Status = "unknown"
		a.UpdatedAt = time.Now().Add(-48 * time.Hour)
		records[a.ID] = a
		b := records[expired.ID]
		b.Result.Status = "succeeded"
		b.UpdatedAt = time.Now().Add(-25 * time.Hour)
		records[b.ID] = b
		return s.writeRecords(records)
	}); e != nil {
		t.Fatal(e)
	}
	replay, owner, e := s.Reserve("scale", "cluster", active.RequestID, "h1", "scope")
	if e != nil || owner || replay.ID != active.ID {
		t.Fatal("active record was evicted", e)
	}
	replacement, owner, e := s.Reserve("scale", "cluster", expired.RequestID, "h2", "scope")
	if e != nil || !owner || replacement.ID == expired.ID {
		t.Fatal("expired terminal was retained", e)
	}
}

func TestOperationStoreCapacityDoesNotEvictActive(t *testing.T) {
	s := newTestStore(t)
	if e := s.transaction(func(records map[string]OperationRecord) error {
		for i := 0; i < operationMaxRecords; i++ {
			id := uuid.NewString()
			records[id] = OperationRecord{ID: id, Operation: "scale", Target: "cluster", RequestID: uuid.NewString(), InputHash: "hash", Binding: "scope", UpdatedAt: time.Now().UTC(), Result: MutationResult{OperationID: id, Status: "unknown"}}
		}
		return s.writeRecords(records)
	}); e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.Reserve("scale", "cluster", uuid.NewString(), "hash", "scope"); e == nil {
		t.Fatal("capacity not enforced")
	}
}

func TestOperationStoreRejectsDuplicateRequestID(t *testing.T) {
	s := newTestStore(t)
	a, _, e := s.Reserve("scale", "cluster", uuid.NewString(), "hash", "scope")
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(s.dir, operationLedgerFile)
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	var file operationFile
	if e = json.Unmarshal(data, &file); e != nil {
		t.Fatal(e)
	}
	clone := file.Records[0]
	clone.ID = uuid.NewString()
	clone.Result.OperationID = clone.ID
	file.Records = append(file.Records, clone)
	data, e = json.Marshal(file)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(path, data, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Get(a.ID); e == nil {
		t.Fatal("duplicate request id accepted")
	}
}

func TestOperationStoreProcessExitRecovery(t *testing.T) {
	const helper = "AKS_MCP_TEST_LEDGER_PROCESS"
	if dir := os.Getenv(helper); dir != "" {
		s, e := NewOperationStore(dir)
		if e != nil {
			os.Exit(2)
		}
		_, _, e = s.Reserve("scale", "cluster", "12345678-1234-1234-1234-123456789abc", "hash", "scope")
		if e != nil {
			os.Exit(3)
		}
		os.Exit(0) // Simulate process loss without Close; the OS must release the lock.
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestOperationStoreProcessExitRecovery$")
	command.Env = append(os.Environ(), helper+"="+dir)
	if output, e := command.CombinedOutput(); e != nil {
		t.Fatalf("helper failed: %v %s", e, output)
	}
	s, e := NewOperationStore(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = s.Close() }()
	r, owner, e := s.Reserve("scale", "cluster", "12345678-1234-1234-1234-123456789abc", "hash", "scope")
	if e != nil || owner || r.Result.Status != "unknown" {
		t.Fatal(r, owner, e)
	}
}
