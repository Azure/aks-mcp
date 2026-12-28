// Package gadgetops contains the narrowly scoped ARM integration for the
// Inspektor Gadget extension.  It deliberately has no generic ARM or CLI
// escape hatch.
package gadgetops

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

const extensionAPIVersion = "2023-05-01"
const extensionName = "inspektor-gadget"

var locationPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type ExtensionStatus struct {
	Installed bool   `json:"installed"`
	State     string `json:"state,omitempty"`
	Version   string `json:"version,omitempty"`
}

// ExtensionProvider only addresses the extension child of a configured AKS
// managed cluster. The target is copied by callers from trusted settings.
type ExtensionProvider struct {
	credential azcore.TokenCredential
	client     *http.Client
}

func NewExtensionProvider(credential azcore.TokenCredential) *ExtensionProvider {
	return &ExtensionProvider{credential: credential, client: &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func extensionPath(target core.ClusterTarget) (string, error) {
	if err := target.RequireAzureBinding(); err != nil {
		return "", err
	}
	p := strings.TrimSuffix(target.ResourceID, "/")
	parts := strings.Split(strings.Trim(p, "/"), "/")
	if len(parts) != 8 || !strings.EqualFold(parts[0], "subscriptions") || parts[1] == "" ||
		!strings.EqualFold(parts[2], "resourceGroups") || parts[3] == "" ||
		!strings.EqualFold(parts[4], "providers") || !strings.EqualFold(parts[5], "Microsoft.ContainerService") ||
		!strings.EqualFold(parts[6], "managedClusters") || parts[7] == "" || strings.ContainsAny(p, "%?#\\\r\n") || strings.Contains(p, "..") {
		return "", core.Invalid("invalid AKS target resource")
	}
	return p + "/providers/Microsoft.KubernetesConfiguration/extensions/" + extensionName, nil
}

func (p *ExtensionProvider) requestVersionMeta(ctx context.Context, method string, path string, body any, apiVersion string) (int, []byte, http.Header, error) {
	if p == nil || p.credential == nil {
		return 0, nil, nil, core.Error("upstream_unauthorized", "Azure credential is not configured")
	}
	token, err := p.credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
	if err != nil {
		return 0, nil, nil, core.SafeError(err)
	}
	u := (&url.URL{Scheme: "https", Host: "management.azure.com", Path: path}).String() + "?api-version=" + url.QueryEscape(apiVersion)
	var reader io.Reader
	if body != nil {
		raw, e := json.Marshal(body)
		if e != nil {
			return 0, nil, nil, core.Invalid("invalid extension payload")
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, nil, nil, core.SafeError(err)
	}
	req.Header.Set("Authorization", "Bearer "+token.Token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := p.client
	if client == nil {
		client = http.DefaultClient
	}
	// BudgetTransport is intentionally applied per request: callers must supply
	// a core budget and, for writes, the durable mutation dispatch context.
	client = &http.Client{Transport: core.BudgetTransport{Base: client.Transport}, Timeout: client.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// #nosec G704 -- URL construction fixes HTTPS and management.azure.com; callers bind the resource path and redirects are disabled.
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, core.SafeError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20+1))
	if err != nil {
		return 0, nil, nil, core.SafeError(err)
	}
	if len(raw) > 4<<20 {
		return 0, nil, resp.Header, core.Error("budget_exceeded", "Azure response exceeds provider limit")
	}
	return resp.StatusCode, raw, resp.Header, nil
}

func (p *ExtensionProvider) Get(ctx context.Context, target core.ClusterTarget) (ExtensionStatus, error) {
	path, err := extensionPath(target)
	if err != nil {
		return ExtensionStatus{}, err
	}
	status, raw, headers, err := p.requestVersionMeta(ctx, http.MethodGet, path, nil, extensionAPIVersion)
	if err != nil {
		return ExtensionStatus{}, err
	}
	if status == http.StatusNotFound {
		return ExtensionStatus{}, nil
	}
	if status < 200 || status >= 300 {
		return ExtensionStatus{}, parseExtensionError(status, headers, raw)
	}
	var v struct {
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
			ExtensionType     string `json:"extensionType"`
			CurrentVersion    string `json:"currentVersion"`
		} `json:"properties"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return ExtensionStatus{}, core.Error("upstream_unavailable", "invalid extension response")
	}
	if !strings.EqualFold(v.Properties.ExtensionType, "microsoft.inspektorgadget") {
		return ExtensionStatus{}, core.Error("upstream_unavailable", "unexpected extension type")
	}
	return ExtensionStatus{Installed: true, State: v.Properties.ProvisioningState, Version: v.Properties.CurrentVersion}, nil
}

func (p *ExtensionProvider) Deploy(ctx context.Context, target core.ClusterTarget) (core.MutationResult, string, error) {
	path, err := extensionPath(target)
	if err != nil {
		return core.MutationResult{}, "", err
	}
	// Extension resources require the parent cluster's Azure location. Resolve
	// it from the fixed parent resource immediately before the single write; it
	// is never accepted from tool input; only the validated location is copied.
	parent := strings.TrimSuffix(path, "/providers/Microsoft.KubernetesConfiguration/extensions/"+extensionName)
	status, raw, headers, err := p.requestVersionMeta(ctx, http.MethodGet, parent, nil, "2024-10-01")
	if err != nil {
		return core.MutationResult{}, "", err
	}
	if status < 200 || status >= 300 {
		return core.MutationResult{}, "", parseExtensionError(status, headers, raw)
	}
	var cluster struct {
		Location string `json:"location"`
	}
	if json.Unmarshal(raw, &cluster) != nil || !locationPattern.MatchString(cluster.Location) {
		return core.MutationResult{}, "", core.Error("upstream_unavailable", "invalid AKS location response")
	}
	if target.Gadget == nil || !locationPattern.MatchString(target.Gadget.RuntimeNamespace) {
		return core.MutationResult{}, "", core.Error("capability_unavailable", "Gadget runtime namespace is not configured")
	}
	body := map[string]any{"location": cluster.Location, "properties": map[string]any{"extensionType": "microsoft.inspektorgadget", "releaseTrain": "preview", "autoUpgradeMinorVersion": true, "scope": map[string]any{"cluster": map[string]string{"releaseNamespace": target.Gadget.RuntimeNamespace}}}}
	status, raw, headers, err = p.requestVersionMeta(ctx, http.MethodPut, path, body, extensionAPIVersion)
	if err != nil {
		return core.MutationResult{}, "", err
	}
	if status < 200 || status >= 300 {
		return core.MutationResult{}, "", mutationErrorWithMeta(http.MethodPut, status, headers, raw)
	}
	ref := pollReference{Resource: path, Verb: http.MethodPut}
	return core.MutationResult{Status: "running", Resource: path, Changes: []core.Change{{Field: "installed", After: "true"}}}, marshalReference(ref, raw), nil
}

func (p *ExtensionProvider) Delete(ctx context.Context, target core.ClusterTarget) (core.MutationResult, string, error) {
	path, err := extensionPath(target)
	if err != nil {
		return core.MutationResult{}, "", err
	}
	status, raw, headers, err := p.requestVersionMeta(ctx, http.MethodDelete, path, nil, extensionAPIVersion)
	if err != nil {
		return core.MutationResult{}, "", err
	}
	if status != http.StatusNotFound && (status < 200 || status >= 300) {
		return core.MutationResult{}, "", mutationErrorWithMeta(http.MethodDelete, status, headers, raw)
	}
	if status == http.StatusAccepted || status == http.StatusOK {
		return core.MutationResult{Status: "running", Resource: path, Changes: []core.Change{{Field: "installed", Before: "true", After: "false"}}}, marshalReference(pollReference{Resource: path, Verb: http.MethodDelete}, nil), nil
	}
	return core.MutationResult{Status: "succeeded", Resource: path, Changes: []core.Change{{Field: "installed", Before: "true", After: "false"}}}, "", nil
}

type pollReference struct {
	Resource string `json:"resource"`
	Verb     string `json:"verb"`
}

func marshalReference(ref pollReference, _ []byte) string {
	b, _ := json.Marshal(ref)
	return string(b)
}

func (p *ExtensionProvider) Poll(ctx context.Context, target core.ClusterTarget, reference string) (core.MutationResult, error) {
	path, err := extensionPath(target)
	if err != nil {
		return core.MutationResult{}, err
	}
	var ref pollReference
	if len(reference) > 1024 || json.Unmarshal([]byte(reference), &ref) != nil || ref.Resource != path || (ref.Verb != http.MethodPut && ref.Verb != http.MethodDelete) {
		return core.MutationResult{}, core.Error("upstream_unavailable", "invalid extension operation reference")
	}
	status, raw, headers, err := p.requestVersionMeta(ctx, http.MethodGet, path, nil, extensionAPIVersion)
	if err != nil {
		return core.MutationResult{}, err
	}
	if ref.Verb == http.MethodDelete && status == http.StatusNotFound {
		return core.MutationResult{Status: "succeeded", Resource: path}, nil
	}

	if status == http.StatusNotFound {
		return core.MutationResult{Status: "running", Resource: path}, nil
	}
	if status < 200 || status >= 300 {
		return core.MutationResult{}, parseExtensionError(status, headers, raw)
	}
	var v struct {
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return core.MutationResult{}, core.Error("upstream_unavailable", "invalid extension response")
	}
	state := strings.ToLower(v.Properties.ProvisioningState)
	if ref.Verb == http.MethodPut && state == "succeeded" {
		return core.MutationResult{Status: "succeeded", Resource: path}, nil
	}
	if state == "failed" || state == "canceled" || state == "cancelled" {
		detailErr := core.ParseProviderError(status, headerMap(headers), raw, core.Error("operation_failed", "Gadget extension operation failed"))
		return core.MutationResult{Status: "failed", ErrorCode: "operation_failed", ErrorDetails: core.ErrorDetails(detailErr)}, nil
	}
	return core.MutationResult{Status: "running", Resource: path}, nil
}

func armError(status int) error {
	if status == 401 {
		return core.Error("upstream_unauthorized", "Azure authentication failed")
	}
	if status == 403 {
		return core.Error("upstream_forbidden", "Azure authorization failed")
	}
	if status == 404 {
		return core.Error("not_found", "Azure resource was not found")
	}
	if status == 409 {
		return core.Error("conflict", "Azure resource has a conflicting operation")
	}
	if status == 429 {
		return core.Error("rate_limited", "Azure request was rate limited")
	}
	return core.Error("upstream_unavailable", "Azure request failed")
}

func headerMap(headers http.Header) map[string]string {
	h := map[string]string{}
	for k, v := range headers {
		if len(v) > 0 {
			h[k] = v[0]
		}
	}
	return h
}
func parseExtensionError(status int, headers http.Header, raw []byte) error {
	return core.ParseProviderError(status, headerMap(headers), raw, armError(status))
}

func mutationErrorWithMeta(method string, status int, headers http.Header, body []byte) error {
	err := core.ParseProviderError(status, headerMap(headers), body, armError(status))
	if (method == http.MethodPut || method == http.MethodDelete) && status >= 400 && status < 500 && status != http.StatusRequestTimeout {
		return core.RejectedMutation(err)
	}
	return err
}
