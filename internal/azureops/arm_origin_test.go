package azureops

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type failingMutationCredential struct{ err error }

func (c failingMutationCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{}, c.err
}

type unexpectedCredential struct{ t *testing.T }

func (c unexpectedCredential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.t.Fatal("invalid endpoint reached credential acquisition")
	return azcore.AccessToken{}, nil
}

func TestARMTransportRejectsOtherOriginsBeforeAuthentication(t *testing.T) {
	p := NewARMProvider(nil, nil, nil, unexpectedCredential{t})
	for _, raw := range []string{
		"http://management.azure.com/subscriptions/s",
		"https://example.invalid/subscriptions/s",
		"https://management.azure.com.example.invalid/subscriptions/s",
		"https://management.azure.com:8443/subscriptions/s",
		"https://user@management.azure.com/subscriptions/s",
		"https://management.azure.com/subscriptions/s#fragment",
		"https:opaque",
	} {
		t.Run(raw, func(t *testing.T) {
			if _, err := p.read(context.Background(), raw); err == nil {
				t.Fatal("read accepted an invalid origin")
			}
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = p.armRequest(context.Background(), http.MethodPut, u, nil, ""); err == nil {
				t.Fatal("mutation accepted an invalid origin")
			}
		})
	}
	if _, _, err := p.armRequest(context.Background(), http.MethodGet, nil, nil, ""); err == nil {
		t.Fatal("nil URL accepted")
	}
}

func TestARMMutationCredentialErrorsClassifyContextAndUnauthorized(t *testing.T) {
	u, _ := url.Parse("https://management.azure.com/subscriptions/s/resourceGroups/r/providers/Microsoft.ContainerService/managedClusters/c")
	deadline, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		code string
	}{
		{"canceled", canceledContext(), errors.New("token failed"), "cancelled"},
		{"deadline", deadline, errors.New("token failed"), "deadline_exceeded"},
		{"upstream", context.Background(), errors.New("token failed"), "upstream_unauthorized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := NewARMProvider(nil, nil, nil, failingMutationCredential{tc.err})
			_, _, err := p.armRequest(tc.ctx, http.MethodPut, u, nil, "")
			if err == nil || !strings.HasPrefix(core.SafeError(err).Error(), tc.code+":") {
				t.Fatalf("unexpected credential classification: %v", err)
			}
		})
	}
}

func canceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}
