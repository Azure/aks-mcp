package core

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Profile is trusted startup configuration, never a tool-supplied manifest.
type Profile struct {
	Description string          `json:"description,omitempty"`
	Kind        string          `json:"kind"`
	Targets     []string        `json:"targets"`
	Spec        json.RawMessage `json:"spec"`
	MinReplicas *int            `json:"min_replicas,omitempty"`
	MaxReplicas *int            `json:"max_replicas,omitempty"`
}

type ProfileSummary struct {
	Description string `json:"description,omitempty"`
	Alias       string `json:"alias"`
	Kind        string `json:"kind"`
	MinReplicas *int   `json:"min_replicas,omitempty"`
	MaxReplicas *int   `json:"max_replicas,omitempty"`
}

func accessRank(level string) int {
	switch level {
	case "readonly":
		return 0
	case "readwrite":
		return 1
	case "admin":
		return 2
	}
	return -1
}

func (c Settings) validateProfiles() error {
	allowed := []string{"image", "aks/cluster", "aks/nodepool", "fleet/fleet", "fleet/update_strategy", "fleet/update_run", "fleet/placement", "kubernetes/Deployment", "kubernetes/StatefulSet", "kubernetes/DaemonSet", "kubernetes/Job", "kubernetes/CronJob", "kubernetes/Service", "kubernetes/Ingress", "kubernetes/PersistentVolumeClaim", "kubernetes/Namespace"}
	for alias, p := range c.Profiles {
		if len(p.Description) > 512 || strings.ContainsAny(p.Description, "\r\n\x00") {
			return fmt.Errorf("profile %q description must be a single line of at most 512 bytes", alias)
		}
		if !aliasPattern.MatchString(alias) || !slices.Contains(allowed, p.Kind) || len(p.Targets) == 0 || len(p.Spec) > 128<<10 {
			return fmt.Errorf("invalid profile %q", alias)
		}
		var spec map[string]json.RawMessage
		if err := json.Unmarshal(p.Spec, &spec); err != nil || spec == nil {
			return fmt.Errorf("profile %q spec must be an object", alias)
		}
		if p.Kind == "image" {
			var image string
			if len(spec) != 1 || json.Unmarshal(spec["image"], &image) != nil || image == "" || len(image) > 2048 || strings.ContainsAny(image, " \t\r\n\x00") {
				return fmt.Errorf("invalid image profile %q", alias)
			}
		}
		if (p.MinReplicas != nil && (*p.MinReplicas < 0 || *p.MinReplicas > 10000)) || (p.MaxReplicas != nil && (*p.MaxReplicas < 0 || *p.MaxReplicas > 10000)) || (p.MinReplicas != nil && p.MaxReplicas != nil && *p.MinReplicas > *p.MaxReplicas) {
			return fmt.Errorf("invalid replica limits for profile %q", alias)
		}
		for _, target := range p.Targets {
			if strings.HasPrefix(p.Kind, "fleet/") {
				if _, ok := c.Fleets[target]; !ok {
					return fmt.Errorf("profile %q references unknown fleet", alias)
				}
			} else if t, ok := c.Clusters[target]; !ok {
				return fmt.Errorf("profile %q references unknown cluster", alias)
			} else if strings.HasPrefix(p.Kind, "aks/") && t.ResourceID == "" {
				return fmt.Errorf("profile %q requires an Azure resource binding for cluster %q", alias, target)
			}
		}
	}
	return nil
}

func (r *Runtime) Authorize(operation, target string) error {
	op, ok := Operations[operation]
	if !ok {
		return Error("scope_denied", "operation is not in the reviewed catalog")
	}
	if !r.Enabled(op.Toolset) {
		return Error("scope_denied", "toolset is disabled")
	}
	level := accessRank(r.settings.AccessLevel)
	if target != "" {
		var configured string
		if op.Toolset == "fleet" {
			t, e := r.Fleet(target)
			if e != nil {
				return e
			}
			configured = t.AccessLevel
		} else {
			t, e := r.Target(target)
			if e != nil {
				return e
			}
			configured = t.AccessLevel
		}
		if configured != "" {
			level = min(level, accessRank(configured))
		}
	} else if op.Access != "readonly" {
		return Invalid("target alias is required")
	}
	if level < accessRank(op.Access) {
		return Error("scope_denied", "operation exceeds the configured access level")
	}
	return nil
}

func (r *Runtime) Profile(alias, kind, target string) (Profile, error) {
	p, ok := r.settings.Profiles[alias]
	if !ok || (p.Kind != kind && (kind != "kubernetes/*" || !strings.HasPrefix(p.Kind, "kubernetes/"))) || !slices.Contains(p.Targets, target) {
		return Profile{}, Error("scope_denied", "profile is not permitted for this operation and target")
	}
	p.Targets = slices.Clone(p.Targets)
	p.Spec = slices.Clone(p.Spec)
	if p.MinReplicas != nil {
		p.MinReplicas = ptr(*p.MinReplicas)
	}
	if p.MaxReplicas != nil {
		p.MaxReplicas = ptr(*p.MaxReplicas)
	}
	return p, nil
}

func (r *Runtime) ProfileSummaries(target string, fleet bool) []ProfileSummary {
	out := []ProfileSummary{}
	for alias, p := range r.settings.Profiles {
		if slices.Contains(p.Targets, target) && strings.HasPrefix(p.Kind, "fleet/") == fleet {
			out = append(out, ProfileSummary{Alias: alias, Kind: p.Kind, Description: p.Description, MinReplicas: p.MinReplicas, MaxReplicas: p.MaxReplicas})
		}
	}
	slices.SortFunc(out, func(a, b ProfileSummary) int { return strings.Compare(a.Alias, b.Alias) })
	// Do not expose pointers into immutable configuration.
	for i := range out {
		if out[i].MinReplicas != nil {
			out[i].MinReplicas = ptr(*out[i].MinReplicas)
		}
		if out[i].MaxReplicas != nil {
			out[i].MaxReplicas = ptr(*out[i].MaxReplicas)
		}
	}
	return out
}

// EffectiveAccessLevel reports configured permission, not Azure or Kubernetes RBAC.
func (r *Runtime) EffectiveAccessLevel(target string, fleet bool) string {
	level := r.settings.AccessLevel
	ceiling := r.settings.Clusters[target].AccessLevel
	if fleet {
		ceiling = r.settings.Fleets[target].AccessLevel
	}
	if ceiling != "" && accessRank(ceiling) < accessRank(level) {
		return ceiling
	}
	return level
}

// RequireTargetAccess adds a stricter permission for a capability inside an action.
func (r *Runtime) RequireTargetAccess(target, minimum string) error {
	t, err := r.Target(target)
	if err != nil {
		return err
	}
	level := accessRank(r.settings.AccessLevel)
	if t.AccessLevel != "" {
		level = min(level, accessRank(t.AccessLevel))
	}
	if accessRank(minimum) < 0 || level < accessRank(minimum) {
		return Error("scope_denied", "capability exceeds the configured access level")
	}
	return nil
}
