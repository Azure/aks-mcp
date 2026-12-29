package kubeops

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"k8s.io/client-go/rest"
)

func TestConnectionModesNeverFallback(t *testing.T) {
	for _, mode := range []string{"disabled", "kubeconfig"} {
		t.Run(mode, func(t *testing.T) {
			target := core.ClusterTarget{ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", KubernetesConnection: mode}
			if mode == "kubeconfig" {
				target.KubeContext = "missing"
			}
			rt, err := core.NewRuntime(core.Settings{Clusters: map[string]core.ClusterTarget{"c": target}})
			if err != nil {
				t.Fatal(err)
			}
			s := &service{rt: rt, clients: map[string]clients{"c": {err: core.Error("capability_unavailable", "missing local context")}}, resolve: func(context.Context, core.ClusterTarget) (*rest.Config, error) {
				t.Fatal("unexpected Azure fallback")
				return nil, nil
			}}
			if _, err = s.connection(context.Background(), "c"); err == nil {
				t.Fatal("unavailable connection succeeded")
			}
		})
	}
}

func TestKubernetesRedirectIsNotFollowed(t *testing.T) {
	forwarded := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded = true }))
	defer other.Close()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer api.Close()
	c, err := makeClients(&rest.Config{Host: api.URL}, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.typed.CoreV1().RESTClient().Get().AbsPath("/api/v1").DoRaw(core.WithBudget(context.Background(), "k8s_resource_get"))
	if forwarded {
		t.Fatal("Kubernetes redirect followed")
	}
}

func TestSafeConnectionErrorSurvivesHTTPWrapping(t *testing.T) {
	safe := core.Error("upstream_unauthorized", "AKS authentication failed")
	wrapped := &url.Error{Op: "Get", URL: "https://private-endpoint", Err: fmt.Errorf("transport: %w", safe)}
	if kubeError(wrapped) != safe {
		t.Fatal("safe error code lost")
	}
}
