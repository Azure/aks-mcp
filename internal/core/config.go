// Package core defines immutable targets and the shared diagnostic contract.
package core

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
)

// GadgetSettings explicitly authorizes bounded eBPF observation for one target.
type GadgetSettings struct {
	RuntimeNamespace     string `json:"runtime_namespace,omitempty"`
	ImageVersion         string `json:"image_version,omitempty"`
	AllowNodeObservation bool   `json:"allow_node_observation,omitempty"`
}

type ClusterTarget struct {
	Gadget               *GadgetSettings `json:"gadget,omitempty"`
	AccessLevel          string          `json:"access_level,omitempty"`
	ResourceID           string          `json:"resource_id,omitempty"`
	KubeContext          string          `json:"kube_context,omitempty"`
	KubernetesConnection string          `json:"kubernetes_connection,omitempty"`
	Namespaces           []string        `json:"namespaces,omitempty"`
	NamespacePatterns    []string        `json:"namespace_patterns,omitempty"`
	AllowAllNamespaces   bool            `json:"allow_all_namespaces,omitempty"`
	DefaultNamespace     string          `json:"default_namespace,omitempty"`
	AllowClusterScoped   bool            `json:"allow_cluster_scoped,omitempty"`
	SubscriptionID       string          `json:"-"`
	ResourceGroup        string          `json:"-"`
	Name                 string          `json:"-"`
}

// KubernetesMode preserves explicit local contexts and otherwise connects to the
// configured AKS resource using the server's Azure identity. Defaults are derived
// instead of persisted so existing operation-ledger configuration hashes remain stable.
func (t ClusterTarget) KubernetesMode() string {
	if t.KubernetesConnection != "" {
		return t.KubernetesConnection
	}
	if t.KubeContext != "" {
		return "kubeconfig"
	}
	return "aks"
}

// RequireAzureBinding distinguishes local Kubernetes targets from AKS resources
// before any Azure authentication or provider request can take place.
func (t ClusterTarget) RequireAzureBinding() error {
	if t.ResourceID == "" {
		return Error("capability_unavailable", "target has no Azure resource binding; configure resource_id to use this operation")
	}
	return nil
}

type FleetTarget struct {
	AccessLevel        string `json:"access_level,omitempty"`
	ResourceID         string `json:"resource_id"`
	KubeContext        string `json:"kube_context,omitempty"`
	AllowClusterScoped bool   `json:"allow_cluster_scoped,omitempty"`
	SubscriptionID     string `json:"-"`
	ResourceGroup      string `json:"-"`
	Name               string `json:"-"`
}
type ApplicationTarget struct {
	ResourceID string   `json:"resource_id"`
	Cluster    string   `json:"cluster"`
	Roles      []string `json:"roles"`
}
type Settings struct {
	// sourcePath is an operator-owned identity, never a tool argument or JSON field.
	sourcePath     string
	AccessLevel    string                       `json:"access_level,omitempty"`
	StateDir       string                       `json:"state_dir,omitempty"`
	Profiles       map[string]Profile           `json:"profiles,omitempty"`
	Toolsets       []string                     `json:"enabled_components,omitempty"`
	Kubeconfig     string                       `json:"kubeconfig,omitempty"`
	Subscriptions  map[string]string            `json:"subscriptions,omitempty"`
	Clusters       map[string]ClusterTarget     `json:"clusters,omitempty"`
	Fleets         map[string]FleetTarget       `json:"fleets,omitempty"`
	Applications   map[string]ApplicationTarget `json:"applications,omitempty"`
	TimeoutSeconds int                          `json:"timeout_seconds,omitempty"`
}

var aliasPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)

func LoadSettings(path string) (Settings, error) {
	return LoadSettingsWithOverrides(path, nil)
}

