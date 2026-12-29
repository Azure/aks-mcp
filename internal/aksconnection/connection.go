// Package aksconnection obtains private, in-memory Kubernetes connections for
// configured AKS resources. It never exports credentials or executes kubeconfig plugins.
package aksconnection

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	armOrigin          = "https://management.azure.com"
	apiVersion         = "2024-10-01"
	aksScope           = "6dae42f8-4368-4678-94ff-3960e28e3630/.default"
	maxConnectionBytes = 1 << 20
)

type Provider struct {
	credential azcore.TokenCredential
	client     *http.Client
}

func New(credential azcore.TokenCredential) *Provider {
	return &Provider{credential: credential, client: &http.Client{
		Timeout:       60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type clusterMetadata struct {
	ID         string `json:"id"`
	Properties struct {
		FQDN        string `json:"fqdn"`
		PrivateFQDN string `json:"privateFQDN"`
		AADProfile  *struct {
			Managed bool `json:"managed"`
		} `json:"aadProfile"`
	} `json:"properties"`
}

// Config is called after operation/target/namespace/profile authorization. Each
// invocation resolves fresh connection material, including after creation or
// certificate rotation. Neither successful credentials nor failures are persisted.
func (p *Provider) Config(ctx context.Context, target core.ClusterTarget) (*rest.Config, error) {
	// Revalidate the fixed resource identity even when called outside server assembly.
	settings := core.Settings{Clusters: map[string]core.ClusterTarget{"target": target}}
	if err := settings.Normalize(); err != nil || target.KubernetesMode() != "aks" {
		return nil, core.Error("scope_denied", "AKS connection target is not permitted")
	}
	if p.credential == nil {
		return nil, core.Error("upstream_unauthorized", "Azure identity is unavailable for AKS connection")
	}
	var metadata clusterMetadata
	if err := p.request(ctx, target.ResourceID, false, &metadata); err != nil {
		return nil, err
	}
	if !strings.EqualFold(metadata.ID, target.ResourceID) {
		return nil, invalidConnection()
	}
	var credentials struct {
		Kubeconfigs []struct {
			Value []byte `json:"value"`
		} `json:"kubeconfigs"`
	}
	if err := p.request(ctx, target.ResourceID, true, &credentials); err != nil {
		return nil, err
	}
	if len(credentials.Kubeconfigs) != 1 {
		return nil, invalidConnection()
	}
	return p.sanitize(credentials.Kubeconfigs[0].Value, metadata)
}

// request has exactly two code-owned destinations. The credential POST reads
// connection material; it is not a cluster mutation and must not consume the
// durable write permit. It still shares the caller's request/deadline budget and
// has a smaller response cap. No generic URL/method/authentication tool exists.
func (p *Provider) request(ctx context.Context, resourceID string, credentials bool, out any) error {
	if err := core.TakeRequest(ctx); err != nil {
		return err
	}
	method, path := http.MethodGet, resourceID+"?api-version="+apiVersion
	if credentials {
		// The wire action is singular, unlike the SDK ListClusterUserCredentials method.
		method, path = http.MethodPost, resourceID+"/listClusterUserCredential?api-version="+apiVersion+"&format=exec"
	}
	token, err := p.credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{armOrigin + "/.default"}})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return core.Error("upstream_unauthorized", "Azure authentication failed for AKS connection")
	}
	req, err := http.NewRequestWithContext(ctx, method, armOrigin+path, nil)
	if err != nil {
		return invalidConnection()
	}
	req.Header.Set("Authorization", "Bearer "+token.Token)
	req.Header.Set("Accept", "application/json")
	// #nosec G704 -- Config validates the configured AKS resource ID; armOrigin is fixed HTTPS and New disables redirects.
	res, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return core.Error("upstream_unavailable", "AKS connection request failed")
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return core.Error("upstream_unauthorized", "Azure authentication failed for AKS connection")
	case http.StatusForbidden:
		return core.Error("upstream_forbidden", "Azure identity needs managed cluster read and listClusterUserCredential permissions")
	case http.StatusNotFound, http.StatusConflict:
		return core.Error("cluster_not_ready", "AKS connection is not available; inspect cluster provisioning and retry after completion")
	case http.StatusTooManyRequests:
		return core.Error("rate_limited", "AKS connection request was rate limited")
	default:
		return core.Error("upstream_unavailable", "AKS connection request was rejected")
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxConnectionBytes+1))
	if err != nil || len(body) > maxConnectionBytes || json.Unmarshal(body, out) != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return invalidConnection()
	}
	return nil
}

