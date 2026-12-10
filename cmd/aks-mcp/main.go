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
	"strings"
	"syscall"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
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
	toolsets := f.String("toolsets", "", "Comma-separated toolsets; default aks,kubernetes,monitor")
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
		_, err := fmt.Fprintln(stdout, "aks-mcp", version.GetVersion())
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	if _, present := os.LookupEnv("USE_LEGACY_TOOLS"); present {
		return fmt.Errorf("USE_LEGACY_TOOLS was removed; migrate to typed diagnostic tools (docs/design/aks-mcp-vnext.md)")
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
	cfg, err := core.LoadSettings(*path)
	if err != nil {
		return err
	}
	f.Visit(func(flag *flag.Flag) {
		if flag.Name == "access-level" {
			cfg.AccessLevel = *level
		}
	})
	if *toolsets != "" {
		cfg.Toolsets = strings.Split(*toolsets, ",")
		for i := range cfg.Toolsets {
			cfg.Toolsets[i] = strings.TrimSpace(cfg.Toolsets[i])
		}
		if err = cfg.Normalize(); err != nil {
			return err
		}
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
