package gadgetops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/google/uuid"
)

type fakePrepared struct {
	closed atomic.Int32
	runs   atomic.Int32
	emit   []string
	early  bool
}

func (f *fakePrepared) Run(ctx context.Context, emit func([]byte)) error {
	f.runs.Add(1)
	for _, raw := range f.emit {
		emit([]byte(raw))
	}
	if f.early {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}
func (f *fakePrepared) Close() error { f.closed.Add(1); return nil }

type fakeCollector struct {
	mu       sync.Mutex
	prepared []*fakePrepared
	emit     []string
	early    bool
	before   func(context.Context)
}

func (f *fakeCollector) Prepare(ctx context.Context, _ core.ClusterTarget, _ CaptureSpec) (PreparedCapture, error) {
	if f.before != nil {
		f.before(ctx)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	p := &fakePrepared{emit: f.emit, early: f.early}
	f.prepared = append(f.prepared, p)
	return p, nil
}
func testRuntime(t *testing.T) *core.Runtime {
	t.Helper()
	rt, err := core.NewRuntime(core.Settings{AccessLevel: "admin", StateDir: t.TempDir(), Toolsets: []string{"gadget"}, Clusters: map[string]core.ClusterTarget{
		"dev":      {ResourceID: "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/dev", Gadget: &core.GadgetSettings{}},
		"other":    {ResourceID: "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/other", Gadget: &core.GadgetSettings{}},
		"disabled": {ResourceID: "/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/off"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}
func newCapture() CaptureInput {
	return CaptureInput{MutationInput: core.MutationInput{RequestID: uuid.NewString()}, Cluster: "dev", GadgetName: "observe_dns", DurationSeconds: 1}
}

func TestRunRequestDeadlineIsNotSuccessfulOrUserStopped(t *testing.T) {
	s := NewService(testRuntime(t), &fakeCollector{}, nil)
	defer func() { _ = s.Close() }()
	ctx, cancel := context.WithTimeout(mutationContext("gadget_run"), 50*time.Millisecond)
	defer cancel()
	result, err := s.captureMutation(ctx, "gadget_run", newCapture())
	if err != nil {
		t.Fatal(err)
	}
	v := result.Data.Capture
	if v == nil || v.State != SessionFailed || v.ErrorCode != "capture_timeout" || !result.Partial {
		t.Fatalf("request deadline misclassified: %+v", result)
	}
}
func mutationContext(op string) context.Context { return core.WithBudget(context.Background(), op) }
func TestCaptureDryRunAndReplay(t *testing.T) {
	rt := testRuntime(t)
	collector := &fakeCollector{}
	s := NewService(rt, collector, nil)
	defer func() { _ = s.Close() }()
	in := newCapture()
	in.DryRun = true
	preview, err := s.captureMutation(mutationContext("gadget_start"), "gadget_start", in)
	if err != nil || preview.Data.Mutation.Status != "preview" || len(collector.prepared) != 1 || collector.prepared[0].runs.Load() != 0 || collector.prepared[0].closed.Load() != 1 {
		t.Fatalf("dry run: %+v %v", preview, err)
	}
	in.DryRun = false
	first, err := s.captureMutation(mutationContext("gadget_start"), "gadget_start", in)
	if err != nil || first.Data.Mutation.SessionID == "" {
		t.Fatalf("start: %+v %v", first, err)
	}
	replay, err := s.captureMutation(mutationContext("gadget_start"), "gadget_start", in)
	if err != nil || replay.Data.Mutation.SessionID != first.Data.Mutation.SessionID || len(collector.prepared) != 2 {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	changed := in
	changed.DurationSeconds = 2
	if _, err = s.captureMutation(mutationContext("gadget_start"), "gadget_start", changed); err == nil {
		t.Fatal("conflicting replay accepted")
	}
	if _, err = s.owned("gadget_get_results", "other", first.Data.Mutation.SessionID); err == nil {
		t.Fatal("cross-target session accepted")
	}
	_ = s.Close()
	next := NewService(rt, collector, nil)
	defer func() { _ = next.Close() }()
	replay, err = next.captureMutation(mutationContext("gadget_start"), "gadget_start", in)
	if err != nil || !replay.Partial || replay.Data.Capture != nil || len(collector.prepared) != 2 {
		t.Fatalf("restart replay: %+v %v", replay, err)
	}
}
func TestCaptureProjectionLimitAndEarlyCompletion(t *testing.T) {
	rt := testRuntime(t)
	collector := &fakeCollector{emit: []string{`{"k8s":{"hostnetwork":false,"namespace":"secret"},"name":"hidden"}`, `{"k8s":{"hostnetwork":false,"namespace":"default"},"name":"example.com","args":"hidden"}`, `{"k8s":{"hostnetwork":false,"namespace":"default"},"name":"second"}`}, early: true}
	s := NewService(rt, collector, nil)
	defer func() { _ = s.Close() }()
	in := newCapture()
	in.MaxRecords = 1
	result, err := s.captureMutation(mutationContext("gadget_run"), "gadget_run", in)
	if err != nil {
		t.Fatal(err)
	}
	v := result.Data.Capture
	if v == nil || v.State != SessionCompleted || len(v.Records) != 1 || !result.Partial {
		t.Fatalf("result %+v", result)
	}
	event := v.Records[0]
	if event["name"] != "example.com" || event["args"] != nil {
		t.Fatalf("unsafe event: %s", v.Records[0])
	}
	x, err := s.owned("gadget_get_results", "dev", v.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	copy := x.view()
	copy.Records[0]["name"] = "tampered"
	if x.view().Records[0]["name"] == "tampered" {
		t.Fatal("snapshot aliases stored bytes")
	}
}
func TestCaptureStopAndCallerCancellation(t *testing.T) {
	rt := testRuntime(t)
	collector := &fakeCollector{}
	s := NewService(rt, collector, nil)
	defer func() { _ = s.Close() }()
	in := newCapture()
	in.DurationSeconds = 30
	started, err := s.captureMutation(mutationContext("gadget_start"), "gadget_start", in)
	if err != nil {
		t.Fatal(err)
	}
	stop := StopInput{MutationInput: core.MutationInput{RequestID: uuid.NewString(), DryRun: true}, SessionInput: SessionInput{Cluster: "dev", SessionID: started.Data.Mutation.SessionID}}
	preview, err := s.stopMutation(mutationContext("gadget_stop"), stop)
	if err != nil || preview.Data.Mutation.Status != "preview" {
		t.Fatalf("preview %+v %v", preview, err)
	}
	x, _ := s.owned("gadget_get_results", "dev", stop.SessionID)
	if x.view().State != SessionRunning {
		t.Fatal("dryrun stopped session")
	}
	stop.DryRun = false
	result, err := s.stopMutation(mutationContext("gadget_stop"), stop)
	if err != nil || result.Data.Capture.State != SessionStopped || collector.prepared[0].closed.Load() != 1 {
		t.Fatalf("stop %+v %v", result, err)
	}
	in = newCapture()
	in.DurationSeconds = 30
	ctx, cancel := context.WithCancel(mutationContext("gadget_run"))
	returned := make(chan struct{})
	go func() { defer close(returned); _, _ = s.captureMutation(ctx, "gadget_run", in) }()
	time.AfterFunc(30*time.Millisecond, cancel)
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("caller cancellation did not stop run")
	}
}
func TestCloseDuringPreparation(t *testing.T) {
	rt := testRuntime(t)
	entered := make(chan struct{})
	collector := &fakeCollector{before: func(ctx context.Context) { close(entered); <-ctx.Done() }}
	s := NewService(rt, collector, nil)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, _ = s.captureMutation(mutationContext("gadget_start"), "gadget_start", newCapture())
	}()
	<-entered
	_ = s.Close()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("preflight did not stop")
	}
	if len(collector.prepared) != 1 || collector.prepared[0].runs.Load() != 0 || collector.prepared[0].closed.Load() != 1 {
		t.Fatal("preparation resources leaked or started after close")
	}
}
func TestCaptureAuthorizationAndInvalidDryRun(t *testing.T) {
	rt := testRuntime(t)
	collector := &fakeCollector{}
	s := NewService(rt, collector, nil)
	defer func() { _ = s.Close() }()
	for _, in := range []CaptureInput{
		{Cluster: "disabled", GadgetName: "observe_dns", MutationInput: core.MutationInput{RequestID: uuid.NewString()}},
		{Cluster: "dev", GadgetName: "observe_dns", MutationInput: core.MutationInput{RequestID: "invalid", DryRun: true}},
	} {
		if _, err := s.captureMutation(mutationContext("gadget_start"), "gadget_start", in); err == nil {
			t.Fatal("invalid capture accepted")
		}
	}
	if len(collector.prepared) != 0 {
		t.Fatal("invalid request touched provider")
	}
}

func TestCompletedSessionsDoNotConsumeConcurrentCapacity(t *testing.T) {
	rt := testRuntime(t)
	s := NewService(rt, &fakeCollector{early: true}, nil)
	defer func() { _ = s.Close() }()
	for range maxSessions + 1 {
		result, err := s.captureMutation(mutationContext("gadget_run"), "gadget_run", newCapture())
		if err != nil || result.Data.Capture == nil || result.Data.Capture.State != SessionCompleted {
			t.Fatalf("completed capture blocked: %+v %v", result, err)
		}
	}
}
func TestCaptureMCPProtocolOutput(t *testing.T) {
	rt := testRuntime(t)
	svc := NewService(rt, &fakeCollector{early: true, emit: []string{`{"k8s":{"hostnetwork":false,"namespace":"default"},"name":"example.com"}`}}, nil)
	defer func() { _ = svc.Close() }()
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	if err := Register(server, svc); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()
	a, b := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fixture-client", Version: "1"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	result, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "inspektor_gadget_observability", Arguments: map[string]any{"action": "run", "cluster": "dev", "gadget_name": "observe_dns", "request_id": uuid.NewString(), "duration_seconds": 1}})
	if err != nil || result.IsError {
		t.Fatalf("call %+v %v content=%+v", result, err, result.Content[0])
	}
	raw, _ := json.Marshal(result.StructuredContent)
	if !bytes.Contains(raw, []byte("example.com")) {
		t.Fatalf("missing projected protocol event: %s", raw)
	}
}

type blockingExtension struct {
	entered, release chan struct{}
	status           string
}

func (f *blockingExtension) Get(context.Context, core.ClusterTarget) (ExtensionStatus, error) {
	return ExtensionStatus{Installed: true, State: "Succeeded"}, nil
}
func (f *blockingExtension) Deploy(context.Context, core.ClusterTarget) (core.MutationResult, string, error) {
	return core.MutationResult{}, "", fmt.Errorf("unexpected deploy")
}
func (f *blockingExtension) Delete(context.Context, core.ClusterTarget) (core.MutationResult, string, error) {
	close(f.entered)
	<-f.release
	ref := ""
	if f.status == "running" {
		ref = "private-fixture-ref"
	}
	return core.MutationResult{Status: f.status}, ref, nil
}
func (f *blockingExtension) Poll(context.Context, core.ClusterTarget, string) (core.MutationResult, error) {
	return core.MutationResult{Status: "succeeded"}, nil
}
func TestRemovalSerializesCaptureAdmission(t *testing.T) {
	for _, status := range []string{"succeeded", "running"} {
		t.Run(status, func(t *testing.T) {
			rt := testRuntime(t)
			provider := &blockingExtension{entered: make(chan struct{}), release: make(chan struct{}), status: status}
			s := NewService(rt, &fakeCollector{}, provider)
			defer func() { _ = s.Close() }()
			result := make(chan error, 1)
			in := ExtensionInput{MutationInput: core.MutationInput{RequestID: uuid.NewString()}, TargetInput: TargetInput{Cluster: "dev"}}
			go func() {
				_, err := s.extensionMutation(mutationContext("gadget_undeploy"), "gadget_undeploy", in)
				result <- err
			}()
			<-provider.entered
			capture, err := s.captureMutation(mutationContext("gadget_start"), "gadget_start", newCapture())
			if err != nil || capture.Data.Mutation.Status != "failed" || capture.Data.Mutation.ErrorCode != "conflict" {
				t.Fatalf("capture entered during delete: %+v %v", capture, err)
			}
			close(provider.release)
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			capture, err = s.captureMutation(mutationContext("gadget_start"), "gadget_start", newCapture())
			if err != nil {
				t.Fatal(err)
			}
			if status == "running" && capture.Data.Mutation.Status != "failed" {
				t.Fatal("async deletion released capture gate early")
			}
			if status == "succeeded" && capture.Data.Mutation.Status != "succeeded" {
				t.Fatal("terminal deletion retained gate")
			}
		})
	}
}
func TestStopTerminalSessionIsExplicitNoOp(t *testing.T) {
	rt := testRuntime(t)
	s := NewService(rt, &fakeCollector{early: true}, nil)
	defer func() { _ = s.Close() }()
	captured, err := s.captureMutation(mutationContext("gadget_run"), "gadget_run", newCapture())
	if err != nil {
		t.Fatal(err)
	}
	result, err := s.stopMutation(mutationContext("gadget_stop"), StopInput{MutationInput: core.MutationInput{RequestID: uuid.NewString()}, SessionInput: SessionInput{Cluster: "dev", SessionID: captured.Data.Mutation.SessionID}})
	if err != nil || result.Data.Mutation.Status != "succeeded" || len(result.Data.Mutation.Changes) != 0 || result.Data.Capture.State != SessionCompleted {
		t.Fatalf("terminal stop %+v %v", result, err)
	}
}
