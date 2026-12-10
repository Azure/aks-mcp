package core

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"
)

type callKey struct{}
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
	select {
	case b.slots <- struct{}{}:
	case <-req.Context().Done():
		return nil, req.Context().Err()
	}
	base := t.Base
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
