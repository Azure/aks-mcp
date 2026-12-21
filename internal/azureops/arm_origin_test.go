package azureops

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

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
