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
