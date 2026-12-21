package diagnosticops

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type unexpectedCredential struct{ t *testing.T }

func (c unexpectedCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.t.Fatal("invalid query endpoint reached credential acquisition")
	return azcore.AccessToken{}, nil
}

func TestQueryEndpointRejectsAuthorityAndAudienceChanges(t *testing.T) {
	for _, tc := range []struct{ host, scope, path string }{
		{"example.invalid", "https://example.invalid", "/v1/query"},
		{"api.loganalytics.io", "https://example.invalid", "/v1/query"},
		{"api.loganalytics.io", "https://api.loganalytics.io", "@example.invalid/query"},
		{"api.loganalytics.io", "https://api.loganalytics.io", "//example.invalid/query"},
	} {
		if _, err := requestBody(context.Background(), unexpectedCredential{t}, tc.host, tc.scope, tc.path, nil); err == nil {
			t.Fatalf("unsafe query endpoint accepted: %+v", tc)
		}
	}
}

func TestQueryPathCannotChangeFixedOriginOrQuery(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	calls := 0
	path := "/v1/query?next=https://example.invalid/#fragment"
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Scheme != "https" || r.URL.Host != "api.loganalytics.io" || r.URL.Path != path || r.URL.RawQuery != "" || r.URL.Fragment != "" || r.URL.User != nil {
			t.Fatalf("query path changed the destination: %s", r.URL)
		}
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer test" {
			t.Fatal("query request lost method or authentication")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})
	ctx := core.WithBudget(context.Background(), "test")
	if _, err := requestBody(ctx, testCredential{}, "api.loganalytics.io", "https://api.loganalytics.io", path, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("requests = %d", calls)
	}
}
