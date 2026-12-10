package core

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type mutationTestTransport func(*http.Request) (*http.Response, error)

func (f mutationTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestMutationTransportEnforcesDispatchBoundary(t *testing.T) {
	calls := 0
	base := mutationTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
	})
	transport := BudgetTransport{Base: BudgetTransport{Base: base}}
	run := func(ctx context.Context, method string) error {
		req, _ := http.NewRequestWithContext(ctx, method, "https://api.loganalytics.io/fixed", nil)
		r, e := transport.RoundTrip(req)
		if r != nil {
			_ = r.Body.Close()
		}
		return e
	}
	ctx := WithBudget(context.Background(), "k8s_scale")
	if e := run(ctx, http.MethodPatch); e == nil || calls != 0 {
		t.Fatal("preflight wrote", e, calls)
	}
	dispatch := allowMutationDispatch(ctx)
	if e := run(dispatch, http.MethodGet); e != nil {
		t.Fatal(e)
	}
	if mutationDispatched(dispatch) {
		t.Fatal("read consumed write permit")
	}
	if e := run(dispatch, http.MethodPatch); e != nil || calls != 2 {
		t.Fatal(e, calls)
	}
	if e := run(dispatch, http.MethodPatch); e == nil || calls != 2 {
		t.Fatal("mutation retried", e, calls)
	}
	for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodDelete} {
		if e := run(WithBudget(context.Background(), "aks_cluster_get"), method); e == nil || calls != 2 {
			t.Fatal("readonly budget wrote", method, e, calls)
		}
	}
	if e := run(WithBudget(context.Background(), "aks_control_plane_logs_get"), http.MethodPost); e != nil || calls != 3 {
		t.Fatal("readonly query POST blocked", e, calls)
	}
}
