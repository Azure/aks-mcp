package core

import "testing"

func TestKubernetesConnectionModes(t *testing.T) {
	for _, tc := range []struct {
		mode, context, want string
		invalid             bool
	}{
		{"", "", "aks", false}, {"", "local", "kubeconfig", false},
		{"aks", "", "aks", false}, {"disabled", "", "disabled", false},
		{"kubeconfig", "local", "kubeconfig", false}, {"aks", "local", "", true},
		{"kubeconfig", "", "", true}, {"unknown", "", "", true},
	} {
		t.Run(tc.mode+"/"+tc.context, func(t *testing.T) {
			cfg := Settings{Clusters: map[string]ClusterTarget{"c": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", KubernetesConnection: tc.mode, KubeContext: tc.context}}}
			err := cfg.Normalize()
			if (err != nil) != tc.invalid {
				t.Fatal("unexpected validation result", err)
			}
			if !tc.invalid && cfg.Clusters["c"].KubernetesMode() != tc.want {
				t.Fatal("wrong connection mode")
			}
			if cfg.Clusters["c"].KubernetesConnection != tc.mode {
				t.Fatal("default changed persisted configuration binding")
			}
		})
	}
}

func TestLocalTargetResourceBinding(t *testing.T) {
	const id = "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c"
	for _, tc := range []struct {
		name, mode, context, resourceID string
		invalid                         bool
	}{
		{name: "implicit local", context: "local"},
		{name: "explicit local", mode: "kubeconfig", context: "local"},
		{name: "local with Azure binding", context: "local", resourceID: id},
		{name: "default needs Azure", invalid: true},
		{name: "aks needs Azure", mode: "aks", invalid: true},
		{name: "disabled needs Azure", mode: "disabled", invalid: true},
		{name: "explicit context required", mode: "kubeconfig", invalid: true},
		{name: "invalid binding still rejected", context: "local", resourceID: "invalid", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Settings{Clusters: map[string]ClusterTarget{"local": {
				KubernetesConnection: tc.mode, KubeContext: tc.context, ResourceID: tc.resourceID,
				SubscriptionID: "stale", ResourceGroup: "stale", Name: "stale",
			}}}
			err := cfg.Normalize()
			if (err != nil) != tc.invalid {
				t.Fatalf("unexpected validation result: %v", err)
			}
			if tc.invalid {
				return
			}
			target := cfg.Clusters["local"]
			if tc.resourceID == "" {
				if target.SubscriptionID != "" || target.ResourceGroup != "" || target.Name != "" {
					t.Fatal("local target retained stale Azure metadata")
				}
			} else if target.SubscriptionID != "s" || target.ResourceGroup != "g" || target.Name != "c" {
				t.Fatal("Azure binding was not derived from resource ID")
			}
		})
	}
}

func TestLocalTargetProfileCapabilities(t *testing.T) {
	for _, kind := range []string{"aks/cluster", "aks/nodepool", "kubernetes/Deployment", "image"} {
		t.Run(kind, func(t *testing.T) {
			cfg := Settings{
				Clusters: map[string]ClusterTarget{"local": {KubeContext: "local"}},
				Profiles: map[string]Profile{"p": {Kind: kind, Targets: []string{"local"}, Spec: []byte(`{"image":"example.invalid/app:v1"}`)}},
			}
			err := cfg.Normalize()
			wantError := kind == "aks/cluster" || kind == "aks/nodepool"
			if (err != nil) != wantError {
				t.Fatalf("unexpected profile validation result: %v", err)
			}
		})
	}
}
