package gadgetops

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type ExtensionAPI interface {
	Get(context.Context, core.ClusterTarget) (ExtensionStatus, error)
	Deploy(context.Context, core.ClusterTarget) (core.MutationResult, string, error)
	Delete(context.Context, core.ClusterTarget) (core.MutationResult, string, error)
	Poll(context.Context, core.ClusterTarget, string) (core.MutationResult, error)
}
type CaptureResult struct {
	Mutation core.MutationResult `json:"mutation"`
	Capture  *SessionSnapshot    `json:"capture,omitempty"`
}
type GadgetCatalogResult struct {
	Gadgets []GadgetDefinition `json:"gadgets"`
}
type GadgetListResult struct {
	Sessions []SessionSnapshot `json:"sessions"`
}

// Service owns captures for this process; remote instance IDs are never accepted.
type Service struct {
	rt         *core.Runtime
	collector  Collector
	extensions ExtensionAPI
	mu         sync.Mutex
	sessions   map[string]*session
	draining   map[string]string
	closed     bool
	wg         sync.WaitGroup
	closeOnce  sync.Once
	life       context.Context
	cancel     context.CancelFunc
}

func NewService(rt *core.Runtime, collector Collector, extensions ExtensionAPI) *Service {
	ctx, cancel := context.WithCancel(context.Background()) // #nosec G118 -- cancellation ownership transfers to Service; Close cancels it and joins every worker.
	return &Service{rt: rt, collector: collector, extensions: extensions, sessions: map[string]*session{}, draining: map[string]string{}, life: ctx, cancel: cancel}
}
func (s *Service) target(operation, cluster string) (core.ClusterTarget, error) {
	if err := s.rt.Authorize(operation, cluster); err != nil {
		return core.ClusterTarget{}, err
	}
	t, err := s.rt.Target(cluster)
	if err != nil {
		return t, err
	}
	if t.Gadget == nil {
		return t, core.Error("scope_denied", "Gadget is not enabled for this target")
	}
	switch operation {
	case "gadget_is_deployed", "gadget_deploy", "gadget_undeploy":
		if err := t.RequireAzureBinding(); err != nil {
			return t, err
		}
	}
	return t, nil
}

