package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Azure/aks-mcp/internal/server"
	"github.com/Azure/aks-mcp/internal/telemetry"
	"github.com/Azure/aks-mcp/internal/version"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(args []string, stdout, stderr io.Writer) error {
	f := flag.NewFlagSet("aks-mcp", flag.ContinueOnError)
	f.SetOutput(stderr)
	path := f.String("config", "", "Path to trusted target configuration (JSON)")
	components := f.String("enabled-components", "", "Comma-separated components (empty means all): aks,kubernetes,monitor,advisor,detectors,fleet,gadget")
	namespaces := f.String("allow-namespaces", "", "Allowed Kubernetes namespaces or anchored patterns (empty means no additional restriction)")
	resourceID := f.String("default-aks-resource-id", "", "Default AKS resource ID; without --config falls back to AZURE_AKS_RESOURCE_ID")
	timeout := f.Int("timeout", 600, "Tool execution timeout in seconds")
	transport := f.String("transport", "stdio", "Transport (stdio only)")
	level := f.String("access-level", "readonly", "Maximum access: readonly, readwrite, admin")
	logLevel := f.String("log-level", "info", "Logging level: debug, info, warn, error")
	otlp := f.String("otlp-endpoint", "", "Optional trusted OpenTelemetry endpoint")
	showVersion := f.Bool("version", false, "Print version and exit")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		info := version.GetVersionInfo()
		_, err := fmt.Fprintf(stdout, "aks-mcp version %s\nGit commit: %s\nGit tree state: %s\nGo version: %s\nPlatform: %s\n", info["version"], info["gitCommit"], info["gitTreeState"], info["goVersion"], info["platform"])
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if *transport != "stdio" {
		return fmt.Errorf("only local stdio transport is supported")
	}
	if *level != "readonly" && *level != "readwrite" && *level != "admin" {
		return fmt.Errorf("access-level must be readonly, readwrite, or admin")
	}
	var sl slog.Level
	if err := sl.UnmarshalText([]byte(*logLevel)); err != nil {
		return fmt.Errorf("invalid log level")
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: sl})))
	opts := startupOptions{path: *path, components: *components, namespaces: *namespaces, resourceID: *resourceID, timeout: *timeout, level: *level, explicit: map[string]bool{}}
	f.Visit(func(flag *flag.Flag) { opts.explicit[flag.Name] = true })
	cfg, err := loadStartupSettings(opts)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	// Operational traces are opt-in. Tool payloads are never exported.
	if *otlp != "" {
		tc := telemetry.NewConfig("aks-mcp", version.GetVersion())
		tc.SetOTLPEndpoint(*otlp)
		ts := telemetry.NewService(tc)
		if err = ts.Initialize(ctx); err != nil {
			return fmt.Errorf("could not initialize telemetry")
		}
		defer func() {
			shutdown, c := context.WithTimeout(context.Background(), 5*time.Second)
			defer c()
			_ = ts.Shutdown(shutdown)
		}()
	}
	service, err := server.New(cfg, nil)
	if err != nil {
		return err
	}
	defer func() { _ = service.Close() }()
	return service.Run(ctx)
}
