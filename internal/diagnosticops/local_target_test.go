package diagnosticops

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type countingCredential struct {
	calls atomic.Int32
	allow bool
}

func (c *countingCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.calls.Add(1)
	if c.allow {
		return azcore.AccessToken{Token: "test", ExpiresOn: time.Now().Add(time.Hour)}, nil
	}
	return azcore.AccessToken{}, errors.New("unexpected token request")
}

func localDiagnosticRuntime(t *testing.T) *core.Runtime {
	t.Helper()
	rt, err := core.NewRuntime(core.Settings{Clusters: map[string]core.ClusterTarget{
		"local": {KubeContext: "local", KubernetesConnection: "kubeconfig", Namespaces: []string{"default"}, DefaultNamespace: "default"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func TestLocalTargetAzureDiagnosticsFailBeforeToken(t *testing.T) {
	rt := localDiagnosticRuntime(t)
	cred := &countingCredential{}
	calls := fakeAPI(t, func(*http.Request) any { t.Fatal("local diagnostic target made an HTTP request"); return nil })
	end := time.Now().UTC().Truncate(time.Second)
	r := core.TimeRange{StartTime: end.Add(-time.Hour).Format(time.RFC3339), EndTime: end.Format(time.RFC3339)}
	checks := []func() error{
		func() error {
			_, err := health(context.Background(), rt, cred, HealthInput{Cluster: "local", TimeRange: r})
			return err
		},
		func() error {
			_, err := diagnosticSettings(context.Background(), rt, cred, DiagnosticSettingsInput{Cluster: "local"})
			return err
		},
		func() error {
			_, err := controlPlane(context.Background(), rt, cred, ControlPlaneInput{Cluster: "local", Category: "kube-apiserver", TimeRange: r})
			return err
		},
		func() error { _, _, err := detectorCatalog(context.Background(), rt, cred, "local", ""); return err },
		func() error {
			_, err := advisor(context.Background(), rt, cred, AdvisorInput{Cluster: "local"})
			return err
		},
		func() error {
			_, err := metricNamespacesTyped(context.Background(), rt, cred, MetricDiscoveryInput{Cluster: "local"})
			return err
		},
	}
	for _, check := range checks {
		if err := check(); err == nil {
			t.Fatal("local target unexpectedly allowed Azure diagnostic operation")
		} else {
			var te *core.ToolError
			if !errors.As(err, &te) || te.Code != "capability_unavailable" {
				t.Fatalf("unexpected local target error: %v", err)
			}
		}
	}
	if got := cred.calls.Load(); got != 0 || *calls != 0 {
		t.Fatalf("local target reached Azure: tokens=%d http=%d", got, *calls)
	}
}

func TestLocalTargetTelemetryUsesApplicationBinding(t *testing.T) {
	rt, err := core.NewRuntime(core.Settings{
		Clusters:     map[string]core.ClusterTarget{"local": {KubeContext: "local", KubernetesConnection: "kubeconfig", Namespaces: []string{"default"}, DefaultNamespace: "default"}},
		Applications: map[string]core.ApplicationTarget{"app": {ResourceID: appID, Cluster: "local", Roles: []string{"web"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	calls := fakeAPI(t, func(r *http.Request) any {
		if r.URL.Host == "management.azure.com" {
			if r.URL.Path != appID {
				t.Fatalf("unexpected application path %s", r.URL.Path)
			}
			return wire(t, `{"properties":{"AppId":"application-id"}}`)
		}
		if r.URL.Host != "api.applicationinsights.io" || r.URL.Path != "/v1/apps/application-id/query" {
			t.Fatalf("unexpected telemetry endpoint %s", r.URL)
		}
		return map[string]any{"tables": []any{map[string]any{"name": "PrimaryResult", "columns": []any{}, "rows": []any{}}}}
	})
	cred := &countingCredential{allow: true}
	out, err := telemetry(core.WithBudget(context.Background(), "aks_app_telemetry_get"), rt, cred, ApplicationTelemetryInput{Cluster: "local", Application: "app", Template: TelemetryRequests})
	if err != nil {
		t.Fatal(err)
	}
	if out.Items == nil {
		t.Fatal("telemetry result items must be initialized")
	}
	if got := cred.calls.Load(); got != 2 {
		t.Fatalf("expected application ARM and query tokens, got %d", got)
	}
	if *calls != 2 {
		t.Fatalf("expected two application requests, got %d", *calls)
	}
}
