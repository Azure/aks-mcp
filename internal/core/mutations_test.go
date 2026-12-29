package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func mutationRuntime(t *testing.T, level string) *Runtime {
	t.Helper()
	cfg := testSettings()
	cfg.AccessLevel = level
	cfg.StateDir = t.TempDir()
	rt, e := NewRuntime(cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func TestMutationDryRunAuthorizationAndReplay(t *testing.T) {
	rt := mutationRuntime(t, "readwrite")
	var reads, writes int
	prepare := func(context.Context) (MutationPlan, error) {
		reads++
		return MutationPlan{Resource: "deployment/api", Changes: []Change{{Field: "replicas", After: "2"}}}, nil
	}
	apply := func(context.Context, MutationPlan) (MutationResult, string, error) {
		writes++
		return MutationResult{Status: "succeeded"}, "", nil
	}
	input := MutationInput{RequestID: uuid.NewString(), DryRun: true}
	preview, e := RunMutation(context.Background(), rt, "k8s_scale", "prod", input, input, prepare, apply)
	if e != nil || preview.Data.Status != "preview" || writes != 0 || reads != 1 || rt.store != nil {
		t.Fatalf("preview=%+v reads=%d writes=%d error=%v", preview, reads, writes, e)
	}
	input.DryRun = false
	first, e := RunMutation(context.Background(), rt, "k8s_scale", "prod", input, input, prepare, apply)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := RunMutation(context.Background(), rt, "k8s_scale", "prod", input, input, prepare, apply)
	if e != nil || writes != 1 || reads != 2 || replay.Data.OperationID != first.Data.OperationID {
		t.Fatal(replay, reads, writes, e)
	}
	if _, e = RunMutation(context.Background(), rt, "k8s_restart", "prod", input, input, prepare, apply); e == nil {
		t.Fatal("cross-action replay accepted")
	}
	denied := mutationRuntime(t, "readonly")
	if _, e = RunMutation(context.Background(), denied, "k8s_scale", "prod", input, input, prepare, apply); e == nil || reads != 2 || writes != 1 {
		t.Fatal("authorization did not precede provider work")
	}
}

func TestMutationUnknownIsNotRetriedAfterRestart(t *testing.T) {
	rt := mutationRuntime(t, "admin")
	cfg := rt.Settings()
	var writes int
	prepare := func(context.Context) (MutationPlan, error) { return MutationPlan{Resource: "cluster/prod"}, nil }
	apply := func(ctx context.Context, _ MutationPlan) (MutationResult, string, error) {
		_ = takeMutationDispatch(ctx)
		writes++
		return MutationResult{}, "", context.DeadlineExceeded
	}
	in := MutationInput{RequestID: uuid.NewString()}
	first, e := RunMutation(context.Background(), rt, "aks_cluster_stop", "prod", in, in, prepare, apply)
	if e != nil || first.Data.Status != "unknown" {
		t.Fatal(first, e)
	}
	if e = rt.Close(); e != nil {
		t.Fatal(e)
	}
	restarted, e := NewRuntime(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = restarted.Close() }()
	again, e := RunMutation(context.Background(), restarted, "aks_cluster_stop", "prod", in, in, prepare, apply)
	if e != nil || again.Data.OperationID != first.Data.OperationID || again.Data.Status != "unknown" || writes != 1 {
		t.Fatal(again, writes, e)
	}
}

func TestMutationConcurrentReplayAndStatusScope(t *testing.T) {
	rt := mutationRuntime(t, "admin")
	var writes atomic.Int32
	prepare := func(context.Context) (MutationPlan, error) { return MutationPlan{Resource: "cluster/prod"}, nil }
	apply := func(context.Context, MutationPlan) (MutationResult, string, error) {
		writes.Add(1)
		return MutationResult{Status: "running"}, "private-poll-reference", nil
	}
	in := MutationInput{RequestID: uuid.NewString()}
	var wg sync.WaitGroup
	ids := make(chan string, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := RunMutation(context.Background(), rt, "aks_cluster_stop", "prod", in, in, prepare, apply)
			if e != nil {
				t.Error(e)
				return
			}
			ids <- r.Data.OperationID
		}()
	}
	wg.Wait()
	close(ids)
	var id string
	for got := range ids {
		if id == "" {
			id = got
		}
		if id != got {
			t.Fatal("different operation ids")
		}
	}
	if writes.Load() != 1 {
		t.Fatal("duplicate dispatch", writes.Load())
	}
	polled := 0
	poll := func(_ context.Context, r OperationRecord) (MutationResult, error) {
		polled++
		if r.PollReference != "private-poll-reference" {
			t.Fatal("poll reference lost")
		}
		return MutationResult{Status: "succeeded"}, nil
	}
	if _, e := rt.OperationStatus(context.Background(), "kubernetes", "prod", id, poll); e == nil {
		t.Fatal("cross-domain status accepted")
	}
	if polled != 0 {
		t.Fatal("denied poll reached provider")
	}
	status, e := rt.OperationStatus(context.Background(), "aks", "prod", id, poll)
	if e != nil || status.Data.Status != "succeeded" {
		t.Fatal(status, e)
	}
	_, e = rt.OperationStatus(context.Background(), "aks", "prod", id, poll)
	if e != nil || polled != 1 {
		t.Fatal("terminal operation repolled", polled, e)
	}
}

func TestTargetAccessAndProfileBinding(t *testing.T) {
	cfg := testSettings()
	cfg.AccessLevel = "admin"
	target := cfg.Clusters["prod"]
	target.AccessLevel = "readonly"
	cfg.Clusters["prod"] = target
	cfg.Profiles = map[string]Profile{"image": {Kind: "image", Targets: []string{"prod"}, Spec: []byte(`{"image":"example.invalid/app@sha256:012345"}`)}}
	rt, e := NewRuntime(cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = rt.Authorize("k8s_scale", "prod"); e == nil {
		t.Fatal("target ceiling ignored")
	}
	if e = rt.Authorize("k8s_resource_get", "prod"); e != nil {
		t.Fatal(e)
	}
	if _, e = rt.Profile("image", "aks/cluster", "prod"); e == nil {
		t.Fatal("profile kind ignored")
	}
	if _, e = rt.Profile("image", "image", "elsewhere"); e == nil {
		t.Fatal("profile target ignored")
	}
	p, e := rt.Profile("image", "image", "prod")
	if e != nil {
		t.Fatal(e)
	}
	p.Spec[0] = 'x'
	p.Targets[0] = "other"
	if _, e = rt.Profile("image", "image", "prod"); e != nil {
		t.Fatal("mutable profile binding", e)
	}
}

func TestPrepareFailureIsTerminalWithoutDispatch(t *testing.T) {
	rt := mutationRuntime(t, "admin")
	called := false
	in := MutationInput{RequestID: uuid.NewString()}
	prepare := func(context.Context) (MutationPlan, error) { return MutationPlan{}, Invalid("bad resource") }
	apply := func(context.Context, MutationPlan) (MutationResult, string, error) {
		called = true
		return MutationResult{}, "", errors.New("must not run")
	}
	if _, e := RunMutation(context.Background(), rt, "k8s_resource_create", "prod", in, in, prepare, apply); e == nil {
		t.Fatal("expected preflight error")
	}
	replay, e := RunMutation(context.Background(), rt, "k8s_resource_create", "prod", in, in, prepare, apply)
	if e != nil || replay.Data.Status != "failed" || called {
		t.Fatal(replay, called, e)
	}
}

func TestRuntimeCloseWaitsForMutationPersistence(t *testing.T) {
	rt := mutationRuntime(t, "admin")
	entered, proceed := make(chan struct{}), make(chan struct{})
	completed := make(chan error, 1)
	in := MutationInput{RequestID: uuid.NewString()}
	go func() {
		_, e := RunMutation(context.Background(), rt, "aks_cluster_stop", "prod", in, in,
			func(context.Context) (MutationPlan, error) { return MutationPlan{Resource: "cluster/prod"}, nil },
			func(context.Context, MutationPlan) (MutationResult, string, error) {
				close(entered)
				<-proceed
				return MutationResult{Status: "succeeded"}, "", nil
			})
		completed <- e
	}()
	<-entered
	closing := make(chan error, 1)
	go func() { closing <- rt.Close() }()
	// Waiting is verified by the persisted result after the blocked write finishes.
	close(proceed)
	if e := <-completed; e != nil {
		t.Fatal(e)
	}
	if e := <-closing; e != nil {
		t.Fatal(e)
	}
	reopened, e := NewOperationStore(rt.Settings().StateDir)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { _ = reopened.Close() }()
	if e = reopened.transaction(func(records map[string]OperationRecord) error {
		for _, r := range records {
			if r.Result.Status != "succeeded" {
				t.Errorf("close lost final state: %s", r.Result.Status)
			}
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if e = rt.InitOperations(); e == nil {
		t.Fatal("closed runtime reopened")
	}
}

func TestProviderPanicLeavesDurableOutcome(t *testing.T) {
	for _, phase := range []string{"prepare", "apply"} {
		t.Run(phase, func(t *testing.T) {
			rt := mutationRuntime(t, "admin")
			in := MutationInput{RequestID: uuid.NewString()}
			prepare := func(context.Context) (MutationPlan, error) {
				if phase == "prepare" {
					panic("private preparation details")
				}
				return MutationPlan{Resource: "cluster/prod"}, nil
			}
			apply := func(ctx context.Context, _ MutationPlan) (MutationResult, string, error) {
				_ = takeMutationDispatch(ctx)
				panic("private provider details")
			}
			first, e := RunMutation(context.Background(), rt, "aks_cluster_stop", "prod", in, in, prepare, apply)
			if phase == "prepare" && e == nil {
				t.Fatal("preparation panic succeeded")
			}
			if phase == "apply" && (e != nil || first.Data.Status != "unknown") {
				t.Fatal(first, e)
			}
			replay, e := RunMutation(context.Background(), rt, "aks_cluster_stop", "prod", in, in, prepare, apply)
			want := "failed"
			if phase == "apply" {
				want = "unknown"
			}
			if e != nil || replay.Data.Status != want {
				t.Fatal("panic left intermediate state", replay, e)
			}
		})
	}
}

func TestLocalMutationRejectsRebindingAfterRestart(t *testing.T) {
	for _, field := range []string{"context", "kubeconfig"} {
		t.Run(field, func(t *testing.T) {
			cfg := Settings{AccessLevel: "readwrite", Toolsets: []string{"kubernetes"}, StateDir: t.TempDir(),
				Kubeconfig: "/operator/first-config", Clusters: map[string]ClusterTarget{"local": {KubeContext: "first"}}}
			rt, err := NewRuntime(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rt.Close() }()
			calls := 0
			prepare := func(context.Context) (MutationPlan, error) { return MutationPlan{Resource: "deployment/api"}, nil }
			apply := func(context.Context, MutationPlan) (MutationResult, string, error) {
				calls++
				return MutationResult{Status: "succeeded"}, "", nil
			}
			in := MutationInput{RequestID: uuid.NewString()}
			first, err := RunMutation(context.Background(), rt, "k8s_scale", "local", in, in, prepare, apply)
			if err != nil {
				t.Fatal(err)
			}
			if err = rt.Close(); err != nil {
				t.Fatal(err)
			}
			if field == "context" {
				cfg.Clusters["local"] = ClusterTarget{KubeContext: "second"}
			} else {
				cfg.Kubeconfig = "/operator/second-config"
			}
			rebound, err := NewRuntime(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rebound.Close() }()
			if _, err = RunMutation(context.Background(), rebound, "k8s_scale", "local", in, in, prepare, apply); err == nil || calls != 1 {
				t.Fatal("rebound target accepted replay", err, calls)
			}
			if _, err = rebound.OperationStatus(context.Background(), "kubernetes", "local", first.Data.OperationID, nil); err == nil {
				t.Fatal("rebound target exposed previous operation")
			}
		})
	}
}

func TestInvalidPlanFailsPreviewAndPersistsFailureBeforeDispatch(t *testing.T) {
	tooMany := make([]Change, 33)
	for i := range tooMany {
		tooMany[i] = Change{Field: "replicas", After: "2"}
	}
	for name, plan := range map[string]MutationPlan{
		"changes":     {Changes: tooMany},
		"field":       {Changes: []Change{{Field: strings.Repeat("x", 129)}}},
		"before":      {Changes: []Change{{Field: "x", Before: strings.Repeat("x", 4097)}}},
		"after":       {Changes: []Change{{Field: "x", After: strings.Repeat("x", 4097)}}},
		"resource":    {Resource: strings.Repeat("x", 4097)},
		"concurrency": {ConcurrencyProtection: strings.Repeat("x", 129)},
	} {
		t.Run(name, func(t *testing.T) {
			rt := mutationRuntime(t, "readwrite")
			prepares := 0
			prepare := func(context.Context) (MutationPlan, error) { prepares++; return plan, nil }
			apply := func(context.Context, MutationPlan) (MutationResult, string, error) {
				t.Fatal("invalid plan dispatched")
				return MutationResult{}, "", nil
			}
			in := MutationInput{RequestID: uuid.NewString(), DryRun: true}
			if _, err := RunMutation(context.Background(), rt, "k8s_scale", "prod", in, in, prepare, apply); err == nil || rt.store != nil {
				t.Fatal("invalid preview accepted or opened ledger", err)
			}
			in.DryRun = false
			if _, err := RunMutation(context.Background(), rt, "k8s_scale", "prod", in, in, prepare, apply); err == nil {
				t.Fatal("invalid plan accepted")
			}
			replay, err := RunMutation(context.Background(), rt, "k8s_scale", "prod", in, in, prepare, apply)
			if err != nil || replay.Data.Status != "failed" || replay.Data.ErrorCode != "invalid_argument" || prepares != 2 {
				t.Fatal(replay, err, prepares)
			}
			record, err := rt.store.Get(replay.Data.OperationID)
			if err != nil || record.Result.Status != "failed" || len(record.Result.Changes) != 0 {
				t.Fatal("invalid plan persisted or record stuck", record, err)
			}
		})
	}
}