func Register(server *mcp.Server, s *Service) error {
	registrations := []func() error{
		func() error {
			return core.Register(server, s.rt, "gadget_catalog", "gadget", "", func(context.Context, struct{}) (core.Result[GadgetCatalogResult], error) {
				return core.Success(GadgetCatalogResult{Gadgets: gadgetCatalog()}), nil
			})
		},
		func() error {
			return core.Register(server, s.rt, "gadget_is_deployed", "gadget", "", func(ctx context.Context, in TargetInput) (core.Result[ExtensionStatus], error) {
				t, err := s.target("gadget_is_deployed", in.Cluster)
				if err != nil {
					return core.Result[ExtensionStatus]{}, err
				}
				if s.extensions == nil {
					return core.Result[ExtensionStatus]{}, core.Error("capability_unavailable", "extension provider unavailable")
				}
				status, err := s.extensions.Get(ctx, t)
				return core.Success(status), err
			})
		},
		func() error {
			return core.Register(server, s.rt, "gadget_get_results", "gadget", "", func(_ context.Context, in SessionInput) (core.Result[SessionSnapshot], error) {
				x, err := s.owned("gadget_get_results", in.Cluster, in.SessionID)
				if err != nil {
					return core.Result[SessionSnapshot]{}, err
				}
				return snapshotResult(x.view()), nil
			})
		},
		func() error { return core.Register(server, s.rt, "gadget_list_gadgets", "gadget", "", s.list) },
		func() error {
			return core.Register(server, s.rt, "gadget_run", "gadget", "", func(ctx context.Context, in CaptureInput) (core.Result[CaptureResult], error) {
				return s.captureMutation(ctx, "gadget_run", in)
			})
		},
		func() error {
			return core.Register(server, s.rt, "gadget_start", "gadget", "", func(ctx context.Context, in CaptureInput) (core.Result[CaptureResult], error) {
				return s.captureMutation(ctx, "gadget_start", in)
			})
		},
		func() error { return core.Register(server, s.rt, "gadget_stop", "gadget", "", s.stopMutation) },
		func() error {
			return core.Register(server, s.rt, "gadget_deploy", "gadget", "", func(ctx context.Context, in ExtensionInput) (core.Result[core.MutationResult], error) {
				return s.extensionMutation(ctx, "gadget_deploy", in)
			})
		},
		func() error {
			return core.Register(server, s.rt, "gadget_undeploy", "gadget", "", func(ctx context.Context, in ExtensionInput) (core.Result[core.MutationResult], error) {
				return s.extensionMutation(ctx, "gadget_undeploy", in)
			})
		},
		func() error {
			return core.Register(server, s.rt, "gadget_operation_status", "gadget", "", func(ctx context.Context, in OperationInput) (core.Result[core.MutationResult], error) {
				t, err := s.target("gadget_operation_status", in.Cluster)
				if err != nil {
					return core.Result[core.MutationResult]{}, err
				}
				return s.rt.OperationStatus(ctx, "gadget", in.Cluster, in.OperationID, func(ctx context.Context, r core.OperationRecord) (core.MutationResult, error) {
					if r.Operation != "gadget_deploy" && r.Operation != "gadget_undeploy" {
						return core.MutationResult{}, core.Error("scope_denied", "operation is not an extension mutation")
					}
					if err := t.RequireAzureBinding(); err != nil {
						return core.MutationResult{}, err
					}
					if s.extensions == nil {
						return core.MutationResult{}, core.Error("capability_unavailable", "extension provider unavailable")
					}
					result, err := s.extensions.Poll(ctx, t, r.PollReference)
					if err == nil && (result.Status == "succeeded" || result.Status == "failed") && r.Operation == "gadget_undeploy" {
						s.clearDraining(in.Cluster, r.RequestID)
					}
					return result, err
				})
			})
		},
	}
	for _, register := range registrations {
		if err := register(); err != nil {
			return err
		}
	}
	return nil
}

func snapshotResult(v SessionSnapshot) core.Result[SessionSnapshot] {
	out := core.Success(v)
	out.Partial = v.Partial || v.State == SessionFailed
	if v.Partial {
		out.Warnings = append(out.Warnings, core.Warning{Code: "capture_limited", Message: "Capture ended at its record or byte limit"})
	}
	if v.State == SessionFailed {
		out.Warnings = append(out.Warnings, core.Warning{Code: "capture_failed", Message: "Capture failed; records may be incomplete"})
	}
	return out
}

// begin coordinates in-flight preflight with Close. No new capture can start
// after Close begins, even if its provider preparation was already in progress.
func (s *Service) begin(ctx context.Context) (context.Context, func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, nil, core.Error("capability_unavailable", "Gadget service is closed")
	}
	s.wg.Add(1)
	call, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.life, cancel)
	return call, func() { stop(); cancel(); s.wg.Done() }, nil
}

