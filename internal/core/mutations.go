package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// MutationPlan contains only projected changes plus provider-owned transient
// state. Private is never serialized or persisted.
type MutationPlan struct {
	Resource              string
	Changes               []Change
	ConcurrencyProtection string
	Private               any
}

func (r *Runtime) operationBinding() string {
	// Permissions may be reduced on restart without losing visibility of previous
	// writes. Actual target, scope and template bindings must remain identical.
	c := r.Settings()
	c.StateDir = ""
	c.AccessLevel = ""
	c.Toolsets = nil
	c.TimeoutSeconds = 0
	for a, t := range c.Clusters {
		t.AccessLevel = ""
		c.Clusters[a] = t
	}
	for a, t := range c.Fleets {
		t.AccessLevel = ""
		c.Fleets[a] = t
	}
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// InitOperations fails closed if durable state is unavailable. It is called
// before serving write tools and lazily for readonly status queries.
func (r *Runtime) InitOperations() error {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	return r.initOperationsLocked()
}
func (r *Runtime) initOperationsLocked() error {
	if r.closed {
		return Error("operation_store_closed", "runtime is closed")
	}
	if r.store != nil {
		return nil
	}
	dir := r.settings.StateDir
	if dir == "" {
		var e error
		dir, e = r.defaultStateDirectory()
		if e != nil {
			return e
		}
	}
	store, e := NewOperationStore(dir)
	if e != nil {
		return e
	}
	if e = r.migrateOperationBindings(store); e != nil {
		_ = store.Close()
		return e
	}
	r.store = store
	return nil
}

func (r *Runtime) acquireOperations() (*OperationStore, func(), error) {
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	if e := r.initOperationsLocked(); e != nil {
		return nil, nil, e
	}
	r.activeOperations.Add(1)
	return r.store, r.activeOperations.Done, nil
}

// RunMutation persists intent before dispatch. Once a write might have reached
// the service, ambiguous failures are recorded as unknown and never retried.
func RunMutation(ctx context.Context, rt *Runtime, operation, target string, input MutationInput, parameters any, prepare func(context.Context) (MutationPlan, error), apply func(context.Context, MutationPlan) (MutationResult, string, error)) (Result[MutationResult], error) {
	if e := rt.Authorize(operation, target); e != nil {
		return Result[MutationResult]{}, e
	}
	spec, ok := Operations[operation]
	if !ok || spec.Access == "readonly" {
		return Result[MutationResult]{}, Error("internal_error", "invalid mutation operation")
	}
	if e := ValidateRequestID(input.RequestID); e != nil {
		return Result[MutationResult]{}, e
	}
	if input.DryRun {
		plan, e := prepareMutation(ctx, prepare)
		if e != nil {
			return Result[MutationResult]{}, e
		}
		preview := planResult(plan, "preview")
		if e = validateMutationFields(preview); e != nil {
			return Result[MutationResult]{}, e
		}
		return Success(preview), nil
	}
	store, release, e := rt.acquireOperations()
	if e != nil {
		return Result[MutationResult]{}, e
	}
	defer release()
	raw, e := json.Marshal(parameters)
	if e != nil {
		return Result[MutationResult]{}, Invalid("invalid operation parameters")
	}
	var canonical map[string]any
	if e = json.Unmarshal(raw, &canonical); e != nil || canonical == nil {
		return Result[MutationResult]{}, Invalid("mutation parameters must be an object")
	}
	delete(canonical, "request_id")
	raw, e = json.Marshal(canonical)
	if e != nil {
		return Result[MutationResult]{}, e
	}
	sum := sha256.Sum256(raw)
	inputHash := hex.EncodeToString(sum[:])
	prior, exists, e := store.findRequest(input.RequestID)
	if e != nil {
		return Result[MutationResult]{}, e
	}
	if exists {
		if prior.Operation != operation || prior.Target != target || prior.InputHash != inputHash || !rt.recordMatches(prior) {
			return Result[MutationResult]{}, Error("operation_conflict", "request_id is already bound to a different operation or configuration")
		}
		return Success(prior.Result), nil
	}
	scope, e := rt.mutationScope(operation, target, canonical)
	if e != nil {
		return Result[MutationResult]{}, e
	}
	binding, e := rt.scopedBinding(operation, target, scope)
	if e != nil {
		return Result[MutationResult]{}, e
	}
	record, owner, e := store.Reserve(operation, target, input.RequestID, inputHash, binding, scope)
	if e != nil {
		return Result[MutationResult]{}, e
	}
	if !owner {
		return Success(record.Result), nil
	}
	plan, e := prepareMutation(ctx, prepare)
	if e == nil {
		e = validateMutationFields(planResult(plan, "preview"))
	}
	if e != nil {
		record.Result.Status = "failed"
		record.Result.ErrorCode = mutationErrorCode(e)
		record.Result.ErrorDetails = ErrorDetails(e)
		if save := store.Update(record); save != nil {
			return Result[MutationResult]{}, save
		}
		return Result[MutationResult]{}, SafeError(e)
	}
	record.Result = planResult(plan, "dispatched")
	record.Result.OperationID = record.ID
	if e = ctx.Err(); e != nil {
		record.Result.Status = "failed"
		record.Result.ErrorCode = mutationErrorCode(e)
		if save := store.Update(record); save != nil {
			return Result[MutationResult]{}, save
		}
		return Result[MutationResult]{}, SafeError(e)
	}
	if e = store.Update(record); e != nil {
		return Result[MutationResult]{}, e
	}
	// Every failure after this point is potentially a completed write. No retry
	// loop exists in this orchestrator or in the provider mutation transports.
	dispatchContext := allowMutationDispatch(ctx)
	result, poll, applyErr := applyMutation(dispatchContext, plan, apply)
	result.OperationID = record.ID
	if result.Resource == "" {
		result.Resource = plan.Resource
	}
	if result.Changes == nil {
		result.Changes = plan.Changes
	}
	if result.Changes == nil {
		result.Changes = []Change{}
	}
	if result.ConcurrencyProtection == "" {
		result.ConcurrencyProtection = plan.ConcurrencyProtection
	}
	if applyErr != nil {
		result.Status = "unknown"
		var rejected *rejectedMutation
		if !mutationDispatched(dispatchContext) || errors.As(applyErr, &rejected) {
			result.Status = "failed"
		}
		result.ErrorCode = mutationErrorCode(applyErr)
		result.ErrorDetails = ErrorDetails(applyErr)
	} else if result.Status == "" {
		result.Status = "succeeded"
	}
	if result.Status != "succeeded" && result.Status != "failed" && result.Status != "running" && result.Status != "unknown" {
		result.Status = "unknown"
		result.ErrorCode = "invalid_provider_status"
	}
	if result.Status == "running" && poll == "" {
		result.Status = "unknown"
		result.ErrorCode = "missing_poll_reference"
	}
	record.Result = result
	record.PollReference = poll
	if e = store.Update(record); e != nil {
		return Result[MutationResult]{}, e
	}
	return Success(result), nil
}

func planResult(p MutationPlan, status string) MutationResult {
	changes := p.Changes
	if changes == nil {
		changes = []Change{}
	}
	return MutationResult{Status: status, Resource: p.Resource, Changes: changes, ConcurrencyProtection: p.ConcurrencyProtection}
}
func mutationErrorCode(e error) string {
	var safe *ToolError
	if errors.As(SafeError(e), &safe) {
		return safe.Code
	}
	return "upstream_unavailable"
}

// OperationStatus accepts an opaque ID, never a polling URL. The callback sees
// only a server-owned reference after the target/domain/binding checks pass.
func (r *Runtime) OperationStatus(ctx context.Context, domain, target, operationID string, poll func(context.Context, OperationRecord) (MutationResult, error)) (Result[MutationResult], error) {
	statusOperation := ""
	switch domain {
	case "aks":
		statusOperation = "aks_operation_status"
	case "fleet":
		statusOperation = "aks_fleet_operation_status"
	case "gadget":
		statusOperation = "gadget_operation_status"
	case "kubernetes":
		statusOperation = "k8s_operation_status"
	default:
		return Result[MutationResult]{}, Invalid("invalid operation domain")
	}
	if e := r.Authorize(statusOperation, target); e != nil {
		return Result[MutationResult]{}, e
	}
	store, release, e := r.acquireOperations()
	if e != nil {
		return Result[MutationResult]{}, e
	}
	defer release()
	record, e := store.Get(operationID)
	if e != nil {
		return Result[MutationResult]{}, e
	}
	spec, ok := Operations[record.Operation]
	if !ok || spec.Toolset != domainToolset(domain) || record.Target != target || !r.recordMatches(record) {
		return Result[MutationResult]{}, Error("scope_denied", "operation is outside the configured target binding")
	}
	if record.Result.Status != "running" || record.PollReference == "" || poll == nil {
		return Success(record.Result), nil
	}
	next, e := poll(ctx, record)
	if e != nil {
		return Result[MutationResult]{}, SafeError(e)
	}
	if next.Status != "running" && next.Status != "succeeded" && next.Status != "failed" {
		return Result[MutationResult]{}, Error("upstream_unavailable", "invalid operation status response")
	}
	// A concurrent poll must never regress terminal state to running.
	r.storeMu.Lock()
	defer r.storeMu.Unlock()
	latest, e := store.Get(operationID)
	if e != nil {
		return Result[MutationResult]{}, e
	}
	if latest.Result.Status != "running" {
		return Success(latest.Result), nil
	}
	latest.Result.Status = next.Status
	latest.Result.ErrorCode = next.ErrorCode
	latest.Result.ErrorDetails = next.ErrorDetails
	if e = store.Update(latest); e != nil {
		return Result[MutationResult]{}, e
	}
	return Success(latest.Result), nil
}
func domainToolset(domain string) string {
	if strings.EqualFold(domain, "kubernetes") {
		return "kubernetes"
	}
	return domain
}

// RejectedMutation marks an authoritative service response that confirms a
// write was rejected. Transport failures must never use this marker.
type rejectedMutation struct{ error }

func (e *rejectedMutation) Unwrap() error { return e.error }
func RejectedMutation(err error) error    { return &rejectedMutation{err} }

func prepareMutation(ctx context.Context, prepare func(context.Context) (MutationPlan, error)) (plan MutationPlan, err error) {
	defer func() {
		if recover() != nil {
			plan = MutationPlan{}
			err = Error("internal_error", "mutation preparation failed")
		}
	}()
	return prepare(ctx)
}
func applyMutation(ctx context.Context, plan MutationPlan, apply func(context.Context, MutationPlan) (MutationResult, string, error)) (result MutationResult, poll string, err error) {
	defer func() {
		if recover() != nil {
			result = MutationResult{}
			poll = ""
			err = Error("internal_error", "mutation dispatch failed")
		}
	}()
	return apply(ctx, plan)
}
