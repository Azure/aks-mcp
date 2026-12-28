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

func TestOnlyReviewedReadQueriesCanPostWithoutDispatch(t *testing.T) {
	calls := 0
	transport := BudgetTransport{Base: mutationTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	})}
	for _, op := range []string{"unknown_operation", "", "aks_cluster_get", "k8s_resources_list", "aks_cluster_start", "aks_control_plane_logs_get", "aks_app_telemetry_get"} {
		req, _ := http.NewRequestWithContext(WithBudget(context.Background(), op), http.MethodPost, "https://api.loganalytics.io/fixed", nil)
		before := calls
		res, err := transport.RoundTrip(req)
		if res != nil {
			_ = res.Body.Close()
		}
		allowed := op == "aks_control_plane_logs_get" || op == "aks_app_telemetry_get"
		if allowed {
			if err != nil || calls != before+1 {
				t.Fatalf("fixed read %s blocked: %v", op, err)
			}
		} else if err == nil || calls != before {
			t.Fatalf("uncatalogued POST %s reached transport: %v", op, err)
		}
	}
}
