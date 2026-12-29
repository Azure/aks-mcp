package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// OperationScope stores only configuration aliases needed to revalidate a record.
// It never stores manifests, credentials or arbitrary tool parameters.
type OperationScope struct {
	Version    int                       `json:"version"`
	Kubernetes *KubernetesOperationScope `json:"kubernetes,omitempty"`
	Profiles   []string                  `json:"profiles,omitempty"`
	Clusters   []string                  `json:"clusters,omitempty"`
}

// KubernetesOperationScope records the authority actually needed by a write.
type KubernetesOperationScope struct {
	Namespaces    []string `json:"namespaces,omitempty"`
	ClusterScoped bool     `json:"cluster_scoped,omitempty"`
}

func (r *Runtime) mutationScope(operation, target string, fields map[string]any) (*OperationScope, error) {
	scope := &OperationScope{Version: 1}
	for _, key := range []string{"profile", "image_profile"} {
		if raw, ok := fields[key]; ok {
			alias, ok := raw.(string)
			if !ok || !aliasPattern.MatchString(alias) {
				return nil, Invalid("invalid profile alias")
			}
			scope.Profiles = append(scope.Profiles, alias)
		}
	}
	if operation == "aks_fleet_member_add" {
		alias, ok := fields["cluster"].(string)
		if !ok || !aliasPattern.MatchString(alias) {
			return nil, Invalid("member cluster alias is required")
		}
		scope.Clusters = []string{alias}
	}
	if Operations[operation].Toolset == "kubernetes" {
		t, err := r.Target(target)
		if err != nil {
			return nil, err
		}
		ks := &KubernetesOperationScope{}
		kind, _ := fields["kind"].(string)
		if operation == "k8s_resource_create" {
			profile, _ := fields["profile"].(string)
			kind = strings.TrimPrefix(r.settings.Profiles[profile].Kind, "kubernetes/")
		}
		if operation == "k8s_node_cordon" || operation == "k8s_node_uncordon" {
			ks.ClusterScoped = true
		} else if strings.EqualFold(kind, "namespace") {
			ks.ClusterScoped = true
			ns, _ := fields["name"].(string)
			ks.Namespaces = []string{ns}
		} else {
			ns, _ := fields["namespace"].(string)
			if ns == "" {
				ns = t.DefaultNamespace
			}
			ks.Namespaces = []string{ns}
		}
		scope.Kubernetes = ks
	}
	slices.Sort(scope.Profiles)
	scope.Profiles = slices.Compact(scope.Profiles)
	if _, err := r.scopedBinding(operation, target, scope); err != nil {
		return nil, err
	}
	return scope, nil
}

