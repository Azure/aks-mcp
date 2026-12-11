package telemetry

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
)

type Service struct {
	config      *Config
	provider    *trace.TracerProvider
	initialized bool
	mu          sync.Mutex
}

func NewService(config *Config) *Service { return &Service{config: config} }

func (s *Service) Initialize(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.initialized || s.config == nil || !s.config.HasOTLP() {
		return nil
	}
	endpoint, insecure, err := endpointFor(s.config.OTLPEndpoint)
	if err != nil {
		return err
	}
	options := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(endpoint)}
	if insecure {
		options = append(options, otlptracegrpc.WithInsecure())
	}
	exporter, err := otlptracegrpc.New(ctx, options...)
	if err != nil {
		return fmt.Errorf("create OTLP exporter: %w", err)
	}
	res, err := resource.New(ctx, resource.WithAttributes(attribute.String("service.name", s.config.ServiceName), attribute.String("service.version", s.config.ServiceVersion)))
	if err != nil {
		return fmt.Errorf("create telemetry resource: %w", err)
	}
	s.provider = trace.NewTracerProvider(trace.WithBatcher(exporter), trace.WithResource(res), trace.WithSampler(trace.AlwaysSample()))
	otel.SetTracerProvider(s.provider)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	s.initialized = true
	return nil
}

func endpointFor(raw string) (string, bool, error) {
	if raw == "" {
		return "", false, nil
	}
	if host, _, err := net.SplitHostPort(raw); err == nil && host != "" && !strings.ContainsAny(raw, "/?#@") {
		return raw, false, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false, fmt.Errorf("invalid OTLP endpoint")
	}
	if u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return "", false, fmt.Errorf("invalid OTLP endpoint")
	}
	if u.Scheme == "" {
		if strings.Contains(raw, "/") {
			return "", false, fmt.Errorf("invalid OTLP endpoint")
		}
		return raw, false, nil
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" {
		return "", false, fmt.Errorf("invalid OTLP endpoint")
	}
	if u.Scheme == "http" {
		return u.Host, true, nil
	}
	return u.Host, false, nil
}
func (s *Service) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.provider == nil {
		return nil
	}
	err := s.provider.Shutdown(ctx)
	s.provider = nil
	s.initialized = false
	return err
}
func (s *Service) IsInitialized() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.initialized }
