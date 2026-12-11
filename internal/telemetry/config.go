package telemetry

// Config contains only explicitly supplied OpenTelemetry settings. No machine
// identity, Application Insights key, or implicit exporter is used.
type Config struct {
	Enabled        bool
	OTLPEndpoint   string
	ServiceName    string
	ServiceVersion string
}

func NewConfig(serviceName, serviceVersion string) *Config {
	return &Config{Enabled: true, ServiceName: serviceName, ServiceVersion: serviceVersion}
}
func (c *Config) HasOTLP() bool                   { return c != nil && c.Enabled && c.OTLPEndpoint != "" }
func (c *Config) SetOTLPEndpoint(endpoint string) { c.OTLPEndpoint = endpoint }
