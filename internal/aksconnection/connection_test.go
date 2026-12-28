package aksconnection

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientapi "k8s.io/client-go/tools/clientcmd/api"
)

const testID = "/subscriptions/s/resourceGroups/g/providers/Microsoft.ContainerService/managedClusters/c"

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type credentialFunc func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error)

func (f credentialFunc) GetToken(ctx context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return f(ctx, opts)
}

func material(t *testing.T) (*clientapi.Config, clusterMetadata) {
	t.Helper()
	api := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(api.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
	kube := &clientapi.Config{
		CurrentContext: "c",
		Contexts:       map[string]*clientapi.Context{"c": {Cluster: "c", AuthInfo: "u"}},
		Clusters:       map[string]*clientapi.Cluster{"c": {Server: "https://c.azmk8s.io:443", CertificateAuthorityData: ca}},
		AuthInfos:      map[string]*clientapi.AuthInfo{"u": {Exec: &clientapi.ExecConfig{Command: "never-execute", Args: []string{"--server-id", "evil-audience"}}}},
	}
	var metadata clusterMetadata
	if err := json.Unmarshal([]byte(`{"id":"`+testID+`","properties":{"fqdn":"c.azmk8s.io","aadProfile":{"managed":true}}}`), &metadata); err != nil {
		t.Fatal(err)
	}
	return kube, metadata
}

func encode(t *testing.T, c *clientapi.Config) []byte {
	t.Helper()
	b, err := clientcmd.Write(*c)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSanitizeEntraAndBindTokenDestination(t *testing.T) {
	kube, metadata := material(t)
	tokens, sent := 0, 0
	p := New(credentialFunc(func(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
		tokens++
		if len(opts.Scopes) != 1 || opts.Scopes[0] != aksScope {
			t.Fatal("untrusted audience", opts.Scopes)
		}
		return azcore.AccessToken{Token: "private-test-token"}, nil
	}))
	cfg, err := p.sanitize(encode(t, kube), metadata)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ExecProvider != nil || cfg.AuthProvider != nil || cfg.BearerToken != "" || cfg.CertFile != "" {
		t.Fatal("untrusted auth propagated")
	}
	tr := cfg.WrapTransport(transportFunc(func(req *http.Request) (*http.Response, error) {
		sent++
		if req.Header.Get("Authorization") != "Bearer private-test-token" {
			t.Fatal("missing bound token")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	}))
	for _, endpoint := range []string{"https://evil.example/api/v1", "http://c.azmk8s.io:443/api/v1", "https://user@c.azmk8s.io:443/api/v1"} {
		req, _ := http.NewRequest(http.MethodGet, endpoint, nil)
		if _, err = tr.RoundTrip(req); err == nil {
			t.Fatal("escaped endpoint", endpoint)
		}
	}
	if tokens != 0 || sent != 0 {
		t.Fatal("foreign endpoint accessed identity")
	}
	req, _ := http.NewRequest(http.MethodGet, cfg.Host+"/api/v1/pods", nil)
	res, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if req.Header.Get("Authorization") != "" || tokens != 1 || sent != 1 {
		t.Fatal("request was mutated or wrong token count")
	}
}

func TestRejectUnsafeConnectionMaterial(t *testing.T) {
	kube, metadata := material(t)
	tests := map[string]func(*clientapi.Config){
		"foreign endpoint": func(c *clientapi.Config) { c.Clusters["c"].Server = "https://evil.example" },
		"http":             func(c *clientapi.Config) { c.Clusters["c"].Server = "http://c.azmk8s.io" },
		"port":             func(c *clientapi.Config) { c.Clusters["c"].Server = "https://c.azmk8s.io:8443" },
		"path":             func(c *clientapi.Config) { c.Clusters["c"].Server += "/proxy" },
		"query":            func(c *clientapi.Config) { c.Clusters["c"].Server += "?token=x" },
		"userinfo":         func(c *clientapi.Config) { c.Clusters["c"].Server = "https://u@c.azmk8s.io" },
		"insecure":         func(c *clientapi.Config) { c.Clusters["c"].InsecureSkipTLSVerify = true },
		"proxy":            func(c *clientapi.Config) { c.Clusters["c"].ProxyURL = "https://evil.example" },
		"CA file":          func(c *clientapi.Config) { c.Clusters["c"].CertificateAuthority = "/private/file" },
		"bad CA":           func(c *clientapi.Config) { c.Clusters["c"].CertificateAuthorityData = []byte("invalid") },
		"TLS name":         func(c *clientapi.Config) { c.Clusters["c"].TLSServerName = "evil.example" },
		"cert file":        func(c *clientapi.Config) { c.AuthInfos["u"].ClientCertificate = "/private/file" },
		"key file":         func(c *clientapi.Config) { c.AuthInfos["u"].ClientKey = "/private/file" },
		"token file":       func(c *clientapi.Config) { c.AuthInfos["u"].TokenFile = "/private/file" },
		"token":            func(c *clientapi.Config) { c.AuthInfos["u"].Token = "opaque" },
		"impersonation":    func(c *clientapi.Config) { c.AuthInfos["u"].Impersonate = "admin" },
		"missing context":  func(c *clientapi.Config) { c.CurrentContext = "missing" },
		"extra cluster":    func(c *clientapi.Config) { c.Clusters["other"] = &clientapi.Cluster{} },
	}
	for name, modify := range tests {
		t.Run(name, func(t *testing.T) {
			c := kube.DeepCopy()
			modify(c)
			if _, err := New(nil).sanitize(encode(t, c), metadata); err == nil {
				t.Fatal("accepted unsafe material")
			}
		})
	}
}

func TestUserCertificateAndLegacyAAD(t *testing.T) {
	kube, metadata := material(t)
	api := httptest.NewTLSServer(http.NotFoundHandler())
	defer api.Close()
	pair := api.TLS.Certificates[0]
	kube.AuthInfos["u"] = &clientapi.AuthInfo{ClientCertificateData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pair.Certificate[0]})}
	// httptest's key is a parsed crypto.PrivateKey. Marshal for an embedded user certificate.
	key, err := x509.MarshalPKCS8PrivateKey(pair.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	kube.AuthInfos["u"].ClientKeyData = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})
	metadata.Properties.AADProfile = nil
	cfg, err := New(nil).sanitize(encode(t, kube), metadata)
	if err != nil || len(cfg.CertData) == 0 || len(cfg.KeyData) == 0 {
		t.Fatal("user certificate rejected", err)
	}
	_, metadata = material(t)
	metadata.Properties.AADProfile.Managed = false
	if _, err := New(nil).sanitize(encode(t, kube), metadata); err == nil {
		t.Fatal("legacy AAD accepted")
	}
}