func (s *Service) captureMutation(ctx context.Context, operation string, in CaptureInput) (core.Result[CaptureResult], error) {
	if _, err := s.target(operation, in.Cluster); err != nil {
		return core.Result[CaptureResult]{}, err
	}
	target, spec, limit, err := prepareSpec(s.rt, &in, operation == "gadget_start")
	if err != nil {
		return core.Result[CaptureResult]{}, err
	}
	if s.collector == nil {
		return core.Result[CaptureResult]{}, core.Error("capability_unavailable", "Gadget collector unavailable")
	}
	ctx, release, err := s.begin(ctx)
	if err != nil {
		return core.Result[CaptureResult]{}, err
	}
	defer release()
	var prepared PreparedCapture
	transferred := false
	defer func() {
		if prepared != nil && !transferred {
			_ = prepared.Close()
		}
	}()
	prepare := func(ctx context.Context) (core.MutationPlan, error) {
		var err error
		prepared, err = s.collector.Prepare(ctx, target, spec)
		if err != nil {
			return core.MutationPlan{}, err
		}
		resource := target.ResourceID
		if resource == "" {
			resource = "cluster/" + in.Cluster
		}
		changes := []core.Change{{Field: "gadget", After: in.GadgetName}, {Field: "namespace", After: spec.Namespace}}
		if spec.Node != "" && spec.Namespace == "" {
			changes = []core.Change{{Field: "gadget", After: in.GadgetName}, {Field: "node", After: spec.Node}}
		}
		return core.MutationPlan{Resource: resource, ConcurrencyProtection: "process-owned session", Changes: changes}, nil
	}
	apply := func(ctx context.Context, _ core.MutationPlan) (core.MutationResult, string, error) {
		x, err := s.startPrepared(ctx, in.Cluster, in.GadgetName, spec, limit, prepared)
		if err != nil {
			return core.MutationResult{}, "", err
		}
		transferred = true
		return core.MutationResult{Status: "succeeded", SessionID: x.id()}, "", nil
	}
	mutation, err := core.RunMutation(ctx, s.rt, operation, in.Cluster, in.MutationInput, in, prepare, apply)
	if err != nil {
		return core.Result[CaptureResult]{}, err
	}
	out := core.Success(CaptureResult{Mutation: mutation.Data})
	if mutation.Data.SessionID == "" {
		return out, nil
	}
	x, err := s.owned(operation, in.Cluster, mutation.Data.SessionID)
	if err != nil {
		out.Partial = true
		out.Warnings = append(out.Warnings, core.Warning{Code: "session_expired", Message: "Mutation is recorded, but this process no longer has the capture results; it was not restarted"})
		return out, nil
	}
	if operation == "gadget_run" {
		select {
		case <-x.done:
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				x.expire()
			} else {
				x.stop()
			}
			<-x.done
		}
	}
	view := x.view()
	out.Data.Capture = &view
	projected := snapshotResult(view)
	out.Partial = projected.Partial
	out.Warnings = projected.Warnings
	return out, nil
}