// LoadSettingsWithOverrides applies trusted startup options before defaults and
// validation. Tool requests never participate in configuration construction.
func LoadSettingsWithOverrides(path string, override func(*Settings) error) (Settings, error) {
	var c Settings
	if path != "" {
		resolved, e := filepath.Abs(path)
		if e != nil {
			return c, e
		}
		if canonical, err := filepath.EvalSymlinks(resolved); err == nil {
			resolved = canonical
		}
		c.sourcePath = resolved
		f, e := os.Open(path) // #nosec G304 -- the configuration path is an explicit server startup setting.
		if e != nil {
			return c, e
		}
		defer func() { _ = f.Close() }()
		d := json.NewDecoder(io.LimitReader(f, 1<<20))
		d.DisallowUnknownFields()
		if e = d.Decode(&c); e != nil {
			return c, fmt.Errorf("invalid configuration: %w", e)
		}
		var extra any
		if e = d.Decode(&extra); e != io.EOF {
			return c, fmt.Errorf("configuration must contain one JSON object")
		}
	}
	if override != nil {
		if err := override(&c); err != nil {
			return c, err
		}
	}
	return c, c.Normalize()
}

// SetStartupIdentity anchors implicit startup state independently of target and
// permission changes. The caller supplies trusted local configuration paths.
func (c *Settings) SetStartupIdentity(identity string) {
	c.sourcePath = "startup:" + identity
}

func AllComponents() []string {
	return []string{"aks", "kubernetes", "monitor", "advisor", "detectors", "fleet", "gadget"}
}

func (c *Settings) Normalize() error {
	if c.AccessLevel == "" {
		c.AccessLevel = "readonly"
	}
	if accessRank(c.AccessLevel) < 0 {
		return fmt.Errorf("access_level must be readonly, readwrite, or admin")
	}
	if len(c.Toolsets) == 0 {
		c.Toolsets = AllComponents()
	}
	for _, s := range c.Toolsets {
		if !slices.Contains(AllComponents(), s) {
			return fmt.Errorf("unknown component %q; valid values: %s", s, strings.Join(AllComponents(), ","))
		}
	}
	if c.TimeoutSeconds == 0 {
		c.TimeoutSeconds = 600
	}
	if c.TimeoutSeconds < 1 || int64(c.TimeoutSeconds) > int64((1<<63-1)/time.Second) {
		return fmt.Errorf("timeout_seconds must be positive and fit a time.Duration")
	}
	for a, id := range c.Subscriptions {
		if !aliasPattern.MatchString(a) || id == "" || strings.ContainsAny(id, "/\\?# \t\r\n") {
			return fmt.Errorf("invalid subscription binding %q", a)
		}
	}
	for a, t := range c.Clusters {
		if t.Gadget != nil {
			g := *t.Gadget
			if g.RuntimeNamespace == "" {
				g.RuntimeNamespace = "gadget"
			}
			if g.ImageVersion == "" {
				g.ImageVersion = "v0.56.2"
			}
			if !namespacePattern.MatchString(g.RuntimeNamespace) || !gadgetVersionPattern.MatchString(g.ImageVersion) {
				return fmt.Errorf("invalid gadget settings for cluster %q", a)
			}
			if g.AllowNodeObservation && !t.AllowClusterScoped {
				return fmt.Errorf("node observation requires allow_cluster_scoped for cluster %q", a)
			}
			t.Gadget = &g
		}
		switch t.KubernetesMode() {
		case "aks":
			if t.KubeContext != "" {
				return fmt.Errorf("cluster %q cannot combine aks connection and kube_context", a)
			}
		case "kubeconfig":
			if t.KubeContext == "" {
				return fmt.Errorf("cluster %q needs kube_context for kubeconfig connection", a)
			}
		case "disabled":
		default:
			return fmt.Errorf("invalid kubernetes_connection for cluster %q", a)
		}
		if t.AccessLevel != "" && accessRank(t.AccessLevel) < 0 {
			return fmt.Errorf("invalid access_level for cluster %q", a)
		}
		if !aliasPattern.MatchString(a) {
			return fmt.Errorf("invalid cluster alias %q", a)
		}
		if t.ResourceID == "" {
			if t.KubernetesMode() != "kubeconfig" {
				return fmt.Errorf("cluster %q requires resource_id unless it uses an explicit kubeconfig context", a)
			}
			t.SubscriptionID, t.ResourceGroup, t.Name = "", "", ""
		} else {
			id, e := parseID(t.ResourceID, "Microsoft.ContainerService/managedClusters")
			if e != nil {
				return fmt.Errorf("cluster %s: %w", a, e)
			}
			t.SubscriptionID = id.SubscriptionID
			t.ResourceGroup = id.ResourceGroupName
			t.Name = id.Name
		}
		if t.DefaultNamespace == "" {
			t.DefaultNamespace = "default"
		}
		if t.AllowAllNamespaces && (len(t.Namespaces) != 0 || len(t.NamespacePatterns) != 0) {
			return fmt.Errorf("cluster %q cannot combine allow_all_namespaces with namespace restrictions", a)
		}
		for _, pattern := range t.NamespacePatterns {
			if _, e := regexp.Compile("^(?:" + pattern + ")$"); e != nil {
				return fmt.Errorf("invalid namespace pattern in cluster %q: %w", a, e)
			}
		}
		slices.Sort(t.NamespacePatterns)
		t.NamespacePatterns = slices.Compact(t.NamespacePatterns)
		if !t.AllowAllNamespaces && len(t.Namespaces) == 0 && len(t.NamespacePatterns) == 0 {
			t.Namespaces = []string{t.DefaultNamespace}
		}
		if !namespacePattern.MatchString(t.DefaultNamespace) {
			return fmt.Errorf("invalid default namespace in cluster %q", a)
		}
		for _, n := range t.Namespaces {
			if !namespacePattern.MatchString(n) {
				return fmt.Errorf("invalid namespace in cluster %q", a)
			}
		}
		if !t.AllowAllNamespaces && len(t.NamespacePatterns) == 0 && !slices.Contains(t.Namespaces, t.DefaultNamespace) {
			return fmt.Errorf("default namespace outside allowed scope for %q", a)
		}
		c.Clusters[a] = t
	}
	for a, t := range c.Fleets {
		if t.AccessLevel != "" && accessRank(t.AccessLevel) < 0 {
			return fmt.Errorf("invalid access_level for fleet %q", a)
		}
		if !aliasPattern.MatchString(a) {
			return fmt.Errorf("invalid fleet alias %q", a)
		}
		id, e := parseID(t.ResourceID, "Microsoft.ContainerService/fleets")
		if e != nil {
			return fmt.Errorf("fleet %s: %w", a, e)
		}
		t.SubscriptionID = id.SubscriptionID
		t.ResourceGroup = id.ResourceGroupName
		t.Name = id.Name
		c.Fleets[a] = t
	}
	for a, t := range c.Applications {
		if !aliasPattern.MatchString(a) {
			return fmt.Errorf("invalid application alias %q", a)
		}
		if _, ok := c.Clusters[t.Cluster]; !ok {
			return fmt.Errorf("application %s references unknown cluster", a)
		}
		if _, e := parseID(t.ResourceID, "Microsoft.Insights/components"); e != nil {
			return fmt.Errorf("application %s: %w", a, e)
		}
		for _, role := range t.Roles {
			if role == "" || len(role) > 256 || strings.ContainsAny(role, "\r\n\x00") {
				return fmt.Errorf("invalid application role for %s", a)
			}
		}
		if len(t.Roles) == 0 || len(t.Roles) > 16 {
			return fmt.Errorf("application %s needs 1..16 permitted roles", a)
		}
	}
	return c.validateProfiles()
}