func TestFixedCredentialRequestBudgetAndSafeErrors(t *testing.T) {
	kube, metadata := material(t)
	calls, status := 0, http.StatusOK
	p := New(credentialFunc(func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
		return azcore.AccessToken{Token: "private", ExpiresOn: time.Now().Add(time.Hour)}, nil
	}))
	p.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.URL.Host != "management.azure.com" || req.URL.Query().Get("api-version") != apiVersion {
			t.Fatal("wrong Azure binding")
		}
		var data any = metadata
		if strings.HasSuffix(req.URL.Path, "/listClusterUserCredential") {
			if req.Method != http.MethodPost || req.URL.Query().Get("format") != "exec" {
				t.Fatal("wrong credentials request")
			}
			data = map[string]any{"kubeconfigs": []any{map[string]any{"value": encode(t, kube)}}}
		} else if req.Method != http.MethodGet || req.URL.Path != testID {
			t.Fatal("unexpected API")
		}
		body, _ := json.Marshal(data)
		if status != http.StatusOK {
			body = []byte("sensitive-service-error")
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
	})
	ctx := core.WithBudget(context.Background(), "k8s_resource_create")
	if _, err := p.Config(ctx, core.ClusterTarget{ResourceID: testID}); err != nil || calls != 2 {
		t.Fatal("mutation preflight connection failed", err, calls)
	}
	for range 18 {
		if err := core.TakeRequest(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Config(ctx, core.ClusterTarget{ResourceID: testID}); err == nil || calls != 2 {
		t.Fatal("budget bypassed", err, calls)
	}
	for _, code := range []int{401, 403, 404, 409, 429, 500, 302} {
		status = code
		_, err := p.Config(core.WithBudget(context.Background(), "k8s_resources_list"), core.ClusterTarget{ResourceID: testID})
		if err == nil || strings.Contains(err.Error(), "sensitive-service-error") {
			t.Fatal("unsafe upstream error", code, err)
		}
	}
	status = 200
	if _, err := p.Config(core.WithBudget(context.Background(), "k8s_resources_list"), core.ClusterTarget{ResourceID: testID}); err != nil {
		t.Fatal("failure persisted", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	before := calls
	if _, err := p.Config(core.WithBudget(canceled, "k8s_resources_list"), core.ClusterTarget{ResourceID: testID}); !errors.Is(err, context.Canceled) || calls != before {
		t.Fatal("cancellation ignored", err)
	}
}

func TestTLSVerificationUsesReturnedCAAndBoundHostname(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("missing authentication")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer api.Close()
	kube, metadata := material(t)
	metadata.Properties.FQDN = "example.com" // httptest's certificate has this DNS SAN.
	kube.Clusters["c"].Server = "https://example.com"
	kube.Clusters["c"].CertificateAuthorityData = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: api.Certificate().Raw})
	p := New(credentialFunc(func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
		return azcore.AccessToken{Token: "test-token"}, nil
	}))
	cfg, err := p.sanitize(encode(t, kube), metadata)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	cfg.Dial = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, api.Listener.Addr().String())
	}
	client, err := rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Get(cfg.Host + "/api/v1")
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	// A different hostname still fails the real TLS handshake, even with a valid CA.
	cfg.Host = "https://wrong.example"
	cfg.WrapTransport = nil
	client, err = rest.HTTPClientFor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res, err = client.Get(cfg.Host + "/api/v1"); err == nil {
		_ = res.Body.Close()
		t.Fatal("TLS hostname mismatch accepted")
	}
}

