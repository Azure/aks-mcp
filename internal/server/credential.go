package server

import (
	"context"
	"sync"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
)

// Construct the Azure credential chain only when an operation requests a token.
// Local kubeconfig access and target discovery must not depend on Azure setup,
// even when Azure toolsets are also enabled in the same process.
type defaultAzureCredential struct {
	once       sync.Once
	credential azcore.TokenCredential
	err        error
}

func (c *defaultAzureCredential) GetToken(ctx context.Context, options policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.once.Do(func() {
		c.credential, c.err = azidentity.NewDefaultAzureCredential(nil)
	})
	if c.err != nil {
		return azcore.AccessToken{}, core.Error("upstream_unauthorized", "Azure credential could not be initialized")
	}
	return c.credential.GetToken(ctx, options)
}
