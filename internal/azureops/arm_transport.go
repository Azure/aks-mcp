package azureops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// get accepts private, operation-generated ARM paths only. Collection paging is
// resolved here, never by a public continuation URL or generic tool parameter.
func (p *ARMProvider) get(ctx context.Context, path string, out any) error {
	u, e := url.Parse("https://management.azure.com" + path)
	if e != nil || u.Host != "management.azure.com" || u.User != nil || u.Fragment != "" || !strings.HasPrefix(strings.ToLower(u.Path), "/subscriptions/") || strings.ContainsAny(u.Path, "%\\\r\n") || strings.Contains(u.Path, "/../") || strings.Contains(u.Path, "/./") {
		return core.Error("upstream_unavailable", "invalid bound ARM path")
	}
	q := u.Query()
	for k := range q {
		if k != "$expand" {
			return core.Error("upstream_unavailable", "unexpected ARM query option")
		}
	}
	lower := strings.ToLower(u.Path)
	api := ""
	switch {
	case strings.Contains(lower, "/providers/microsoft.network/"):
		api = "2024-05-01"
	case strings.Contains(lower, "/providers/microsoft.compute/"):
		api = "2024-07-01"
	case strings.Contains(lower, "/providers/microsoft.containerservice/fleets"):
		api = "2024-04-01"
	case strings.Contains(lower, "/providers/microsoft.containerservice/managedclusters/"):
		api = "2024-10-01"
	default:
		return core.Error("upstream_unavailable", "unsupported ARM resource provider")
	}
	q.Set("api-version", api)
	u.RawQuery = q.Encode()
	current := u.String()
	combined := map[string]json.RawMessage{}
	items := []json.RawMessage{}
	isList := false
	for {
		raw, e := p.read(ctx, current)
		if e != nil {
			var te *core.ToolError
			if isList && len(items) > 0 && errors.As(e, &te) && te.Code == "budget_exceeded" {
				combined["nextLink"], _ = json.Marshal("truncated")
				break
			}
			return e
		}
		var envelope map[string]json.RawMessage
		if e = json.Unmarshal(raw, &envelope); e != nil {
			return core.Error("upstream_unavailable", "invalid ARM response")
		}
		values, ok := envelope["value"]
		if !ok {
			if isList {
				return core.Error("upstream_unavailable", "invalid ARM continuation response")
			}
			return json.Unmarshal(raw, out)
		}
		isList = true
		combined = envelope
		var batch []json.RawMessage
		if e = json.Unmarshal(values, &batch); e != nil {
			return core.Error("upstream_unavailable", "invalid ARM collection")
		}
		items = append(items, batch...)
		var next string
		_ = json.Unmarshal(envelope["nextLink"], &next)
		if len(items) > 1000 {
			items = items[:1000]
			combined["nextLink"], _ = json.Marshal("truncated")
			break
		}
		if next == "" {
			break
		}
		if len(items) == 1000 {
			break
		}
		n, e := url.Parse(next)
		if e != nil || n.Scheme != "https" || n.Host != u.Host || !strings.EqualFold(n.Path, u.Path) || n.User != nil || n.Fragment != "" || n.Query().Get("api-version") != api {
			return core.Error("upstream_unavailable", "invalid ARM continuation")
		}
		current = n.String()
	}
	combined["value"], _ = json.Marshal(items)
	raw, e := json.Marshal(combined)
	if e != nil {
		return e
	}
	return json.Unmarshal(raw, out)
}
func (p *ARMProvider) read(ctx context.Context, raw string) ([]byte, error) {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.Host != "management.azure.com" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, core.Error("upstream_unavailable", "invalid ARM endpoint")
	}
	if p.credential == nil {
		return nil, core.Error("upstream_unauthorized", "Azure credential is not configured")
	}
	tok, e := p.credential.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
	if e != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, core.Error("upstream_unauthorized", "Azure authentication failed")
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	req.Header.Set("Accept", "application/json")
	client := &http.Client{Transport: core.BudgetTransport{Base: p.client().Transport}, Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// #nosec G704 -- Exact HTTPS ARM origin checked above; get binds continuation paths and this client rejects redirects.
	resp, e := client.Do(req)
	if e != nil {
		return nil, core.SafeError(e)
	}
	defer func() { _ = resp.Body.Close() }()
	providerFailure := func(base error) error {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		headers := map[string]string{}
		for k, v := range resp.Header {
			if len(v) > 0 {
				headers[k] = v[0]
			}
		}
		return core.ParseProviderError(resp.StatusCode, headers, b, base)
	}
	switch resp.StatusCode {
	case 401:
		return nil, providerFailure(core.Error("upstream_unauthorized", "Azure authentication failed"))
	case 403:
		return nil, providerFailure(core.Error("upstream_forbidden", "Azure authorization failed"))
	case 404:
		return nil, providerFailure(core.Error("not_found", "Azure resource was not found"))
	case 429:
		return nil, providerFailure(core.Error("rate_limited", "Azure request was rate limited"))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, providerFailure(core.Error("upstream_unavailable", "Azure request failed"))
	}
	b, e := io.ReadAll(resp.Body)
	if e != nil {
		return nil, core.SafeError(e)
	}
	return b, nil
}
