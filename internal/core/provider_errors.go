package core

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// ProviderErrorDetails contains a bounded, safe projection of a provider
// failure. It deliberately excludes provider response bodies and messages.
type ProviderErrorDetails struct {
	ProviderCode  string `json:"provider_code,omitempty"`
	HTTPStatus    int    `json:"http_status,omitempty"`
	RequestID     string `json:"request_id,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	Hint          string `json:"hint,omitempty"`
}

var providerCodePattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,96}$`)

// Azure request IDs are UUID-shaped, but the service does not promise a
// particular UUID version or variant. Keep the shape check broad enough for
// all Azure-generated IDs while still rejecting arbitrary text.
var providerIDPattern = regexp.MustCompile(`^[A-Fa-f0-9]{8}-[A-Fa-f0-9]{4}-[A-Fa-f0-9]{4}-[A-Fa-f0-9]{4}-[A-Fa-f0-9]{12}$`)

func (d ProviderErrorDetails) Summary() string {
	parts := []string{}
	if d.ProviderCode != "" {
		parts = append(parts, "provider="+d.ProviderCode)
	}
	if d.HTTPStatus > 0 {
		parts = append(parts, "http="+strconv.Itoa(d.HTTPStatus))
	}
	if d.RequestID != "" {
		parts = append(parts, "request_id="+d.RequestID)
	}
	if d.CorrelationID != "" {
		parts = append(parts, "correlation_id="+d.CorrelationID)
	}
	if d.Hint != "" {
		parts = append(parts, d.Hint)
	}
	return strings.Join(parts, ", ")
}

// ErrorDetails extracts a sanitized copy from a ToolError.
func ErrorDetails(err error) *ProviderErrorDetails {
	var te *ToolError
	if errors.As(err, &te) && te != nil && te.Details != nil {
		if !ValidProviderErrorDetails(te.Details) {
			return nil
		}
		copy := *te.Details
		copy.Hint = ProviderHint(copy.ProviderCode, copy.HTTPStatus)
		return &copy
	}
	return nil
}

func ValidProviderErrorDetails(d *ProviderErrorDetails) bool {
	if d == nil {
		return true
	}
	if d.ProviderCode != "" && !providerCodePattern.MatchString(d.ProviderCode) {
		return false
	}
	if d.HTTPStatus != 0 && (d.HTTPStatus < 100 || d.HTTPStatus > 599) {
		return false
	}
	if d.RequestID != "" && !providerIDPattern.MatchString(d.RequestID) {
		return false
	}
	if d.CorrelationID != "" && !providerIDPattern.MatchString(d.CorrelationID) {
		return false
	}
	if len(d.Hint) > 96 || strings.ContainsAny(d.Hint, "\r\n\x00") {
		return false
	}
	return d.Hint == "" || d.Hint == ProviderHint(d.ProviderCode, d.HTTPStatus)
}

// providerError creates a safe ToolError with allowlisted provider metadata.
func providerError(code string, status int, requestID, correlationID string, base error) error {
	if !providerCodePattern.MatchString(code) {
		code = "unknown"
	}
	if status != 0 && (status < 100 || status > 599) {
		status = 0
	}
	if !providerIDPattern.MatchString(requestID) {
		requestID = ""
	}
	if !providerIDPattern.MatchString(correlationID) {
		correlationID = ""
	}
	hint := ProviderHint(code, status)
	var codeBase, message string
	var te *ToolError
	if errors.As(base, &te) && te != nil {
		codeBase, message = te.Code, te.Message
	}
	if codeBase == "" {
		codeBase = "upstream_unavailable"
	}
	if message == "" {
		message = "provider request failed"
	}
	return &ToolError{Code: codeBase, Message: message, Details: &ProviderErrorDetails{ProviderCode: code, HTTPStatus: status, RequestID: requestID, CorrelationID: correlationID, Hint: hint}}
}

// ProviderHint maps only stable classes to an operator action.
func ProviderHint(code string, status int) string {
	l := strings.ToLower(code)
	switch {
	case status == 401 || status == 403 || strings.Contains(l, "authorization") || strings.Contains(l, "permission"):
		return "check Azure identity and role assignment"
	case status == 429 || strings.Contains(l, "quota") || strings.Contains(l, "thrott"):
		return "check regional quota and retry after the service limit clears"
	case strings.Contains(l, "sku") || strings.Contains(l, "vm_size"):
		return "check SKU availability and region support"
	case strings.Contains(l, "policy"):
		return "check Azure Policy assignments and required tags"
	case status == 409:
		return "check for another operation on the resource"
	case status >= 400 && status < 500:
		return "check the configured profile and resource preconditions"
	default:
		return "check Azure service health and retry only when the operation outcome is known"
	}
}

// ParseProviderError projects common Azure response metadata without retaining
// the response body. It is safe to call with an empty body.
func ParseProviderError(status int, headers map[string]string, body []byte, base error) error {
	code := ""
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
		Code       string `json:"code"`
		Properties struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"properties"`
	}
	if len(body) <= 64<<10 && json.Unmarshal(body, &envelope) == nil {
		code = envelope.Error.Code
		if code == "" {
			code = envelope.Properties.Error.Code
		}
		if code == "" {
			code = envelope.Code
		}
	}
	requestID := ""
	correlationID := ""
	for k, v := range headers {
		switch strings.ToLower(k) {
		case "x-ms-request-id", "x-request-id":
			requestID = v
		case "x-ms-correlation-request-id", "x-ms-correlation-id":
			correlationID = v
		}
	}
	return providerError(code, status, requestID, correlationID, base)
}

func (d ProviderErrorDetails) String() string { return d.Summary() }
