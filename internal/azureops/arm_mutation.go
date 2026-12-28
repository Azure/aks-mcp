package azureops

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

type ARMMutationResponse struct {
	StatusCode int
	ETag, Poll string
	Body       []byte
	Headers    http.Header
}
type armPollRef struct {
	URL      string `json:"url"`
	Kind     string `json:"kind"`
	Resource string `json:"resource"`
}

func validateMutationPath(path string) (*url.URL, error) {
	if !strings.HasPrefix(path, "/subscriptions/") || strings.ContainsAny(path, "%\\?#\r\n") || strings.Contains(path, "..") {
		return nil, core.Invalid("invalid bound ARM path")
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 8 || !strings.EqualFold(parts[2], "resourceGroups") || !strings.EqualFold(parts[4], "providers") || !strings.EqualFold(parts[5], "Microsoft.ContainerService") {
		return nil, core.Invalid("invalid bound ARM resource")
	}
	version := ""
	switch strings.ToLower(parts[6]) {
	case "managedclusters":
		version = "2024-10-01"
	case "fleets":
		version = "2024-04-01"
	default:
		return nil, core.Invalid("unsupported ARM resource")
	}
	u := &url.URL{Scheme: "https", Host: "management.azure.com", Path: path, RawQuery: url.Values{"api-version": {version}}.Encode()}
	return u, nil
}

func (p *ARMProvider) armRequest(ctx context.Context, method string, u *url.URL, body any, condition string) (ARMMutationResponse, http.Header, error) {
	if u == nil || u.Scheme != "https" || u.Host != "management.azure.com" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return ARMMutationResponse{}, nil, core.Invalid("invalid ARM endpoint")
	}
	if p.credential == nil {
		return ARMMutationResponse{}, nil, core.Error("upstream_unauthorized", "Azure credential is not configured")
	}
	token, e := p.credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
	if e != nil {
		if ctx.Err() != nil {
			return ARMMutationResponse{}, nil, ctx.Err()
		}
		return ARMMutationResponse{}, nil, core.Error("upstream_unauthorized", "Azure authentication failed")
	}
	var reader io.Reader
	if body != nil {
		raw, e := json.Marshal(body)
		if e != nil {
			return ARMMutationResponse{}, nil, core.Invalid("invalid ARM payload")
		}
		reader = bytes.NewReader(raw)
	}
	request, e := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if e != nil {
		return ARMMutationResponse{}, nil, e
	}
	request.Header.Set("Authorization", "Bearer "+token.Token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if condition == "*" {
		request.Header.Set("If-None-Match", "*")
	} else if condition != "" {
		request.Header.Set("If-Match", condition)
	}
	client := &http.Client{Transport: core.BudgetTransport{Base: p.client().Transport}, Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// #nosec G704 -- Exact HTTPS ARM origin checked above; mutation/poll paths are resource-bound and redirects are disabled.
	response, e := client.Do(request)
	if e != nil {
		return ARMMutationResponse{}, nil, core.SafeError(e)
	}
	defer func() { _ = response.Body.Close() }()
	if e = armStatusErrorWithDetails(response); e != nil {
		// Only definite HTTP rejection is terminal. Server failures, request timeout,
		// redirects and transport errors may follow an accepted write.
		if method != http.MethodGet && response.StatusCode >= 400 && response.StatusCode < 500 && response.StatusCode != 408 {
			e = core.RejectedMutation(e)
		}
		return ARMMutationResponse{}, nil, e
	}
	raw, e := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
	if e != nil {
		return ARMMutationResponse{}, nil, core.SafeError(e)
	}
	if len(raw) > 4<<20 {
		return ARMMutationResponse{}, nil, core.Error("budget_exceeded", "Azure response exceeds provider limit")
	}
	etag := response.Header.Get("ETag")
	if etag == "" {
		var resource struct {
			ETag       string `json:"eTag"`
			Properties struct {
				ETag string `json:"eTag"`
			} `json:"properties"`
		}
		if json.Unmarshal(raw, &resource) == nil {
			etag = resource.ETag
			if etag == "" {
				etag = resource.Properties.ETag
			}
		}
	}
	return ARMMutationResponse{StatusCode: response.StatusCode, ETag: etag, Body: raw, Headers: response.Header}, response.Header, nil
}
func armStatusError(status int) error {
	if status >= 200 && status < 300 {
		return nil
	}
	switch status {
	case 400, 422:
		return core.Error("upstream_rejected", "Azure rejected the resource change")
	case 401:
		return core.Error("upstream_unauthorized", "Azure authentication failed")
	case 403:
		return core.Error("upstream_forbidden", "Azure authorization failed")
	case 404:
		return core.Error("not_found", "Azure resource was not found")
	case 409:
		return core.Error("conflict", "Azure resource has a conflicting operation")
	case 412:
		return core.Error("precondition_failed", "Azure resource changed since preflight")
	case 429:
		return core.Error("rate_limited", "Azure request was rate limited")
	}
	return core.Error("upstream_unavailable", "Azure request failed")
}
func armStatusErrorWithDetails(response *http.Response) error {
	if response == nil {
		return core.Error("upstream_unavailable", "Azure request failed")
	}
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
	base := armStatusError(response.StatusCode)
	headers := map[string]string{}
	for k, v := range response.Header {
		if len(v) > 0 {
			headers[k] = v[0]
		}
	}
	return core.ParseProviderError(response.StatusCode, headers, body, base)
}
func (p *ARMProvider) PreflightARM(ctx context.Context, path string) (ARMMutationResponse, error) {
	u, e := validateMutationPath(path)
	if e != nil {
		return ARMMutationResponse{}, e
	}
	out, _, e := p.armRequest(ctx, http.MethodGet, u, nil, "")
	return out, e
}
func (p *ARMProvider) ApplyARM(ctx context.Context, method, path string, body any, condition string) (ARMMutationResponse, error) {
	if method != http.MethodPut && method != http.MethodPatch && method != http.MethodDelete && method != http.MethodPost {
		return ARMMutationResponse{}, core.Invalid("unsupported ARM mutation method")
	}
	u, e := validateMutationPath(path)
	if e != nil {
		return ARMMutationResponse{}, e
	}
	out, headers, e := p.armRequest(ctx, method, u, body, condition)
	if e != nil {
		return ARMMutationResponse{}, e
	}
	raw, kind := headers.Get("Azure-AsyncOperation"), "async"
	if raw == "" {
		raw, kind = headers.Get("Location"), "location"
	}
	if raw != "" {
		reference := armPollRef{URL: raw, Kind: kind, Resource: path}
		if _, e = validatePoll(reference); e != nil {
			return ARMMutationResponse{}, e
		}
		encoded, _ := json.Marshal(reference)
		if len(encoded) > 8192 {
			return ARMMutationResponse{}, core.Error("upstream_unavailable", "Azure operation reference is too large")
		}
		out.Poll = string(encoded)
	}
	return out, nil
}
func validatePoll(reference armPollRef) (*url.URL, error) {
	invalid := func() (*url.URL, error) {
		return nil, core.Error("upstream_unavailable", "invalid or out-of-scope Azure operation reference")
	}
	resource, e := validateMutationPath(reference.Resource)
	if e != nil {
		return invalid()
	}
	if reference.Kind != "async" && reference.Kind != "location" {
		return invalid()
	}
	u, e := url.Parse(reference.URL)
	if e != nil || u.Scheme != "https" || u.Host != "management.azure.com" || u.User != nil || u.Fragment != "" || u.RawPath != "" || strings.ContainsAny(u.Path, "%\\\r\n") || strings.Contains(u.Path, "..") || strings.Contains(u.Path, "/./") {
		return invalid()
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	base := strings.Split(strings.Trim(resource.Path, "/"), "/")
	if len(parts) < 5 || !strings.EqualFold(parts[0], "subscriptions") || !strings.EqualFold(parts[1], base[1]) {
		return invalid()
	}
	provider := ""
	for i := 2; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "providers") {
			provider = parts[i+1]
			break
		}
	}
	if !strings.EqualFold(provider, "Microsoft.ContainerService") {
		return invalid()
	}
	query, e := url.ParseQuery(u.RawQuery)
	if e != nil {
		return invalid()
	}
	for key, values := range query {
		// ContainerService signs real operation URLs with opaque t/c/s/h
		// parameters. Preserve these server-supplied values privately; they are
		// never accepted from tool input or exposed in operation results.
		limit := 4096
		switch key {
		case "api-version":
			limit = 40
		case "t", "c", "s", "h":
		default:
			return invalid()
		}
		if len(values) != 1 || values[0] == "" || len(values[0]) > limit || strings.ContainsAny(values[0], "\x00\r\n") {
			return invalid()
		}
	}
	return u, nil
}
func (p *ARMProvider) PollARM(ctx context.Context, raw string) (core.MutationResult, error) {
	var reference armPollRef
	if len(raw) > 8192 || json.Unmarshal([]byte(raw), &reference) != nil {
		return core.MutationResult{}, core.Error("upstream_unavailable", "invalid Azure operation reference")
	}
	u, e := validatePoll(reference)
	if e != nil {
		return core.MutationResult{}, e
	}
	out, _, e := p.armRequest(ctx, http.MethodGet, u, nil, "")
	if e != nil {
		return core.MutationResult{}, e
	}
	if reference.Kind == "location" && out.StatusCode == 202 {
		return core.MutationResult{Status: "running"}, nil
	}
	var status struct {
		Status     string `json:"status"`
		Properties struct {
			ProvisioningState string `json:"provisioningState"`
		} `json:"properties"`
	}
	if len(bytes.TrimSpace(out.Body)) > 0 && json.Unmarshal(out.Body, &status) != nil {
		return core.MutationResult{}, core.Error("upstream_unavailable", "invalid Azure polling response")
	}
	state := strings.ToLower(status.Status)
	if state == "" && reference.Kind == "location" {
		state = strings.ToLower(status.Properties.ProvisioningState)
		if state == "" && (out.StatusCode == 200 || out.StatusCode == 204) {
			state = "succeeded"
		}
	}
	switch state {
	case "succeeded":
		return core.MutationResult{Status: "succeeded"}, nil
	case "failed", "canceled", "cancelled":
		headers := map[string]string{}
		for k, values := range out.Headers {
			if len(values) > 0 {
				headers[k] = values[0]
			}
		}
		detailErr := core.ParseProviderError(out.StatusCode, headers, out.Body, core.Error("operation_failed", "Azure operation failed"))
		return core.MutationResult{Status: "failed", ErrorCode: "operation_failed", ErrorDetails: core.ErrorDetails(detailErr)}, nil
	case "inprogress", "running", "accepted", "creating", "updating", "deleting", "canceling", "cancelling":
		return core.MutationResult{Status: "running"}, nil
	default:
		return core.MutationResult{}, core.Error("upstream_unavailable", "unrecognized Azure operation status")
	}
}
