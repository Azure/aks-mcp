package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func writeRecoveryConfig(t *testing.T, path string, cfg Settings) Settings {
	t.Helper()
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	out, err := LoadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
func openRecoveryRuntime(t *testing.T, cfg Settings) *Runtime {
	t.Helper()
	rt, err := NewRuntime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}
func recoveryConfig() Settings {
	return Settings{AccessLevel: "admin", Toolsets: []string{"kubernetes", "aks", "fleet", "gadget"}, Clusters: map[string]ClusterTarget{"dev": {KubeContext: "first", ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/dev"}}, Profiles: map[string]Profile{"used": {Kind: "image", Targets: []string{"dev"}, Spec: []byte(`{"image":"app:v1"}`)}}}
}

func TestRecoverySurvivesUnrelatedConfigurationChanges(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "mcp.json")
	cfg := writeRecoveryConfig(t, path, recoveryConfig())
	rt := openRecoveryRuntime(t, cfg)
	writes := 0
	prepare := func(context.Context) (MutationPlan, error) { return MutationPlan{Resource: "Deployment/api"}, nil }
	apply := func(context.Context, MutationPlan) (MutationResult, string, error) {
		writes++
		return MutationResult{Status: "succeeded"}, "", nil
	}
	in := MutationInput{RequestID: uuid.NewString()}
	params := struct {
		MutationInput
		ImageProfile string `json:"image_profile"`
	}{in, "used"}
	first, err := RunMutation(context.Background(), rt, "k8s_image_set", "dev", in, params, prepare, apply)
	if err != nil {
		t.Fatal(err)
	}
	dir := rt.store.dir
	if err = rt.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Clusters["new"] = ClusterTarget{KubeContext: "unrelated"}
	cfg.Profiles["new-image"] = Profile{Kind: "image", Targets: []string{"dev"}, Spec: []byte(`{"image":"app:v9"}`)}
	profile := cfg.Profiles["used"]
	profile.Description = "New display label"
	profile.Targets = append(profile.Targets, "new")
	cfg.Profiles["used"] = profile
	cfg = writeRecoveryConfig(t, path, cfg)
	restarted := openRecoveryRuntime(t, cfg)
	status, err := restarted.OperationStatus(context.Background(), "kubernetes", "dev", first.Data.OperationID, nil)
	if err != nil || status.Data.Status != "succeeded" || restarted.store.dir != dir {
		t.Fatal(status, err, restarted.store.dir, dir)
	}
	replay, err := RunMutation(context.Background(), restarted, "k8s_image_set", "dev", in, params, prepare, apply)
	if err != nil || replay.Data.OperationID != first.Data.OperationID || writes != 1 {
		t.Fatal(replay, err, writes)
	}
	listed, err := restarted.ListOperations(context.Background(), "kubernetes", "dev", "succeeded", Pagination{})
	if err != nil || len(listed.Data.Items) != 1 || listed.Data.Items[0].OperationID != first.Data.OperationID {
		t.Fatal(listed, err)
	}
	if err = restarted.Close(); err != nil {
		t.Fatal(err)
	}
	profile = cfg.Profiles["used"]
	profile.Spec = []byte(`{"image":"app:v2"}`)
	cfg.Profiles["used"] = profile
	changed := openRecoveryRuntime(t, writeRecoveryConfig(t, path, cfg))
	if _, err = changed.OperationStatus(context.Background(), "kubernetes", "dev", first.Data.OperationID, nil); err == nil {
		t.Fatal("changed profile retained operation authority")
	}
	if _, err = RunMutation(context.Background(), changed, "k8s_image_set", "dev", in, params, prepare, apply); err == nil || writes != 1 {
		t.Fatal("changed profile replay dispatched", err, writes)
	}
}

func TestExistingLedgerIsReusedAndMigratedUnderItsOriginalLock(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "mcp.json")
	cfg := writeRecoveryConfig(t, path, recoveryConfig())
	rt := openRecoveryRuntime(t, cfg)
	legacyBinding := rt.operationBinding()
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	oldDir := filepath.Join(base, "aks-mcp", "operations", legacyBinding[:24])
	old, err := NewOperationStore(oldDir)
	if err != nil {
		t.Fatal(err)
	}
	request := uuid.NewString()
	hash := sha256.Sum256([]byte(`{}`))
	record, _, err := old.Reserve("k8s_scale", "dev", request, hex.EncodeToString(hash[:]), legacyBinding)
	if err != nil {
		t.Fatal(err)
	}
	record.Result.Status = "succeeded"
	if err = old.Update(record); err != nil {
		t.Fatal(err)
	}
	if err = rt.InitOperations(); err == nil || !strings.Contains(err.Error(), "operation_store_busy") {
		t.Fatal("live old owner was not protected", err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	if err = rt.InitOperations(); err != nil {
		t.Fatal(err)
	}
	if rt.store.dir != oldDir {
		t.Fatal("migration abandoned old ledger", rt.store.dir)
	}
	migrated, err := rt.store.Get(record.ID)
	if err != nil || migrated.Scope == nil {
		t.Fatal("old binding not migrated", migrated, err)
	}
	if err = rt.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Profiles["unrelated"] = Profile{Kind: "image", Targets: []string{"dev"}, Spec: []byte(`{"image":"app:v3"}`)}
	next := openRecoveryRuntime(t, writeRecoveryConfig(t, path, cfg))
	status, err := next.OperationStatus(context.Background(), "kubernetes", "dev", record.ID, nil)
	if err != nil || status.Data.Status != "succeeded" || next.store.dir != oldDir {
		t.Fatal(status, err)
	}
	in := MutationInput{RequestID: request}
	_, err = RunMutation(context.Background(), next, "k8s_scale", "dev", in, in, func(context.Context) (MutationPlan, error) {
		t.Fatal("replayed preparation")
		return MutationPlan{}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryDiscoveryScopesPaginationAndPrivateData(t *testing.T) {
	cfg := recoveryConfig()
	cfg.StateDir = t.TempDir()
	cfg.Clusters["other"] = cfg.Clusters["dev"]
	rt := openRecoveryRuntime(t, cfg)
	var firstID string
	for _, item := range []struct{ operation, target, status string }{{"k8s_scale", "dev", "running"}, {"k8s_restart", "dev", "running"}, {"k8s_scale", "other", "running"}, {"aks_cluster_stop", "dev", "running"}} {
		in := MutationInput{RequestID: uuid.NewString()}
		out, err := RunMutation(context.Background(), rt, item.operation, item.target, in, in, func(context.Context) (MutationPlan, error) { return MutationPlan{Resource: "private-resource"}, nil }, func(context.Context, MutationPlan) (MutationResult, string, error) {
			return MutationResult{Status: item.status}, "secret-poll-reference", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if firstID == "" {
			firstID = out.Data.OperationID
		}
	}
	page, err := rt.ListOperations(context.Background(), "kubernetes", "dev", "running", Pagination{PageSize: 1})
	if err != nil || len(page.Data.Items) != 1 || page.Data.NextCursor == "" {
		t.Fatal(page, err)
	}
	b, _ := json.Marshal(page)
	for _, forbidden := range []string{"secret-poll-reference", "private-resource", "request_id", "binding", "input_hash"} {
		if strings.Contains(string(b), forbidden) {
			t.Fatal("private data in discovery", string(b))
		}
	}
	if _, err = rt.ListOperations(context.Background(), "kubernetes", "other", "running", Pagination{Cursor: page.Data.NextCursor}); err == nil {
		t.Fatal("cross-target cursor accepted")
	}
	if _, err = rt.ListOperations(context.Background(), "aks", "dev", "running", Pagination{Cursor: page.Data.NextCursor}); err == nil {
		t.Fatal("cross-domain cursor accepted")
	}
	next, err := rt.ListOperations(context.Background(), "kubernetes", "dev", "running", Pagination{Cursor: page.Data.NextCursor})
	if err != nil || len(next.Data.Items) != 1 || next.Data.Items[0].OperationID == page.Data.Items[0].OperationID {
		t.Fatal(next, err)
	}
	if err = rt.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.AccessLevel = "readonly"
	reopened := openRecoveryRuntime(t, cfg)
	listed, err := reopened.ListOperations(context.Background(), "kubernetes", "dev", "running", Pagination{})
	if err != nil || len(listed.Data.Items) != 2 {
		t.Fatal(listed, err)
	}
	completed, err := reopened.OperationStatus(context.Background(), "kubernetes", "dev", firstID, func(context.Context, OperationRecord) (MutationResult, error) {
		return MutationResult{Status: "succeeded"}, nil
	})
	if err != nil || completed.Data.Status != "succeeded" {
		t.Fatal(completed, err)
	}
}

func TestFleetSecondaryClusterBindingSurvivesOnlyUnrelatedChanges(t *testing.T) {
	cfg := recoveryConfig()
	cfg.StateDir = t.TempDir()
	cfg.Fleets = map[string]FleetTarget{"f": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/f"}}
	rt := openRecoveryRuntime(t, cfg)
	in := MutationInput{RequestID: uuid.NewString()}
	params := struct {
		MutationInput
		Cluster string `json:"cluster"`
	}{in, "dev"}
	out, err := RunMutation(context.Background(), rt, "aks_fleet_member_add", "f", in, params, func(context.Context) (MutationPlan, error) { return MutationPlan{}, nil }, func(context.Context, MutationPlan) (MutationResult, string, error) {
		return MutationResult{Status: "succeeded"}, "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = rt.Close(); err != nil {
		t.Fatal(err)
	}
	target := cfg.Clusters["dev"]
	target.ResourceID = strings.Replace(target.ResourceID, "managedClusters/dev", "managedClusters/rebound", 1)
	cfg.Clusters["dev"] = target
	changed := openRecoveryRuntime(t, cfg)
	if _, err = changed.OperationStatus(context.Background(), "fleet", "f", out.Data.OperationID, nil); err == nil {
		t.Fatal("secondary cluster rebinding accepted")
	}
}

func TestEmptyLegacyLedgerRetainsUpgradeLock(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cfg := writeRecoveryConfig(t, filepath.Join(t.TempDir(), "mcp.json"), recoveryConfig())
	rt := openRecoveryRuntime(t, cfg)
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "aks-mcp", "operations", rt.operationBinding()[:24])
	old, err := NewOperationStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	if _, err = os.Stat(filepath.Join(dir, operationLedgerFile)); !os.IsNotExist(err) {
		t.Fatal("expected empty legacy store", err)
	}
	if err = rt.InitOperations(); err == nil || !strings.Contains(err.Error(), "operation_store_busy") {
		t.Fatal("empty old ledger lock bypassed", err)
	}
	if err = old.Close(); err != nil {
		t.Fatal(err)
	}
	if err = rt.InitOperations(); err != nil || rt.store.dir != dir {
		t.Fatal("did not retain original directory", err)
	}
}

func TestInlineConfigurationsHaveIndependentLedgers(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cfg := recoveryConfig()
	first := openRecoveryRuntime(t, cfg)
	if err := first.InitOperations(); err != nil {
		t.Fatal(err)
	}
	cfg.Clusters["different"] = ClusterTarget{KubeContext: "different"}
	second := openRecoveryRuntime(t, cfg)
	if err := second.InitOperations(); err != nil {
		t.Fatal(err)
	}
	if first.store.dir == second.store.dir {
		t.Fatal("independent inline configurations share ledger")
	}
}

func TestOperationBindingTracksOnlyRelevantAuthority(t *testing.T) {
	cfg := recoveryConfig()
	cfg.Kubeconfig = "/original"
	cfg.Fleets = map[string]FleetTarget{"f": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/fleets/f", KubeContext: "hub", AllowClusterScoped: true}}
	first := openRecoveryRuntime(t, cfg)
	scopes := map[string]*OperationScope{
		"aks_cluster_stop":           {Version: 1},
		"aks_fleet_member_add":       {Version: 1, Clusters: []string{"dev"}},
		"aks_fleet_placement_delete": {Version: 1},
		"k8s_scale":                  {Version: 1},
	}
	bindings := map[string]string{}
	targetFor := func(op string) string {
		if strings.HasPrefix(op, "aks_fleet_") {
			return "f"
		}
		return "dev"
	}
	for op, scope := range scopes {
		var err error
		bindings[op], err = first.scopedBinding(op, targetFor(op), scope)
		if err != nil {
			t.Fatal(err)
		}
	}
	cluster := cfg.Clusters["dev"]
	cluster.Namespaces = []string{"other", "default"}
	cluster.Gadget = &GadgetSettings{}
	cfg.Clusters["dev"] = cluster
	cfg.Kubeconfig = "/changed"
	fleet := cfg.Fleets["f"]
	fleet.KubeContext = "changed-hub"
	cfg.Fleets["f"] = fleet
	changed := openRecoveryRuntime(t, cfg)
	for op, scope := range scopes {
		got, err := changed.scopedBinding(op, targetFor(op), scope)
		if err != nil {
			t.Fatal(err)
		}
		wantSame := op == "aks_cluster_stop" || op == "aks_fleet_member_add"
		if (got == bindings[op]) != wantSame {
			t.Errorf("%s relevant authority comparison failed", op)
		}
	}
	before, err := changed.scopedBinding("k8s_scale", "dev", scopes["k8s_scale"])
	if err != nil {
		t.Fatal(err)
	}
	cluster.Namespaces = []string{"default", "other", "default"}
	cfg.Clusters["dev"] = cluster
	reordered := openRecoveryRuntime(t, cfg)
	after, err := reordered.scopedBinding("k8s_scale", "dev", scopes["k8s_scale"])
	if err != nil || before != after {
		t.Fatal("namespace order changes authority", err)
	}
}

func TestLegacyMigrationRequiresOriginalConfiguration(t *testing.T) {
	cfg := recoveryConfig()
	cfg.StateDir = t.TempDir()
	rt := openRecoveryRuntime(t, cfg)
	store, err := NewOperationStore(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := store.Reserve("k8s_scale", "dev", uuid.NewString(), strings.Repeat("0", 64), rt.operationBinding())
	if err != nil {
		t.Fatal(err)
	}
	record.Result.Status = "succeeded"
	if err = store.Update(record); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	cfg.Profiles["added"] = Profile{Kind: "image", Targets: []string{"dev"}, Spec: []byte(`{"image":"new:v1"}`)}
	changed := openRecoveryRuntime(t, cfg)
	if _, err = changed.OperationStatus(context.Background(), "kubernetes", "dev", record.ID, nil); err == nil {
		t.Fatal("guessed legacy authority after config changed")
	}
	if err = changed.Close(); err != nil {
		t.Fatal(err)
	}
	delete(cfg.Profiles, "added")
	restored := openRecoveryRuntime(t, cfg)
	if _, err = restored.OperationStatus(context.Background(), "kubernetes", "dev", record.ID, nil); err != nil {
		t.Fatal("original configuration could not migrate", err)
	}
}

func TestLedgerLocatorRejectsCorruptAndEscapingPaths(t *testing.T) {
	for _, body := range []string{`null`, `{}`, `{"legacy":"../../outside"}`, `{"legacy":"ABCDEF0123456789ABCDEF01"}`, `{"unknown":"path"}`, `{} {}`} {
		t.Run(body, func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			cfg := writeRecoveryConfig(t, filepath.Join(t.TempDir(), "mcp.json"), recoveryConfig())
			rt := openRecoveryRuntime(t, cfg)
			if _, err := rt.defaultStateDirectory(); err != nil {
				t.Fatal(err)
			}
			base, err := os.UserCacheDir()
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(cfg.sourcePath))
			locator := filepath.Join(base, "aks-mcp", "operations", "config-"+hex.EncodeToString(sum[:12]), "location.json")
			if err = os.WriteFile(locator, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = rt.defaultStateDirectory(); err == nil {
				t.Fatal("invalid locator accepted")
			}
		})
	}
}

func TestProviderFailureDetailsSurviveLedgerAndRestart(t *testing.T) {
	for _, phase := range []string{"prepare", "apply", "poll"} {
		t.Run(phase, func(t *testing.T) {
			cfg := recoveryConfig()
			cfg.StateDir = t.TempDir()
			rt := openRecoveryRuntime(t, cfg)
			providerErr := ParseProviderError(403, map[string]string{"x-ms-request-id": "01234567-89ab-4def-8123-456789abcdef"}, []byte(`{"error":{"code":"AuthorizationFailed","message":"never-store-provider-secret"}}`), Error("upstream_forbidden", "Azure authorization failed"))
			in := MutationInput{RequestID: uuid.NewString()}
			out, err := RunMutation(context.Background(), rt, "aks_cluster_stop", "dev", in, in, func(context.Context) (MutationPlan, error) {
				if phase == "prepare" {
					return MutationPlan{}, providerErr
				}
				return MutationPlan{}, nil
			}, func(context.Context, MutationPlan) (MutationResult, string, error) {
				if phase == "apply" {
					return MutationResult{}, "", RejectedMutation(providerErr)
				}
				return MutationResult{Status: "running"}, "private-poll", nil
			})
			if phase == "poll" {
				if err != nil {
					t.Fatal(err)
				}
				_, err = rt.OperationStatus(context.Background(), "aks", "dev", out.Data.OperationID, func(context.Context, OperationRecord) (MutationResult, error) {
					return MutationResult{Status: "failed", ErrorCode: "operation_failed", ErrorDetails: ErrorDetails(providerErr)}, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			list, err := rt.ListOperations(context.Background(), "aks", "dev", "failed", Pagination{})
			if err != nil || len(list.Data.Items) != 1 {
				t.Fatal(list, err)
			}
			id := list.Data.Items[0].OperationID
			if err = rt.Close(); err != nil {
				t.Fatal(err)
			}
			reopened := openRecoveryRuntime(t, cfg)
			status, err := reopened.OperationStatus(context.Background(), "aks", "dev", id, nil)
			if err != nil || status.Data.ErrorDetails == nil || status.Data.ErrorDetails.ProviderCode != "AuthorizationFailed" || status.Data.ErrorDetails.HTTPStatus != 403 || status.Data.ErrorDetails.RequestID == "" {
				t.Fatal(status, err)
			}
			raw, err := os.ReadFile(filepath.Join(cfg.StateDir, operationLedgerFile))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "never-store-provider-secret") {
				t.Fatal("provider message persisted")
			}
		})
	}
}

func TestOperationScopeIsImmutableAndValidated(t *testing.T) {
	store, err := NewOperationStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	scope := &OperationScope{Version: 1, Profiles: []string{"a"}}
	record, _, err := store.Reserve("k8s_scale", "dev", uuid.NewString(), strings.Repeat("0", 64), strings.Repeat("1", 64), scope)
	if err != nil {
		t.Fatal(err)
	}
	record.Scope = &OperationScope{Version: 1, Profiles: []string{"b"}}
	if err = store.Update(record); err == nil {
		t.Fatal("operation authority could be replaced")
	}
	for _, invalid := range []*OperationScope{{Version: 2}, {Version: 1, Profiles: []string{"b", "a"}}, {Version: 1, Clusters: []string{"a", "a"}}, {Version: 1, Profiles: []string{"../escape"}}} {
		if _, _, err = store.Reserve("k8s_scale", "dev", uuid.NewString(), strings.Repeat("0", 64), strings.Repeat("1", 64), invalid); err == nil {
			t.Fatal("invalid scope accepted")
		}
	}
}

func TestRecoveryRequiresUsedNamespaceWithoutBindingUnrelatedGrants(t *testing.T) {
	cfg := recoveryConfig()
	cfg.StateDir = t.TempDir()
	rt := openRecoveryRuntime(t, cfg)
	in := MutationInput{RequestID: uuid.NewString()}
	writes := 0
	prepare := func(context.Context) (MutationPlan, error) { return MutationPlan{}, nil }
	apply := func(context.Context, MutationPlan) (MutationResult, string, error) {
		writes++
		return MutationResult{Status: "succeeded"}, "", nil
	}
	first, err := RunMutation(context.Background(), rt, "k8s_scale", "dev", in, in, prepare, apply)
	if err != nil {
		t.Fatal(err)
	}
	if err = rt.Close(); err != nil {
		t.Fatal(err)
	}
	target := cfg.Clusters["dev"]
	target.Namespaces = []string{"default", "extra"}
	target.DefaultNamespace = "extra"
	target.AllowClusterScoped = true
	cfg.Clusters["dev"] = target
	added := openRecoveryRuntime(t, cfg)
	if _, err = added.OperationStatus(context.Background(), "kubernetes", "dev", first.Data.OperationID, nil); err != nil {
		t.Fatal("unrelated grant invalidated history", err)
	}
	if _, err = RunMutation(context.Background(), added, "k8s_scale", "dev", in, in, prepare, apply); err != nil || writes != 1 {
		t.Fatal("changed default caused redispatch", err, writes)
	}
	if err = added.Close(); err != nil {
		t.Fatal(err)
	}
	target.Namespaces = []string{"extra"}
	cfg.Clusters["dev"] = target
	removed := openRecoveryRuntime(t, cfg)
	if _, err = removed.OperationStatus(context.Background(), "kubernetes", "dev", first.Data.OperationID, nil); err == nil {
		t.Fatal("revoked namespace retained authority")
	}
	if _, err = RunMutation(context.Background(), removed, "k8s_scale", "dev", in, in, prepare, apply); err == nil || writes != 1 {
		t.Fatal("revoked namespace replayed", err, writes)
	}
}

func TestIdenticalInitialFilesShareLegacyCompatibleLedger(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	cfg := recoveryConfig()
	first := openRecoveryRuntime(t, writeRecoveryConfig(t, filepath.Join(t.TempDir(), "first.json"), cfg))
	secondCfg := writeRecoveryConfig(t, filepath.Join(t.TempDir(), "second.json"), cfg)
	second := openRecoveryRuntime(t, secondCfg)
	if err := first.InitOperations(); err != nil {
		t.Fatal(err)
	}
	if err := second.InitOperations(); err == nil || !strings.Contains(err.Error(), "operation_store_busy") {
		t.Fatal("identical configuration bypassed shared replay lock", err)
	}
	secondCfg.StateDir = t.TempDir()
	independent := openRecoveryRuntime(t, secondCfg)
	if err := independent.InitOperations(); err != nil {
		t.Fatal("explicitly independent deployment could not start", err)
	}
}
