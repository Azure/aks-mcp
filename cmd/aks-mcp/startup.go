package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"k8s.io/client-go/tools/clientcmd"
)

type startupOptions struct {
	path, components, namespaces, resourceID, level string
	timeout                                         int
	explicit                                        map[string]bool
}

func commaValues(raw string) []string {
	var values []string
	for _, value := range strings.Split(raw, ",") {
		if value = strings.TrimSpace(value); value != "" && !slices.Contains(values, value) {
			values = append(values, value)
		}
	}
	return values
}

func loadStartupSettings(opts startupOptions) (core.Settings, error) {
	return core.LoadSettingsWithOverrides(opts.path, func(cfg *core.Settings) error {
		if opts.explicit["access-level"] {
			cfg.AccessLevel = opts.level
		}
		if opts.explicit["timeout"] {
			if opts.timeout < 1 || int64(opts.timeout) > int64((1<<63-1)/time.Second) {
				return fmt.Errorf("timeout must be positive and fit a time.Duration")
			}
			cfg.TimeoutSeconds = opts.timeout
		}
		if opts.explicit["enabled-components"] {
			cfg.Toolsets = commaValues(strings.ToLower(opts.components))
		}
		if len(cfg.Toolsets) == 0 {
			cfg.Toolsets = core.AllComponents()
		}
		for _, component := range cfg.Toolsets {
			if !slices.Contains(core.AllComponents(), component) {
				return fmt.Errorf("invalid enabled component %q; valid values: %s", component, strings.Join(core.AllComponents(), ","))
			}
		}
		selection, err := namespaceSelection(opts.namespaces)
		if err != nil {
			return err
		}
		if opts.path == "" {
			return bootstrapTargets(cfg, opts.resourceID, selection)
		}
		// Explicit target configuration is authoritative. Ambient state never adds
		// a target, and a global namespace filter can only narrow its grants.
		if opts.explicit["allow-namespaces"] && !selection.AllowAllNamespaces {
			for alias, target := range cfg.Clusters {
				target, err = restrictNamespaces(target, selection)
				if err != nil {
					return fmt.Errorf("cluster %s: %w", alias, err)
				}
				cfg.Clusters[alias] = target
			}
		}
		if opts.resourceID != "" {
			for _, target := range cfg.Clusters {
				if strings.EqualFold(strings.TrimRight(target.ResourceID, "/"), strings.TrimRight(opts.resourceID, "/")) {
					return nil
				}
			}
			return fmt.Errorf("default-aks-resource-id must match a configured cluster when --config is used")
		}
		return nil
	})
}

func namespaceSelection(raw string) (core.ClusterTarget, error) {
	selection := core.ClusterTarget{}
	for _, value := range commaValues(raw) {
		if strings.ContainsAny(value, ".*+?[](){}|^$\\") {
			if _, err := regexp.Compile("^(?:" + value + ")$"); err != nil {
				return selection, fmt.Errorf("invalid allow-namespaces pattern")
			}
			selection.NamespacePatterns = append(selection.NamespacePatterns, value)
		} else {
			if !((core.ClusterTarget{AllowAllNamespaces: true}).AllowsNamespace(value)) {
				return selection, fmt.Errorf("invalid allow-namespaces namespace")
			}
			selection.Namespaces = append(selection.Namespaces, value)
		}
	}
	selection.AllowAllNamespaces = len(selection.Namespaces)+len(selection.NamespacePatterns) == 0
	return selection, nil
}

func chooseDefaultNamespace(target *core.ClusterTarget) {
	if target.DefaultNamespace == "" {
		target.DefaultNamespace = "default"
	}
	if !target.AllowsNamespace(target.DefaultNamespace) && len(target.Namespaces) > 0 {
		target.DefaultNamespace = target.Namespaces[0]
	}
}

func restrictNamespaces(target, selection core.ClusterTarget) (core.ClusterTarget, error) {
	if target.DefaultNamespace == "" {
		target.DefaultNamespace = "default"
	}
	if !target.AllowAllNamespaces && len(target.Namespaces)+len(target.NamespacePatterns) == 0 {
		target.Namespaces = []string{target.DefaultNamespace}
	}
	var allowed []string
	switch {
	case target.AllowAllNamespaces:
		target.Namespaces = slices.Clone(selection.Namespaces)
		target.NamespacePatterns = slices.Clone(selection.NamespacePatterns)
	case len(selection.NamespacePatterns) == 0:
		for _, ns := range selection.Namespaces {
			if target.AllowsNamespace(ns) {
				allowed = append(allowed, ns)
			}
		}
		target.Namespaces, target.NamespacePatterns = allowed, nil
	case len(target.NamespacePatterns) == 0:
		for _, ns := range target.Namespaces {
			if selection.AllowsNamespace(ns) {
				allowed = append(allowed, ns)
			}
		}
		target.Namespaces = allowed
	default:
		return target, fmt.Errorf("combine namespace patterns in the configuration instead of overlaying another pattern filter")
	}
	target.AllowAllNamespaces = false
	if len(target.Namespaces)+len(target.NamespacePatterns) == 0 {
		return target, fmt.Errorf("allow-namespaces has no overlap with configured scope")
	}
	chooseDefaultNamespace(&target)
	return target, nil
}

func bootstrapTargets(cfg *core.Settings, resourceID string, selection core.ClusterTarget) error {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	paths := []string{}
	for _, path := range rules.GetLoadingPrecedence() {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return fmt.Errorf("cannot resolve kubeconfig source")
		}
		if !slices.Contains(paths, absolute) {
			paths = append(paths, absolute)
		}
	}
	identity, _ := json.Marshal(paths)
	cfg.SetStartupIdentity(string(identity))
	cfg.Clusters = map[string]core.ClusterTarget{}
	selection.AllowClusterScoped = true
	if slices.Contains(cfg.Toolsets, "gadget") {
		selection.Gadget = &core.GadgetSettings{}
	}
	if slices.Contains(cfg.Toolsets, "kubernetes") || slices.Contains(cfg.Toolsets, "gadget") {
		// Loading local kubeconfig data does not execute credential plugins or
		// contact a provider. The selected context is pinned for this process.
		raw, err := rules.Load()
		if err != nil {
			return fmt.Errorf("cannot load local kubeconfig; correct KUBECONFIG or use --config")
		}
		if raw.CurrentContext != "" {
			context := raw.Contexts[raw.CurrentContext]
			if context == nil || raw.Clusters[context.Cluster] == nil {
				return fmt.Errorf("current kubeconfig context is incomplete")
			}
			target := selection
			target.KubeContext = raw.CurrentContext
			target.KubernetesConnection = "kubeconfig"
			target.DefaultNamespace = context.Namespace
			chooseDefaultNamespace(&target)
			cfg.Clusters["default"] = target
		}
	}
	if resourceID == "" {
		resourceID = os.Getenv("AZURE_AKS_RESOURCE_ID")
	}
	if resourceID != "" {
		target := selection
		target.ResourceID = resourceID
		chooseDefaultNamespace(&target)
		// A stable, separate alias avoids rebinding local credentials to an
		// unrelated ARM resource and preserves history when a context is added.
		cfg.Clusters["aks"] = target
	}
	return nil
}
