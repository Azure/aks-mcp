package core

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

type callKey struct{}
type mutationDispatchKey struct{}
type mutationDispatch struct {
	mu   sync.Mutex
	sent bool
}

func allowMutationDispatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, mutationDispatchKey{}, &mutationDispatch{})
}
func takeMutationDispatch(ctx context.Context) error {
	p, ok := ctx.Value(mutationDispatchKey{}).(*mutationDispatch)
	if !ok {
		return Error("scope_denied", "writes are only permitted in the durable dispatch phase")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sent {
		return Error("mutation_retry_denied", "mutation requests are never automatically repeated")
	}
	p.sent = true
	return nil
}

type callState struct {
	mu        sync.Mutex
	requests  int
	slots     chan struct{}
	operation string
}

func WithBudget(ctx context.Context, operation string) context.Context {
	return context.WithValue(ctx, callKey{}, &callState{slots: make(chan struct{}, 4), operation: operation})
}
func TakeRequest(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	b, ok := ctx.Value(callKey{}).(*callState)
	if !ok {
		return Error("internal_error", "provider request requires an operation budget")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.requests >= 20 {
		return Error("budget_exceeded", "provider request budget exhausted")
	}
	b.requests++
	return nil
}

// BudgetTransport bounds business API requests; authentication uses its own trusted client.
type BudgetTransport struct{ Base http.RoundTripper }

func (t BudgetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if e := TakeRequest(req.Context()); e != nil {
		return nil, e
	}
	b := req.Context().Value(callKey{}).(*callState)
	safeRead := req.Method == http.MethodGet || req.Method == http.MethodHead
	// Only the two fixed Azure query actions use POST for reads. Unknown
	// operations and other POST requests require a dispatch permit. PUT/PATCH/DELETE
	// always require a durable dispatch permit, even under a readonly budget.
	if req.Method == http.MethodPost {
		op, known := Operations[b.operation]
		safeRead = known && op.Access == "readonly" &&
			(b.operation == "aks_control_plane_logs_get" || b.operation == "aks_app_telemetry_get")
	}
	if !safeRead {
		if e := takeMutationDispatch(req.Context()); e != nil {
			return nil, e
		}
	}
	select {
	case b.slots <- struct{}{}:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	base := t.Base
	// Provider injection may already carry the shared transport. Apply the same
	// budget and mutation permit exactly once per outbound network attempt.
	for {
		switch inner := base.(type) {
		case BudgetTransport:
			base = inner.Base
		case *BudgetTransport:
			base = inner.Base
		default:
			goto unwrapped
		}
	}
unwrapped:
	if base == nil {
		base = http.DefaultTransport
	}
	response, err := base.RoundTrip(req)
	if err != nil {
		<-b.slots
		return nil, err
	}
	response.Body = &boundedBody{body: response.Body, remaining: 4 << 20, release: func() { <-b.slots }}
	return response, nil
}

type boundedBody struct {
	body      io.ReadCloser
	remaining int
	once      sync.Once
	release   func()
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		var extra [1]byte
		n, e := b.body.Read(extra[:])
		if n > 0 {
			return 0, Error("budget_exceeded", "provider response exceeds the byte budget")
		}
		return 0, e
	}
	if len(p) > b.remaining {
		p = p[:b.remaining]
	}
	n, e := b.body.Read(p)
	b.remaining -= n
	return n, e
}
func (b *boundedBody) Close() error { e := b.body.Close(); b.once.Do(b.release); return e }
func HTTPClient() *http.Client {
	return &http.Client{Transport: BudgetTransport{}, Timeout: 60 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
}

func mutationDispatched(ctx context.Context) bool {
	p, ok := ctx.Value(mutationDispatchKey{}).(*mutationDispatch)
	if !ok {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent
}

// DispatchGadget gates the non-HTTP capture lifecycle under durable intent.
// Port-forward requests consume request budget separately; they are not new writes.
func DispatchGadget(ctx context.Context) error {
	b, ok := ctx.Value(callKey{}).(*callState)
	if !ok || (b.operation != "gadget_run" && b.operation != "gadget_start" && b.operation != "gadget_stop") {
		return Error("scope_denied", "capture dispatch requires a gadget mutation")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return takeMutationDispatch(ctx)
}
