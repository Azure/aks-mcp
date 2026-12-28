package diagnosticops

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type testCredential struct{}

func (testCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "test", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

type testTransport struct{}

func (testTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"value":[]}`)), Header: make(http.Header)}, nil
}

func TestKQLLiteralEscapesAndRejectsControlCharacters(t *testing.T) {
	got, err := KQLLiteral("O'Reilly")
	if err != nil || got != `"O'Reilly"` {
		t.Fatalf("literal = %q, err=%v", got, err)
	}
	if _, err := KQLLiteral("x\n| project secret"); err == nil {
		t.Fatal("newline accepted")
	}
}

func TestFixedTelemetryQueryBindsFilters(t *testing.T) {
	q, err := fixedTelemetryQuery(TelemetryRequests, "/subscriptions/s/resourceGroups/g/providers/Microsoft.Insights/components/a", "2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", []string{"web"}, "web", "op", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if q == "" || !containsAll(q, "requests", `cloud_RoleName == "web"`, `operation_Id == "op"`) {
		t.Fatalf("unsafe or incomplete query: %s", q)
	}
}

func TestFixedTelemetryQueryKeepsOperationLiteralOutsideRoleScope(t *testing.T) {
	operation := `x | order by timestamp desc" | project secret`
	q, err := fixedTelemetryQuery(TelemetryRequests, "/subscriptions/s/resourceGroups/g/providers/Microsoft.Insights/components/a", "2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", []string{"web", `role"x`}, "web", operation, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(q, `cloud_RoleName in ("web","role\"x")`) || !strings.Contains(q, `operation_Id == "x | order by timestamp desc\" | project secret"`) {
		t.Fatalf("query did not preserve literal filters: %s", q)
	}
	if strings.Count(q, `cloud_RoleName in`) != 1 {
		t.Fatalf("role scope was injected into operation text: %s", q)
	}
}

func TestTelemetrySeverityDistinguishesZeroFromUnknown(t *testing.T) {
	zero := 0
	data, err := json.Marshal([]TelemetryRecord{{Severity: &zero}, {}})
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `[{"time":"0001-01-01T00:00:00Z","severity":0},{"time":"0001-01-01T00:00:00Z"}]` {
		t.Fatalf("severity encoding = %s", data)
	}
}

func TestFixedResourceURLDoesNotAllowEndpointOverride(t *testing.T) {
	if _, err := fixedResourceURL("https://evil.example/x", "foo"); err == nil {
		t.Fatal("non-resource ID accepted")
	}
	if _, err := fixedResourceURL("/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c", "bad/name"); err == nil {
		t.Fatal("path separator accepted")
	}
}

func TestRequestUsesFixedAzureHostAndBudget(t *testing.T) {
	old := http.DefaultTransport
	http.DefaultTransport = testTransport{}
	defer func() { http.DefaultTransport = old }()
	ctx := core.WithBudget(context.Background(), "test")
	if _, err := request(ctx, testCredential{}, "GET", "https://management.azure.com/subscriptions/s?api-version=1"); err != nil {
		t.Fatal(err)
	}
	if _, err := request(ctx, testCredential{}, "GET", "https://evil.example/steal"); err == nil {
		t.Fatal("accepted non-Azure host")
	}
}

func containsAll(s string, values ...string) bool {
	for _, v := range values {
		found := false
		for i := 0; i+len(v) <= len(s); i++ {
			if s[i:i+len(v)] == v {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