func (r *Runtime) scopedBinding(operation, target string, scope *OperationScope) (string, error) {
	if scope == nil {
		return r.operationBinding(), nil
	} // pre-migration ledger
	if !validOperationScope(scope) {
		return "", Error("scope_denied", "invalid operation configuration binding")
	}
	spec, ok := Operations[operation]
	if !ok {
		return "", Error("scope_denied", "operation is outside the reviewed catalog")
	}
	cfg := Settings{Clusters: map[string]ClusterTarget{}, Fleets: map[string]FleetTarget{}, Profiles: map[string]Profile{}}
	addCluster := func(alias string, azureOnly bool) error {
		t, err := r.Target(alias)
		if err != nil {
			return err
		}
		if azureOnly {
			cfg.Clusters[alias] = ClusterTarget{ResourceID: t.ResourceID}
			return nil
		}
		t.AccessLevel = ""
		t.KubernetesConnection = t.KubernetesMode()
		if t.KubernetesConnection == "kubeconfig" {
			cfg.Kubeconfig = r.settings.Kubeconfig
			if cfg.Kubeconfig == "" && strings.HasPrefix(r.settings.sourcePath, "startup:") {
				cfg.Kubeconfig = r.settings.sourcePath
			}
			t.ResourceID = ""
		} else {
			t.KubeContext = ""
		}
		if ks := scope.Kubernetes; ks != nil {
			if spec.Toolset != "kubernetes" || (ks.ClusterScoped && !t.AllowClusterScoped) {
				return Error("scope_denied", "operation cluster scope is no longer authorized")
			}
			for _, ns := range ks.Namespaces {
				if !t.AllowsNamespace(ns) {
					return Error("scope_denied", "operation namespace is no longer authorized")
				}
			}
			t.Namespaces = ks.Namespaces
			t.NamespacePatterns = nil
			t.AllowAllNamespaces = false
			t.DefaultNamespace = ""
			t.AllowClusterScoped = ks.ClusterScoped
		}
		t.Namespaces = slices.Clone(t.Namespaces)
		slices.Sort(t.Namespaces)
		t.Namespaces = slices.Compact(t.Namespaces)
		t.NamespacePatterns = slices.Clone(t.NamespacePatterns)
		slices.Sort(t.NamespacePatterns)
		t.NamespacePatterns = slices.Compact(t.NamespacePatterns)
		if spec.Toolset != "gadget" {
			t.Gadget = nil
		}
		cfg.Clusters[alias] = t
		return nil
	}
	if spec.Toolset == "fleet" {
		t, err := r.Fleet(target)
		if err != nil {
			return "", err
		}
		if operation == "aks_fleet_placement_create" || operation == "aks_fleet_placement_delete" {
			cfg.Fleets[target] = FleetTarget{KubeContext: t.KubeContext, AllowClusterScoped: t.AllowClusterScoped}
			cfg.Kubeconfig = r.settings.Kubeconfig
		} else {
			cfg.Fleets[target] = FleetTarget{ResourceID: t.ResourceID}
		}
	} else if operation == "gadget_deploy" || operation == "gadget_undeploy" {
		t, err := r.Target(target)
		if err != nil {
			return "", err
		}
		cfg.Clusters[target] = ClusterTarget{ResourceID: t.ResourceID, Gadget: t.Gadget}
	} else if err := addCluster(target, spec.Toolset == "aks"); err != nil {
		return "", err
	}
	for _, alias := range scope.Clusters {
		if err := addCluster(alias, true); err != nil {
			return "", err
		}
	}
	for _, alias := range scope.Profiles {
		p, ok := r.settings.Profiles[alias]
		if !ok || !slices.Contains(p.Targets, target) {
			return "", Error("scope_denied", "operation profile is no longer bound to this target")
		}
		// Descriptions and other target grants do not affect this operation's template.
		p.Description = ""
		p.Targets = []string{target}
		cfg.Profiles[alias] = p
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func validOperationScope(s *OperationScope) bool {
	if s == nil {
		return true
	}
	if s.Version != 1 || len(s.Profiles) > 1024 || len(s.Clusters) > 1024 {
		return false
	}
	if ks := s.Kubernetes; ks != nil {
		if len(ks.Namespaces) > 1024 {
			return false
		}
		for i, ns := range ks.Namespaces {
			if !namespacePattern.MatchString(ns) || (i > 0 && ks.Namespaces[i-1] >= ns) {
				return false
			}
		}
	}
	for _, aliases := range [][]string{s.Profiles, s.Clusters} {
		for i, alias := range aliases {
			if !aliasPattern.MatchString(alias) || (i > 0 && aliases[i-1] >= alias) {
				return false
			}
		}
	}
	return true
}

func (r *Runtime) recordMatches(record OperationRecord) bool {
	binding, err := r.scopedBinding(record.Operation, record.Target, record.Scope)
	return err == nil && binding == record.Binding
}

// Old ledgers did not record which profile or secondary cluster a request used.
// Preserve all existing candidates conservatively; future additions are unrelated.
func (r *Runtime) migrateOperationBindings(store *OperationStore) error {
	legacy := r.operationBinding()
	return store.transaction(func(records map[string]OperationRecord) error {
		changed := false
		for id, record := range records {
			if record.Scope != nil || record.Binding != legacy {
				continue
			}
			spec, ok := Operations[record.Operation]
			if !ok {
				continue
			}
			scope := &OperationScope{Version: 1}
			for alias, p := range r.settings.Profiles {
				if slices.Contains(p.Targets, record.Target) && (spec.Toolset == "fleet") == (len(p.Kind) >= 6 && p.Kind[:6] == "fleet/") {
					scope.Profiles = append(scope.Profiles, alias)
				}
			}
			if record.Operation == "aks_fleet_member_add" {
				for alias := range r.settings.Clusters {
					scope.Clusters = append(scope.Clusters, alias)
				}
			}
			if spec.Toolset == "kubernetes" {
				t, err := r.Target(record.Target)
				if err != nil {
					return err
				}
				ns := slices.Clone(t.Namespaces)
				slices.Sort(ns)
				scope.Kubernetes = &KubernetesOperationScope{Namespaces: slices.Compact(ns), ClusterScoped: t.AllowClusterScoped}
			}
			slices.Sort(scope.Profiles)
			slices.Sort(scope.Clusters)
			binding, err := r.scopedBinding(record.Operation, record.Target, scope)
			if err != nil {
				return err
			}
			record.Scope, record.Binding = scope, binding
			records[id] = record
			changed = true
		}
		if changed {
			return store.writeRecords(records)
		}
		return nil
	})
}
