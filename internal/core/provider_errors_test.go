package core

import (
	"errors"
	"strings"
	"testing"
)

func TestParseProviderErrorProjectsSafeDetails(t *testing.T) {
	err := ParseProviderError(400, map[string]string{"x-ms-request-id": "01234567-89ab-cdef-0123-456789abcdef"}, []byte(`{"error":{"code":"QuotaExceeded","message":"secret token should not escape"}}`), Error("upstream_rejected", "Azure rejected the resource change"))
	var te *ToolError
	if !errors.As(err, &te) || te.Details == nil {
		t.Fatalf("missing details: %v", err)
	}
	if te.Details.ProviderCode != "QuotaExceeded" || te.Details.HTTPStatus != 400 || te.Details.RequestID == "" || te.Details.Hint == "" {
		t.Fatalf("unexpected details: %+v", te.Details)
	}
	if te.Details.String() == "" || te.Error() == "" {
		t.Fatal("details should have a safe summary")
	}
	if got := te.Error(); got == "" || containsAny(got, "secret token", "message") {
		t.Fatalf("provider body leaked: %s", got)
	}
}

func containsAny(s string, values ...string) bool {
	for _, v := range values {
		if strings.Contains(s, v) {
			return true
		}
	}
	return false
}

func TestProviderDetailsRejectUnsafeMetadata(t *testing.T) {
	for _, details := range []*ProviderErrorDetails{
		{ProviderCode: "secret with spaces"}, {HTTPStatus: 600}, {HTTPStatus: 99}, {RequestID: "0123456789abcdef"},
		{CorrelationID: "unsafe\nheader"}, {ProviderCode: "Known", HTTPStatus: 400, Hint: "arbitrary secret hint"},
	} {
		err := &ToolError{Code: "upstream_unavailable", Message: "provider request failed", Details: details}
		if ValidProviderErrorDetails(details) || ErrorDetails(err) != nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unsafe metadata accepted", err)
		}
	}
	err := ParseProviderError(999, map[string]string{"x-ms-request-id": "secret-token"}, []byte(`{"error":{"code":"bad code","message":"secret-body"}}`), Error("upstream_unavailable", "request failed"))
	details := ErrorDetails(err)
	if details == nil || details.HTTPStatus != 0 || details.RequestID != "" || details.ProviderCode != "unknown" || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	nested := ParseProviderError(200, nil, []byte(`{"properties":{"provisioningState":"Failed","error":{"code":"SkuNotAvailable","message":"secret-body"}}}`), Error("operation_failed", "operation failed"))
	if got := ErrorDetails(nested); got == nil || got.ProviderCode != "SkuNotAvailable" || !strings.Contains(got.Hint, "SKU") {
		t.Fatal(nested)
	}
}