func TestConnectionResponsesFailClosed(t *testing.T) {
	kube, metadata := material(t)
	for _, tc := range []struct {
		name     string
		metadata any
		response string
	}{
		{"wrong resource", map[string]any{"id": "other"}, "{}"},
		{"oversize", metadata, strings.Repeat("x", maxConnectionBytes+1)},
		{"multiple documents", metadata, `{} {}`},
		{"missing credential", metadata, `{"kubeconfigs":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			p := New(credentialFunc(func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
				return azcore.AccessToken{Token: "test"}, nil
			}))
			p.client.Transport = transportFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				body := tc.response
				if req.Method == http.MethodGet {
					b, _ := json.Marshal(tc.metadata)
					body = string(b)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
			})
			if _, err := p.Config(core.WithBudget(context.Background(), "k8s_resource_get"), core.ClusterTarget{ResourceID: testID}); err == nil {
				t.Fatal("invalid response accepted")
			}
			if tc.name == "wrong resource" && calls != 1 {
				t.Fatal("credential fetch after identity mismatch")
			}
		})
	}
	metadata.Properties.FQDN = ""
	metadata.Properties.PrivateFQDN = "c.azmk8s.io"
	if _, err := New(nil).sanitize(encode(t, kube), metadata); err != nil {
		t.Fatal("private AKS endpoint rejected", err)
	}
}

func TestConnectionCancellationIsNotAnAuthenticationFailure(t *testing.T) {
	for _, phase := range []string{"credential", "transport", "kubernetes-token"} {
		for _, deadline := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/deadline=%v", phase, deadline), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				if deadline {
					cancel()
					ctx, cancel = context.WithTimeout(context.Background(), 10*time.Millisecond)
				}
				defer cancel()
				stop := func() {
					if deadline {
						<-ctx.Done()
					} else {
						cancel()
					}
				}
				cred := credentialFunc(func(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
					if phase != "transport" {
						stop()
						return azcore.AccessToken{}, errors.New("provider credential error")
					}
					return azcore.AccessToken{Token: "test"}, nil
				})
				provider := New(cred)
				provider.client = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
					if phase != "transport" {
						t.Fatal("unexpected network request")
					}
					stop()
					return nil, errors.New("provider transport error")
				})}
				var err error
				if phase == "kubernetes-token" {
					transport := &boundTransport{origin: "https://example.invalid", credential: cred, base: transportFunc(func(*http.Request) (*http.Response, error) { t.Fatal("token failure reached network"); return nil, nil })}
					req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.invalid/api", nil)
					_, err = transport.RoundTrip(req)
				} else {
					var out map[string]any
					err = provider.request(core.WithBudget(ctx, "k8s_resources_list"), testID, false, &out)
				}
				want := context.Canceled
				if deadline {
					want = context.DeadlineExceeded
				}
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
				safe := core.SafeError(err)
				code := "cancelled"
				if deadline {
					code = "deadline_exceeded"
				}
				if !strings.HasPrefix(safe.Error(), code+":") {
					t.Fatal("wrong MCP error", safe)
				}
			})
		}
	}
}