// AllowsNamespace reports whether name is a valid concrete namespace authorized
// by this target. Namespace wildcards and malformed names are never accepted.
func (t ClusterTarget) AllowsNamespace(name string) bool {
	if !namespacePattern.MatchString(name) {
		return false
	}
	if t.AllowAllNamespaces || slices.Contains(t.Namespaces, name) {
		return true
	}
	for _, pattern := range t.NamespacePatterns {
		matched, err := regexp.MatchString("^(?:"+pattern+")$", name)
		if err == nil && matched {
			return true
		}
	}
	return false
}
func parseID(s, want string) (*arm.ResourceID, error) {
	if strings.ContainsAny(s, "?#\\\r\n") || strings.Contains(s, "..") || strings.Contains(s, "%") {
		return nil, fmt.Errorf("invalid resource ID")
	}
	id, e := arm.ParseResourceID(s)
	if e != nil || id == nil {
		return nil, fmt.Errorf("invalid resource ID")
	}
	if !strings.EqualFold(id.ResourceType.String(), want) || id.SubscriptionID == "" || id.ResourceGroupName == "" || len(strings.Split(strings.Trim(s, "/"), "/")) != 8 {
		return nil, fmt.Errorf("expected %s resource ID", want)
	}
	return id, nil
}

var namespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

var gadgetVersionPattern = regexp.MustCompile(`^v[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
