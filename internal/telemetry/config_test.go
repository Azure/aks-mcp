package telemetry

import "testing"

func TestConfigIsOptInAndContainsNoIdentity(t *testing.T) {
	c := NewConfig("aks-mcp", "v1")
	if !c.Enabled || c.HasOTLP() {
		t.Fatalf("unexpected default telemetry state: %+v", c)
	}
	if c.OTLPEndpoint != "" {
		t.Fatal("default endpoint is not empty")
	}
}
func TestEndpointValidation(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		insecure bool
		ok       bool
	}{
		{"localhost:4317", true, true}, {"collector.example", true, true}, {"https://collector.example:4317", false, true}, {"http://127.0.0.1:4317", true, true}, {"http://collector.example:4317", true, true}, {"ftp://collector:4317", false, false},
	} {
		_, insecure, err := endpointFor(tc.raw)
		if (err == nil) != tc.ok || err == nil && insecure != tc.insecure {
			t.Errorf("endpoint %q: insecure=%v err=%v", tc.raw, insecure, err)
		}
	}
}
func TestSetOTLPEndpoint(t *testing.T) {
	c := NewConfig("test", "v1")
	c.SetOTLPEndpoint("localhost:4317")
	if !c.HasOTLP() {
		t.Fatal("endpoint did not enable OTLP")
	}
	c.Enabled = false
	if c.HasOTLP() {
		t.Fatal("disabled telemetry still enabled")
	}
}
