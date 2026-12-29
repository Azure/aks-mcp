package kubeops

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

type connectionsKey struct{}
type callConnections struct {
	mu      sync.Mutex
	clients map[string]clients
}

// Each invocation gets fresh connection material. The same client is retained
// through mutation preflight and dispatch: neither a refresh nor automatic retry
// may silently redirect a write to a different cluster generation.
func withConnections[I, O any](handler func(context.Context, I) (core.Result[O], error)) func(context.Context, I) (core.Result[O], error) {
	return func(ctx context.Context, in I) (core.Result[O], error) {
		return handler(context.WithValue(ctx, connectionsKey{}, &callConnections{clients: map[string]clients{}}), in)
	}
}

func (s *service) connection(ctx context.Context, alias string) (clients, error) {
	target, err := s.rt.Target(alias)
	if err != nil {
		return clients{}, err
	}
	switch target.KubernetesMode() {
	case "disabled":
		return clients{}, core.Error("capability_unavailable", "Kubernetes access is disabled for this target")
	case "kubeconfig":
		c := s.clients[alias]
		return c, c.err
	}
	if s.resolve == nil {
		return clients{}, core.Error("capability_unavailable", "AKS connection resolver is not configured")
	}
	call, ok := ctx.Value(connectionsKey{}).(*callConnections)
	if !ok {
		return clients{}, core.Error("internal_error", "Kubernetes connection requires a tool invocation")
	}
	call.mu.Lock()
	defer call.mu.Unlock()
	if c, ok := call.clients[alias]; ok {
		return c, c.err
	}
	cfg, err := s.resolve(ctx, target)
	if err != nil {
		return clients{}, err
	}
	c, err := makeClients(cfg, s.rt.Settings().TimeoutSeconds)
	if err != nil {
		return clients{}, core.Error("upstream_rejected", "AKS Kubernetes client could not be initialized")
	}
	call.clients[alias] = c
	return c, nil
}

func makeClients(config *rest.Config, timeoutSeconds int) (clients, error) {
	if config == nil {
		return clients{}, core.Error("capability_unavailable", "Kubernetes connection is unavailable")
	}
	config = rest.CopyConfig(config)
	config.Timeout = time.Duration(timeoutSeconds) * time.Second
	config.Wrap(func(base http.RoundTripper) http.RoundTripper { return core.BudgetTransport{Base: base} })
	httpClient, err := rest.HTTPClientFor(config)
	if err != nil {
		return clients{}, err
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c := clients{}
	c.dynamic, err = dynamic.NewForConfigAndClient(config, httpClient)
	if err == nil {
		c.typed, err = kubernetes.NewForConfigAndClient(config, httpClient)
	}
	return c, err
}