func invalidConnection() error {
	return core.Error("upstream_rejected", "AKS returned unsupported or invalid connection material")
}

func (p *Provider) sanitize(raw []byte, metadata clusterMetadata) (*rest.Config, error) {
	// Load only parses YAML/JSON. Do not call ClientConfig on this untrusted
	// document: that would enable file references and executable auth plugins.
	kube, err := clientcmd.Load(raw)
	if err != nil || len(kube.Clusters) != 1 || len(kube.Contexts) != 1 || len(kube.AuthInfos) != 1 {
		return nil, invalidConnection()
	}
	selected := kube.Contexts[kube.CurrentContext]
	if selected == nil {
		return nil, invalidConnection()
	}
	cluster, user := kube.Clusters[selected.Cluster], kube.AuthInfos[selected.AuthInfo]
	if cluster == nil || user == nil {
		return nil, invalidConnection()
	}
	u, err := url.Parse(cluster.Server)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Port() != "" && u.Port() != "443") ||
		(!strings.EqualFold(u.Hostname(), metadata.Properties.FQDN) && !strings.EqualFold(u.Hostname(), metadata.Properties.PrivateFQDN)) {
		return nil, invalidConnection()
	}
	if cluster.InsecureSkipTLSVerify || cluster.ProxyURL != "" || cluster.CertificateAuthority != "" || cluster.TLSServerName != "" ||
		len(cluster.CertificateAuthorityData) == 0 || user.ClientCertificate != "" || user.ClientKey != "" ||
		user.TokenFile != "" || user.Token != "" || user.Username != "" || user.Password != "" ||
		user.Impersonate != "" || user.ImpersonateUID != "" || len(user.ImpersonateGroups) != 0 || len(user.ImpersonateUserExtra) != 0 {
		return nil, invalidConnection()
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(cluster.CertificateAuthorityData) {
		return nil, invalidConnection()
	}
	u.Path = ""
	cfg := &rest.Config{Host: u.String(), TLSClientConfig: rest.TLSClientConfig{CAData: cluster.CertificateAuthorityData}}
	var tokenCredential azcore.TokenCredential
	if metadata.Properties.AADProfile != nil {
		if !metadata.Properties.AADProfile.Managed {
			return nil, core.Error("capability_unavailable", "automatic AKS connection requires managed Microsoft Entra integration or user certificates")
		}
		// Ignore returned exec/auth-provider instructions entirely. The cloud,
		// audience and identity are owned by this server, never by the document.
		tokenCredential = p.credential
	} else {
		pair, err := tls.X509KeyPair(user.ClientCertificateData, user.ClientKeyData)
		if err != nil || pair.Leaf == nil || time.Now().Before(pair.Leaf.NotBefore) || !time.Now().Before(pair.Leaf.NotAfter) {
			return nil, invalidConnection()
		}
		cfg.CertData, cfg.KeyData = user.ClientCertificateData, user.ClientKeyData
	}
	cfg.WrapTransport = func(base http.RoundTripper) http.RoundTripper {
		return &boundTransport{base: base, origin: cfg.Host, credential: tokenCredential}
	}
	return cfg, nil
}

// Pin even subsequent requests before attaching a bearer token. The caller also
// disables redirects on its HTTP client, including for certificate authentication.
type boundTransport struct {
	base       http.RoundTripper
	origin     string
	credential azcore.TokenCredential
}

func (t *boundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme+"://"+req.URL.Host != t.origin || req.URL.User != nil {
		return nil, core.Error("scope_denied", "Kubernetes request is outside the bound AKS endpoint")
	}
	if t.credential != nil {
		token, err := t.credential.GetToken(req.Context(), policy.TokenRequestOptions{Scopes: []string{aksScope}})
		if err != nil {
			if req.Context().Err() != nil {
				return nil, req.Context().Err()
			}
			return nil, core.Error("upstream_unauthorized", "AKS Microsoft Entra authentication failed")
		}
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+token.Token)
	}
	return t.base.RoundTrip(req)
}
