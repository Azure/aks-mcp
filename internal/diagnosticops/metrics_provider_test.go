package diagnosticops

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type metricsCredential struct{}

func (metricsCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "test", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

type metricsHTTP struct {
	body  string
	calls atomic.Int32
	check func(*http.Request)
}

func (m *metricsHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	m.calls.Add(1)
	if m.check != nil {
		m.check(r)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(m.body)), Header: make(http.Header)}, nil
}
func metricRuntime(t *testing.T) *core.Runtime {
	t.Helper()
	s := core.Settings{Toolsets: []string{"monitor"}, Clusters: map[string]core.ClusterTarget{"c": {ResourceID: "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", Namespaces: []string{"default"}, DefaultNamespace: "default"}}}
	r, e := core.NewRuntime(s)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestMetricsTypedProjectsSeriesAndFilters(t *testing.T) {
	rt := metricRuntime(t)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	tr := &metricsHTTP{body: `{"value":[{"name":{"value":"cpu"},"timeseries":[{"metadatavalues":[{"name":{"value":"node"},"value":"n1"}],"data":[{"timeStamp":"2026-01-01T00:00:00Z","average":2.5}]}]}]}`}
	tr.check = func(r *http.Request) {
		q := r.URL.Query()
		if q.Get("aggregation") != "Average" || q.Get("interval") != "PT5M" || !strings.Contains(q.Get("$filter"), "zone") || r.URL.Host != "management.azure.com" || q.Get("metricnamespace") != "Microsoft.ContainerService/managedClusters" {
			t.Errorf("unexpected request %s", r.URL.String())
		}
	}
	http.DefaultTransport = tr
	i := MetricsInput{Cluster: "c", MetricNamespace: "Microsoft.ContainerService/managedClusters", MetricNames: []string{"cpu"}, Dimensions: []DimensionMatch{{Name: "zone", Values: []string{"1"}}}, TimeRange: core.TimeRange{StartTime: "2026-01-01T00:00:00Z", EndTime: "2026-01-01T01:00:00Z"}}
	ctx := core.WithBudget(context.Background(), "aks_metrics_get")
	out, e := metricsTyped(ctx, rt, metricsCredential{}, i)
	if e != nil {
		t.Fatal(e)
	}
	if len(out.Items) != 1 || out.Items[0].Metric != "cpu" || out.Items[0].Value != 2.5 || out.Items[0].Dimensions["node"] != "n1" || out.Items[0].ResourceID == "" {
		t.Fatalf("unexpected output %#v", out)
	}
}
func TestMetricInputRejectsBeforeHTTP(t *testing.T) {
	rt := metricRuntime(t)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	tr := &metricsHTTP{body: `{}`}
	http.DefaultTransport = tr
	i := MetricsInput{Cluster: "c", MetricNamespace: "x", MetricNames: nil}
	_, e := metricsTyped(core.WithBudget(context.Background(), "aks_metrics_get"), rt, metricsCredential{}, i)
	if e == nil || tr.calls.Load() != 0 {
		t.Fatalf("invalid input made %d requests: %v", tr.calls.Load(), e)
	}
}
func TestMetricNamespaceCursorDoesNotRefetch(t *testing.T) {
	rt := metricRuntime(t)
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	tr := &metricsHTTP{body: `{"value":[{"name":"a"},{"name":"b"}]}`}
	http.DefaultTransport = tr
	i := MetricDiscoveryInput{Cluster: "c", Pagination: core.Pagination{PageSize: 1}}
	ctx := core.WithBudget(context.Background(), "aks_metric_namespaces_list")
	first, e := metricNamespacesTyped(ctx, rt, metricsCredential{}, i)
	if e != nil {
		t.Fatal(e)
	}
	if first.NextCursor == "" {
		t.Fatal("expected cursor")
	}
	i.Cursor = first.NextCursor
	second, e := metricNamespacesTyped(ctx, rt, metricsCredential{}, i)
	if e != nil {
		t.Fatal(e)
	}
	if len(second.Items) != 1 || tr.calls.Load() != 1 {
		t.Fatalf("cursor refetched or wrong page: calls=%d out=%#v", tr.calls.Load(), second)
	}
}
