package diagnosticops

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type canceledCredential struct{}

func (canceledCredential) GetToken(ctx context.Context, _ policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{}, errors.New("token acquisition canceled")
}

func TestCredentialFailurePrefersContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, call := range []func() error{
		func() error {
			_, err := request(ctx, canceledCredential{}, http.MethodGet, "https://management.azure.com/subscriptions/s?api-version=1")
			return err
		},
		func() error {
			_, err := requestBody(ctx, canceledCredential{}, "api.loganalytics.io", "https://api.loganalytics.io", "/v1/query", nil)
			return err
		},
	} {
		err := call()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("credential failure = %v, want context cancellation", err)
		}
	}
}

func TestProviderErrorsRetainSafeMetadataForReadAndQuery(t *testing.T) {
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		headers := make(http.Header)
		headers.Set("x-ms-request-id", "55555555-5555-4555-8555-555555555555")
		headers.Set("x-ms-correlation-request-id", "66666666-6666-4666-8666-666666666666")
		return &http.Response{StatusCode: http.StatusForbidden, Header: headers, Body: io.NopCloser(strings.NewReader(`{"error":{"code":"AuthorizationFailed","message":"do-not-leak"}}`))}, nil
	})
	ctx := core.WithBudget(context.Background(), "test")
	queryCtx := core.WithBudget(context.Background(), "aks_app_telemetry_get")
	for _, call := range []func() error{
		func() error {
			_, err := request(ctx, testCredential{}, http.MethodGet, "https://management.azure.com/subscriptions/s/resourceGroups/g/providers/Microsoft.Insights/components/app?api-version=2020-02-02")
			return err
		},
		func() error {
			_, err := requestBody(queryCtx, testCredential{}, "api.loganalytics.io", "https://api.loganalytics.io", "/v1/query", map[string]any{"q": "x"})
			return err
		},
	} {
		err := call()
		if err == nil || strings.Contains(err.Error(), "do-not-leak") {
			t.Fatalf("unsafe provider error: %v", err)
		}
		var te *core.ToolError
		if !errors.As(err, &te) || te.Details == nil || te.Details.ProviderCode != "AuthorizationFailed" || te.Details.HTTPStatus != 403 || te.Details.RequestID == "" {
			t.Fatalf("missing provider details: %v", err)
		}
	}
}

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
	ctx := core.WithBudget(context.Background(), "aks_app_telemetry_get")
	if _, err := requestBody(ctx, testCredential{}, "api.loganalytics.io", "https://api.loganalytics.io", path, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("requests = %d", calls)
	}
}
