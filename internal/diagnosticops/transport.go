package diagnosticops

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
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

func request(ctx context.Context, cred azcore.TokenCredential, method, raw string) (map[string]any, error) {
	if cred == nil {
		return nil, core.Error("upstream_unavailable", "Azure credential is not configured")
	}
	u, e := url.Parse(raw)
	if method != "GET" || e != nil || u.User != nil || u.Fragment != "" || u.Scheme != "https" || u.Host != "management.azure.com" {
		return nil, core.Error("invalid_argument", "invalid Azure endpoint")
	}
	tok, e := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
	if e != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, core.Error("upstream_unauthorized", "Azure authentication failed")
	}
	req, e := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	req.Header.Set("Accept", "application/json")
	// #nosec G704 -- Exact HTTPS ARM host validated above; HTTPClient rejects redirects.
	resp, e := core.HTTPClient().Do(req)
	if e != nil {
		return nil, core.SafeError(e)
	}
	defer func() { _ = resp.Body.Close() }()
	body, e := io.ReadAll(resp.Body)
	if e != nil {
		return nil, e
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, core.ParseProviderError(resp.StatusCode, headerMap(resp.Header), body, statusError(resp.StatusCode))
	}
	var out map[string]any
	if e = json.Unmarshal(body, &out); e != nil {
		return nil, core.Error("upstream_unavailable", "Azure returned invalid JSON")
	}
	return out, nil
}
func requestBody(ctx context.Context, cred azcore.TokenCredential, host, scope, path string, body any) (map[string]any, error) {
	if cred == nil {
		return nil, core.Error("upstream_unavailable", "Azure credential is not configured")
	}
	if host != "api.loganalytics.io" && host != "api.applicationinsights.io" {
		return nil, core.Error("invalid_argument", "invalid Azure service")
	}
	if scope != "https://"+host || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, core.Invalid("invalid Azure query endpoint")
	}
	tok, e := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope + "/.default"}})
	if e != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, core.Error("upstream_unauthorized", "Azure authentication failed")
	}
	b, e := json.Marshal(body)
	if e != nil {
		return nil, e
	}
	u := &url.URL{Scheme: "https", Host: host, Path: path}
	req, e := http.NewRequestWithContext(ctx, "POST", u.String(), strings.NewReader(string(b)))
	if e != nil {
		return nil, e
	}
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	req.Header.Set("Content-Type", "application/json")
	// #nosec G704 -- Host is one of two fixed Azure services; structured path cannot replace it and redirects are disabled.
	resp, e := core.HTTPClient().Do(req)
	if e != nil {
		return nil, core.SafeError(e)
	}
	defer func() { _ = resp.Body.Close() }()
	rawBody, e := io.ReadAll(resp.Body)
	if e != nil {
		return nil, e
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, core.ParseProviderError(resp.StatusCode, headerMap(resp.Header), rawBody, statusError(resp.StatusCode))
	}
	var out map[string]any
	if e = json.Unmarshal(rawBody, &out); e != nil {
		return nil, core.Error("upstream_unavailable", "Azure returned invalid JSON")
	}
	return out, nil
}
func target(rt *core.Runtime, alias string) (core.ClusterTarget, error) {
	if alias == "" {
		return core.ClusterTarget{}, core.Invalid("cluster is required")
	}
	return rt.AzureTarget(alias)
}
func resourceURL(t core.ClusterTarget, suffix string) string {
	return "https://management.azure.com" + strings.TrimSuffix(t.ResourceID, "/") + suffix
}
func arr(v any) []map[string]any {
	a, _ := v.([]any)
	out := make([]map[string]any, 0, len(a))
	for _, x := range a {
		if m, ok := x.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
func str(v any) string { s, _ := v.(string); return s }
func startEndJSON(start, end time.Time) string {
	return start.Format(time.RFC3339) + "/" + end.Format(time.RFC3339)
}

// collection follows only continuation links for the same fixed resource path.
// A bounded partial collection never masquerades as a complete inventory.
func collection(ctx context.Context, cred azcore.TokenCredential, raw string) ([]map[string]any, bool, error) {
	base, err := url.Parse(raw)
	if err != nil {
		return nil, false, err
	}
	items := []map[string]any{}
	for {
		v, e := request(ctx, cred, "GET", raw)
		if e != nil {
			var te *core.ToolError
			if len(items) > 0 && errors.As(e, &te) && te.Code == "budget_exceeded" {
				return items, true, nil
			}
			return nil, false, e
		}
		batch, ok := v["value"].([]any)
		if !ok {
			return nil, false, core.Error("upstream_unavailable", "invalid Azure collection")
		}
		for _, x := range batch {
			if m, ok := x.(map[string]any); ok {
				items = append(items, m)
			}
		}
		next := str(v["nextLink"])
		if len(items) > 1000 {
			return items[:1000], true, nil
		}
		if next == "" {
			return items, false, nil
		}
		if len(items) == 1000 {
			return items, true, nil
		}
		n, e := url.Parse(next)
		if e != nil || n.Scheme != "https" || n.Host != base.Host || !strings.EqualFold(n.Path, base.Path) || n.User != nil || n.Fragment != "" || n.Query().Get("api-version") != base.Query().Get("api-version") {
			return nil, false, core.Error("upstream_unavailable", "invalid provider continuation")
		}
		raw = next
	}
}
func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func stamp(v any) time.Time    { t, _ := time.Parse(time.RFC3339Nano, str(v)); return t }
func armURL(id, version string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(id), "/subscriptions/") || strings.ContainsAny(id, "?#%\\\r\n") || strings.Contains(id, "..") {
		return "", core.Error("upstream_unavailable", "invalid bound resource ID")
	}
	parsed, e := arm.ParseResourceID(id)
	if e != nil || parsed.SubscriptionID == "" || parsed.ResourceGroupName == "" || (!strings.EqualFold(parsed.ResourceType.String(), "Microsoft.Insights/components") && !strings.EqualFold(parsed.ResourceType.String(), "Microsoft.OperationalInsights/workspaces")) {
		return "", core.Error("upstream_unavailable", "invalid diagnostic resource type")
	}
	return "https://management.azure.com" + strings.TrimSuffix(id, "/") + "?api-version=" + version, nil
}

func statusError(status int) error {
	switch status {
	case 401:
		return core.Error("upstream_unauthorized", "Azure authentication failed")
	case 403:
		return core.Error("upstream_forbidden", "Azure authorization failed")
	case 404:
		return core.Error("not_found", "Azure resource was not found")
	case 429:
		return core.Error("rate_limited", "Azure request was rate limited")
	}
	return core.Error("upstream_unavailable", "Azure request failed")
}

func headerMap(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}