func (s *Service) startPrepared(ctx context.Context, cluster, gadget string, spec CaptureSpec, limit int, prepared PreparedCapture) (*session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, core.Error("capability_unavailable", "Gadget service is closed")
	}
	s.pruneLocked()
	if s.draining[cluster] != "" {
		return nil, core.Error("conflict", "Gadget extension removal is in progress")
	}
	active := 0
	var oldestID string
	var oldestTime time.Time
	for id, x := range s.sessions {
		select {
		case <-x.done:
			ended := x.view().FinishedAt
			if ended != nil && (oldestID == "" || ended.Before(oldestTime)) {
				oldestID = id
				oldestTime = *ended
			}
		default:
			active++
		}
	}
	if active >= maxSessions {
		return nil, core.Error("budget_exceeded", "too many active Gadget sessions")
	}
	if len(s.sessions) >= 64 && oldestID != "" {
		delete(s.sessions, oldestID)
	}
	if err := core.DispatchGadget(ctx); err != nil {
		return nil, err
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), spec.Duration+captureSetupGrace+captureDrainGrace)
	x := &session{snapshot: SessionSnapshot{SessionID: uuid.NewString(), Cluster: cluster, Namespace: spec.Namespace, GadgetName: gadget, State: SessionRunning, Records: []map[string]any{}, StartedAt: time.Now().UTC()}, cancel: cancel, prepared: prepared, maxRecords: limit, done: make(chan struct{})}
	s.sessions[x.snapshot.SessionID] = x
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(x.done)
		defer cancel()
		defer x.closeCapture()
		// A malformed remote datasource must fail one capture, not crash the server.
		defer func() {
			if recover() != nil {
				x.finish(SessionFailed, "invalid_capture_data")
			}
		}()
		if work.Err() != nil {
			x.finishRun(work.Err(), nil)
			return
		}
		err := prepared.Run(work, func(raw []byte) {
			if event, ok := projectEvent(raw, spec); ok {
				x.add(event)
			}
		})
		x.finishRun(work.Err(), err)
	}()
	return x, nil
}
func (s *Service) owned(operation, cluster, id string) (*session, error) {
	t, err := s.target(operation, cluster)
	if err != nil {
		return nil, err
	}
	if err = core.ValidateRequestID(id); err != nil {
		return nil, core.Invalid("session_id must be a UUID")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	x, ok := s.sessions[id]
	if !ok {
		return nil, core.Error("session_expired", "capture session is unavailable in this process")
	}
	v := x.view()
	if v.Cluster != cluster {
		return nil, core.Error("scope_denied", "session belongs to another target")
	}
	if v.Namespace != "" {
		if _, err = core.Namespace(t, v.Namespace); err != nil {
			return nil, err
		}
	} else {
		if !t.AllowClusterScoped || !t.Gadget.AllowNodeObservation {
			return nil, core.Error("scope_denied", "node observation is disabled")
		}
		if err = s.rt.RequireTargetAccess(cluster, "admin"); err != nil {
			return nil, err
		}
	}
	return x, nil
}
func (s *Service) list(_ context.Context, in TargetInput) (core.Result[GadgetListResult], error) {
	if _, err := s.target("gadget_list_gadgets", in.Cluster); err != nil {
		return core.Result[GadgetListResult]{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked()
	out := GadgetListResult{Sessions: []SessionSnapshot{}}
	for _, x := range s.sessions {
		v := x.view()
		if v.Cluster == in.Cluster {
			// List metadata only; results have a separate bounded retrieval action.
			v.Records = []map[string]any{}
			out.Sessions = append(out.Sessions, v)
		}
	}
	slices.SortFunc(out.Sessions, func(a, b SessionSnapshot) int { return strings.Compare(a.SessionID, b.SessionID) })
	return core.Success(out), nil
}
func (s *Service) stopMutation(ctx context.Context, in StopInput) (core.Result[CaptureResult], error) {
	if _, err := s.target("gadget_stop", in.Cluster); err != nil {
		return core.Result[CaptureResult]{}, err
	}
	var owned *session
	prepare := func(context.Context) (core.MutationPlan, error) {
		var err error
		owned, err = s.owned("gadget_stop", in.Cluster, in.SessionID)
		if err != nil {
			return core.MutationPlan{}, err
		}
		changes := []core.Change{}
		if owned.view().State == SessionRunning {
			changes = append(changes, core.Change{Field: "session", Before: in.SessionID, After: "stopped"})
		}
		return core.MutationPlan{Resource: in.Cluster, Changes: changes}, nil
	}
	apply := func(ctx context.Context, _ core.MutationPlan) (core.MutationResult, string, error) {
		if owned.view().State != SessionRunning {
			return core.MutationResult{Status: "succeeded", SessionID: in.SessionID, Changes: []core.Change{}}, "", nil
		}
		if err := core.DispatchGadget(ctx); err != nil {
			return core.MutationResult{}, "", err
		}
		owned.stop()
		select {
		case <-owned.done:
		case <-ctx.Done():
			return core.MutationResult{SessionID: in.SessionID}, "", ctx.Err()
		}
		changes := []core.Change{}
		if owned.view().State == SessionStopped {
			changes = append(changes, core.Change{Field: "session", Before: in.SessionID, After: "stopped"})
		}
		return core.MutationResult{Status: "succeeded", SessionID: in.SessionID, Changes: changes}, "", nil
	}
	result, err := core.RunMutation(ctx, s.rt, "gadget_stop", in.Cluster, in.MutationInput, in, prepare, apply)
	if err != nil {
		return core.Result[CaptureResult]{}, err
	}
	out := core.Success(CaptureResult{Mutation: result.Data})
	if x, err := s.owned("gadget_stop", in.Cluster, in.SessionID); err == nil {
		v := x.view()
		out.Data.Capture = &v
	}
	return out, nil
}
func (s *Service) extensionMutation(ctx context.Context, operation string, in ExtensionInput) (core.Result[core.MutationResult], error) {
	t, err := s.target(operation, in.Cluster)
	if err != nil {
		return core.Result[core.MutationResult]{}, err
	}
	if s.extensions == nil {
		return core.Result[core.MutationResult]{}, core.Error("capability_unavailable", "extension provider unavailable")
	}
	prepare := func(ctx context.Context) (core.MutationPlan, error) {
		status, err := s.extensions.Get(ctx, t)
		if err != nil {
			return core.MutationPlan{}, err
		}
		if operation == "gadget_deploy" && status.Installed {
			return core.MutationPlan{}, core.Error("conflict", "Gadget extension already exists; inspect its state before changing it")
		}
		if operation == "gadget_undeploy" {
			s.mu.Lock()
			defer s.mu.Unlock()
			for _, x := range s.sessions {
				v := x.view()
				if v.Cluster == in.Cluster && v.State == SessionRunning {
					return core.MutationPlan{}, core.Error("conflict", "stop active Gadget sessions before removing the extension")
				}
			}
		}
		return core.MutationPlan{Resource: t.ResourceID, ConcurrencyProtection: "provider-managed; no conditional write", Changes: []core.Change{{Field: "extension", After: strings.TrimPrefix(operation, "gadget_")}}}, nil
	}
	result, err := core.RunMutation(ctx, s.rt, operation, in.Cluster, in.MutationInput, in, prepare, func(ctx context.Context, _ core.MutationPlan) (core.MutationResult, string, error) {
		if operation == "gadget_deploy" {
			return s.extensions.Deploy(ctx, t)
		}
		if err := s.beginRemoval(in.Cluster, in.RequestID); err != nil {
			return core.MutationResult{}, "", err
		}
		return s.extensions.Delete(ctx, t)
	})
	if operation == "gadget_undeploy" && err == nil && (result.Data.Status == "succeeded" || result.Data.Status == "failed") {
		s.clearDraining(in.Cluster, in.RequestID)
	}
	return result, err
}
func (s *Service) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		s.cancel()
		xs := make([]*session, 0, len(s.sessions))
		for _, x := range s.sessions {
			xs = append(xs, x)
		}
		s.mu.Unlock()
		for _, x := range xs {
			x.stop()
		}
		s.wg.Wait()
	})
	return nil
}
func (s *Service) pruneLocked() {
	now := time.Now()
	for id, x := range s.sessions {
		x.mu.Lock()
		expired := !x.retireAt.IsZero() && now.After(x.retireAt)
		x.mu.Unlock()
		if expired {
			delete(s.sessions, id)
		}
	}
}

// Serialize local capture admission against extension removal. Keep the gate
// through asynchronous deletion for this process. Restart drops local sessions
// and admission gates; it never replays the recorded remote deletion.
func (s *Service) beginRemoval(cluster, requestID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining[cluster] != "" {
		return core.Error("conflict", "Gadget extension removal is in progress")
	}
	for _, x := range s.sessions {
		if x.snapshot.Cluster == cluster {
			select {
			case <-x.done:
			default:
				return core.Error("conflict", "stop active Gadget sessions before removing the extension")
			}
		}
	}
	s.draining[cluster] = strings.ToLower(requestID)
	return nil
}
func (s *Service) clearDraining(cluster, requestID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.draining[cluster] == strings.ToLower(requestID) {
		delete(s.draining, cluster)
	}
}
