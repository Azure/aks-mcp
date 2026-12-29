package core

import (
	"encoding/json"
	"slices"
	"sync"
)

type Runtime struct {
	settings         Settings
	mu               sync.Mutex
	cursors          map[string]cursorEntry
	groups           map[string]map[string]registeredOperation
	storeMu          sync.Mutex
	store            *OperationStore
	closed           bool
	activeOperations sync.WaitGroup
	closeOnce        sync.Once
	closeErr         error
}

func NewRuntime(c Settings) (*Runtime, error) {
	// Copy all caller-owned maps/slices before validation or use.
	b, e := json.Marshal(c)
	if e != nil {
		return nil, e
	}
	var copy Settings
	if e = json.Unmarshal(b, &copy); e != nil {
		return nil, e
	}
	copy.sourcePath = c.sourcePath
	if e = copy.Normalize(); e != nil {
		return nil, e
	}
	return &Runtime{settings: copy, cursors: make(map[string]cursorEntry)}, nil
}
func (r *Runtime) Settings() Settings {
	b, _ := json.Marshal(r.settings)
	var c Settings
	_ = json.Unmarshal(b, &c)
	c.sourcePath = r.settings.sourcePath
	_ = c.Normalize()
	return c
}
func (r *Runtime) Enabled(toolset string) bool {
	// Discovery is an internal, always-on capability; it never accesses a provider.
	return toolset == "discovery" || slices.Contains(r.settings.Toolsets, toolset)
}
func (r *Runtime) Target(alias string) (ClusterTarget, error) {
	t, ok := r.settings.Clusters[alias]
	if !ok {
		return t, Error("target_not_configured", "unknown cluster alias; call aks_targets({}) and use a returned alias as cluster. If the intended target is absent, operator startup configuration is required")
	}
	t.Namespaces = slices.Clone(t.Namespaces)
	t.NamespacePatterns = slices.Clone(t.NamespacePatterns)
	if t.Gadget != nil {
		g := *t.Gadget
		t.Gadget = &g
	}
	return t, nil
}
func (r *Runtime) AzureTarget(alias string) (ClusterTarget, error) {
	t, err := r.Target(alias)
	if err != nil {
		return t, err
	}
	return t, t.RequireAzureBinding()
}
func (r *Runtime) Fleet(alias string) (FleetTarget, error) {
	t, ok := r.settings.Fleets[alias]
	if !ok {
		return t, Error("target_not_configured", "unknown fleet alias; call aks_targets with kind=fleet and use a returned alias as fleet. If the intended target is absent, operator startup configuration is required")
	}
	return t, nil
}
func (r *Runtime) Application(cluster, alias string) (ApplicationTarget, error) {
	t, ok := r.settings.Applications[alias]
	if !ok {
		return t, Error("target_not_configured", "unknown application alias; use an alias from the selected cluster's applications in aks_targets")
	}
	if t.Cluster != cluster {
		return t, Error("scope_denied", "application is not bound to the selected cluster")
	}
	t.Roles = slices.Clone(t.Roles)
	return t, nil
}
func (r *Runtime) Namespace(t ClusterTarget, n string) (string, error) { return Namespace(t, n) }
func (r *Runtime) Namespaces(t ClusterTarget, ns []string) ([]string, error) {
	return Namespaces(t, ns)
}
func Namespace(t ClusterTarget, n string) (string, error) {
	if n == "" {
		n = t.DefaultNamespace
	}
	if !t.AllowsNamespace(n) {
		return "", Error("scope_denied", "namespace is outside the configured scope")
	}
	return n, nil
}
func Namespaces(t ClusterTarget, ns []string) ([]string, error) {
	if len(ns) == 0 {
		ns = []string{t.DefaultNamespace}
	}
	if len(ns) > 16 {
		return nil, Invalid("at most 16 namespaces are allowed")
	}
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		if n == "" {
			return nil, Invalid("namespace cannot be empty")
		}
		v, e := Namespace(t, n)
		if e != nil {
			return nil, e
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.Sort(out)
	return out, nil
}

// Close releases durable operation state ownership after all calls have stopped.
func (r *Runtime) Close() error {
	r.closeOnce.Do(func() {
		r.storeMu.Lock()
		r.closed = true
		r.storeMu.Unlock()
		r.activeOperations.Wait()
		r.storeMu.Lock()
		defer r.storeMu.Unlock()
		if r.store != nil {
			r.closeErr = r.store.Close()
		}
	})
	return r.closeErr
}
