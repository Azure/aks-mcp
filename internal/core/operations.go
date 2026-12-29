package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	operationLedgerFile = "operations.json"
	operationOwnerFile  = ".operations.owner"
	operationMaxRecords = 1024
	terminalRetention   = 24 * time.Hour
)

var operationProcessLock sync.Mutex
var operationStatus = map[string]bool{
	"preparing": true, "dispatched": true, "unknown": true,
	"running": true, "succeeded": true, "failed": true,
}
var safeCode = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)

// MutationInput is the common idempotency envelope for mutating tools.
type MutationInput struct {
	RequestID string `json:"request_id"`
	DryRun    bool   `json:"dry_run,omitempty"`
}

type Change struct {
	Field  string `json:"field"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
}

type MutationResult struct {
	ErrorDetails          *ProviderErrorDetails `json:"error_details,omitempty"`
	SessionID             string                `json:"session_id,omitempty"`
	OperationID           string                `json:"operation_id"`
	Status                string                `json:"status"`
	Resource              string                `json:"resource,omitempty"`
	Changes               []Change              `json:"changes,omitempty"`
	ConcurrencyProtection string                `json:"concurrency_protection,omitempty"`
	ErrorCode             string                `json:"error_code,omitempty"`
}

// OperationRecord is the safe, provider-independent state of one mutation.
// PollReference is deliberately not part of MutationResult and is only for
// internal polling implementations.
type OperationRecord struct {
	Scope         *OperationScope `json:"scope,omitempty"`
	ID            string          `json:"operation_id"`
	Operation     string          `json:"operation"`
	Target        string          `json:"target"`
	Domain        string          `json:"domain,omitempty"`
	RequestID     string          `json:"request_id"`
	InputHash     string          `json:"input_hash"`
	Binding       string          `json:"binding"`
	PollReference string          `json:"-"`
	Result        MutationResult  `json:"result"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

type operationFile struct {
	Records []diskOperation `json:"records"`
}
type diskOperation struct {
	Scope         *OperationScope `json:"scope,omitempty"`
	ID            string          `json:"operation_id"`
	Operation     string          `json:"operation"`
	Target        string          `json:"target"`
	Domain        string          `json:"domain,omitempty"`
	RequestID     string          `json:"request_id"`
	InputHash     string          `json:"input_hash"`
	Binding       string          `json:"binding"`
	PollReference string          `json:"poll_reference,omitempty"`
	Result        MutationResult  `json:"result"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// OperationStore is a small durable ledger. It contains no provider client
// and never dispatches an operation itself.
type OperationStore struct {
	dir   string
	owner *os.File
}

func NewOperationStore(dir string) (*OperationStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, Invalid("operation store directory is required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create operation store: %w", err)
	}
	if err := os.Chmod(dir, 0700); err != nil { // #nosec G302 -- this is a directory: owner execute is required, and 0700 excludes other users.
		return nil, fmt.Errorf("secure operation store: %w", err)
	}
	s := &OperationStore{dir: dir}
	owner, err := acquireOperationOwner(filepath.Join(dir, operationOwnerFile))
	if err != nil {
		if errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrProcessDone) {
			return nil, Error("operation_store_busy", "another MCP process owns this operation ledger; close the other management client and retry; keep the existing state_dir for replay protection")
		}
		return nil, err
	}
	if _, err = owner.WriteString("operation store owner\n"); err == nil {
		err = owner.Sync()
	}
	if err != nil {
		_ = releaseOperationOwner(owner, filepath.Join(dir, operationOwnerFile))
		return nil, err
	}
	s.owner = owner
	var recovered bool
	err = s.transaction(func(records map[string]OperationRecord) error {
		before := len(records)
		s.prune(records)
		if len(records) != before {
			recovered = true
		}
		for id, r := range records {
			if r.Result.Status == "preparing" || r.Result.Status == "dispatched" {
				r.Result.Status = "unknown"
				r.UpdatedAt = time.Now().UTC()
				records[id] = r
				recovered = true
			}
		}
		if recovered {
			return s.writeRecords(records)
		}
		return nil
	})
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// ValidateRequestID rejects non-UUID request identifiers before they enter the ledger.
func ValidateRequestID(id string) error {
	u, err := uuid.Parse(id)
	if err != nil || len(id) != 36 || u.String() != strings.ToLower(id) {
		return Invalid("request_id must be a UUID")
	}
	return nil
}

// Close releases the directory ownership lock. A store must be closed before
// another process or runtime can open the same ledger.
func (s *OperationStore) Close() error {
	operationProcessLock.Lock()
	defer operationProcessLock.Unlock()
	if s == nil || s.owner == nil {
		return nil
	}
	err := releaseOperationOwner(s.owner, filepath.Join(s.dir, operationOwnerFile))
	s.owner = nil
	return err
}

// Reserve claims a mutation or replays an equivalent prior claim. owned is
// true only for the caller that created the operation.
func (s *OperationStore) Reserve(operation, target, requestID, inputHash, binding string, scopes ...*OperationScope) (OperationRecord, bool, error) {
	if s == nil {
		return OperationRecord{}, false, Invalid("operation store is nil")
	}
	if err := ValidateRequestID(requestID); err != nil {
		return OperationRecord{}, false, err
	}
	requestID = strings.ToLower(strings.TrimSpace(requestID))
	operation, target, inputHash, binding = normalize(operation), normalize(target), normalize(inputHash), normalize(binding)
	if operation == "" || target == "" || inputHash == "" || binding == "" {
		return OperationRecord{}, false, Invalid("operation, target, input_hash, and binding are required")
	}
	var out OperationRecord
	var scope *OperationScope
	if len(scopes) > 0 {
		scope = scopes[0]
	}
	if !validOperationScope(scope) {
		return out, false, Invalid("invalid operation configuration scope")
	}
	owned := false
	err := s.transaction(func(records map[string]OperationRecord) error {
		s.prune(records)
		for _, r := range records {
			if r.RequestID != requestID {
				continue
			}
			if r.Operation != operation || r.Target != target || r.InputHash != inputHash || r.Binding != binding {
				return Error("operation_conflict", "request_id is already bound to a different operation")
			}
			out = r
			return nil
		}
		if len(records) >= operationMaxRecords {
			return Error("operation_limit", "operation ledger is full")
		}
		id := uuid.NewString()
		out = OperationRecord{Scope: scope, ID: id, Operation: operation, Target: target, RequestID: requestID, InputHash: inputHash, Binding: binding, Result: MutationResult{OperationID: id, Status: "preparing", Changes: []Change{}}, UpdatedAt: time.Now().UTC()}
		records[id] = out
		owned = true
		return s.writeRecords(records)
	})
	return out, owned, err
}

func (s *OperationStore) Get(id string) (OperationRecord, error) {
	if id == "" {
		return OperationRecord{}, Invalid("operation_id is required")
	}
	var out OperationRecord
	err := s.transaction(func(records map[string]OperationRecord) error {
		var ok bool
		out, ok = records[id]
		if !ok {
			return Error("not_found", "operation not found")
		}
		return nil
	})
	return out, err
}

func (s *OperationStore) Update(record OperationRecord) error {
	if s == nil {
		return Invalid("operation store is nil")
	}
	if record.ID == "" || !operationStatus[record.Result.Status] {
		return Invalid("invalid operation record")
	}
	if err := ValidateRequestID(record.RequestID); err != nil {
		return err
	}
	return s.transaction(func(records map[string]OperationRecord) error {
		old, ok := records[record.ID]
		if !ok {
			return Error("not_found", "operation not found")
		}
		if old.RequestID != record.RequestID || old.Operation != record.Operation || old.Target != record.Target || old.InputHash != record.InputHash || old.Binding != record.Binding || !reflect.DeepEqual(old.Scope, record.Scope) {
			return Error("operation_conflict", "operation identity cannot change")
		}
		if record.Result.OperationID != "" && record.Result.OperationID != record.ID {
			return Error("operation_conflict", "operation id cannot change")
		}
		if terminalStatus(old.Result.Status) && old.Result.Status != record.Result.Status {
			return Error("operation_conflict", "terminal operation state cannot regress")
		}
		if err := validateResult(record.Result); err != nil {
			return err
		}
		if len(record.PollReference) > 8192 {
			return Invalid("poll reference is too long")
		}
		if record.Result.OperationID == "" {
			record.Result.OperationID = record.ID
		}
		record.UpdatedAt = time.Now().UTC()
		records[record.ID] = record
		return s.writeRecords(records)
	})
}

func (s *OperationStore) transaction(fn func(map[string]OperationRecord) error) error {
	operationProcessLock.Lock()
	defer operationProcessLock.Unlock()
	if s == nil || s.owner == nil {
		return Error("operation_store_closed", "operation store is closed")
	}
	records, err := s.readRecords()
	if err != nil {
		return err
	}
	return fn(records)
}

func (s *OperationStore) readRecords() (map[string]OperationRecord, error) {
	fhandle, err := os.Open(filepath.Join(s.dir, operationLedgerFile))
	if errors.Is(err, os.ErrNotExist) {
		return map[string]OperationRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = fhandle.Close() }()
	const maxLedgerBytes = 300 << 20
	info, err := fhandle.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > maxLedgerBytes {
		return nil, Error("operation_store_corrupt", "operation ledger exceeds byte limit")
	}
	b, err := io.ReadAll(io.LimitReader(fhandle, maxLedgerBytes+1))
	if len(b) > maxLedgerBytes {
		return nil, Error("operation_store_corrupt", "operation ledger exceeds byte limit")
	}
	if errors.Is(err, os.ErrNotExist) {
		return map[string]OperationRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	var f operationFile
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, Error("operation_store_corrupt", "operation ledger is malformed")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, Error("operation_store_corrupt", "operation ledger is malformed")
	}
	if f.Records == nil {
		return nil, Error("operation_store_corrupt", "operation ledger is malformed")
	}
	if len(f.Records) > operationMaxRecords {
		return nil, Error("operation_store_corrupt", "operation ledger exceeds record limit")
	}
	out := make(map[string]OperationRecord, len(f.Records))
	seenRequests := make(map[string]bool, len(f.Records))
	for _, d := range f.Records {
		if d.ID == "" || uuidCanonical(d.ID) == "" || d.Operation == "" || d.Target == "" || ValidateRequestID(d.RequestID) != nil || d.InputHash == "" || d.Binding == "" || !validOperationScope(d.Scope) || !operationStatus[d.Result.Status] || d.UpdatedAt.IsZero() || d.Result.OperationID != d.ID || !validateResultOK(d.Result) || len(d.PollReference) > 8192 {
			return nil, Error("operation_store_corrupt", "operation ledger contains an invalid record")
		}
		if _, ok := out[d.ID]; ok {
			return nil, Error("operation_store_corrupt", "operation ledger contains duplicate operation ids")
		}
		if seenRequests[d.RequestID] {
			return nil, Error("operation_store_corrupt", "operation ledger contains duplicate request ids")
		}
		seenRequests[d.RequestID] = true
		out[d.ID] = OperationRecord(d)
	}
	return out, nil
}

func (s *OperationStore) writeRecords(records map[string]OperationRecord) error {
	f := operationFile{Records: make([]diskOperation, 0, len(records))}
	for _, r := range records {
		if !validOperationScope(r.Scope) {
			return Invalid("invalid operation configuration scope")
		}
		if len(r.PollReference) > 8192 {
			return Invalid("poll reference is too long")
		}
		if err := validateResult(r.Result); err != nil {
			return err
		}
		f.Records = append(f.Records, diskOperation(r))
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".operations-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if err = tmp.Chmod(0600); err == nil {
		_, err = tmp.Write(b)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return replaceOperationFile(name, filepath.Join(s.dir, operationLedgerFile), s.dir)
}

func (s *OperationStore) prune(records map[string]OperationRecord) {
	cutoff := time.Now().UTC().Add(-terminalRetention)
	for id, r := range records {
		if (r.Result.Status == "succeeded" || r.Result.Status == "failed") && r.UpdatedAt.Before(cutoff) {
			delete(records, id)
		}
	}
}
func normalize(s string) string { return strings.TrimSpace(s) }
func uuidCanonical(s string) string {
	u, err := uuid.Parse(s)
	if err != nil || len(s) != 36 || u.String() != strings.ToLower(s) {
		return ""
	}
	return u.String()
}
func validateResult(r MutationResult) error {
	if !operationStatus[r.Status] || r.OperationID == "" {
		return Invalid("invalid operation result")
	}
	return validateMutationFields(r)
}

// validateMutationFields applies identical summary bounds to previews and records.
// Preview identity/status is deliberately excluded from the persisted contract.
func validateMutationFields(r MutationResult) error {
	if !ValidProviderErrorDetails(r.ErrorDetails) {
		return Invalid("invalid operation error details")
	}
	if (r.SessionID != "" && uuidCanonical(r.SessionID) == "") || len(r.Resource) > 4096 || len(r.ConcurrencyProtection) > 128 || len(r.Changes) > 32 || (r.ErrorCode != "" && !safeCode.MatchString(r.ErrorCode)) {
		return Invalid("invalid operation result")
	}
	for _, c := range r.Changes {
		if c.Field == "" || len(c.Field) > 128 || len(c.Before) > 4096 || len(c.After) > 4096 {
			return Invalid("invalid operation change summary")
		}
	}
	return nil
}
func validateResultOK(r MutationResult) bool { return validateResult(r) == nil }
func terminalStatus(status string) bool      { return status == "succeeded" || status == "failed" }
