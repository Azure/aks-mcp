package core

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRegisterConcurrentCallsDoNotCrossResults(t *testing.T) {
	rt, err := NewRuntime(testSettings())
	if err != nil {
		t.Fatal(err)
	}
	type input struct {
		Cluster string `json:"cluster"`
		Fail    bool   `json:"fail,omitempty"`
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	if err := Register[input, string](s, rt, "aks_cluster_get", "aks", "test", func(_ context.Context, in input) (Result[string], error) {
		if in.Fail {
			return Result[string]{}, Error("invalid_argument", "expected failure")
		}
		return Success("success"), nil
	}); err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "client"}, nil)
	ct, st := mcp.NewInMemoryTransports()
	ss, err := s.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cs.Close() }()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failures []string
	for i := 0; i < 40; i++ {
		fail := i%2 == 0
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "aks_inspect", Arguments: map[string]any{"action": "cluster_get", "cluster": "prod", "fail": fail}})
			if e != nil {
				mu.Lock()
				failures = append(failures, e.Error())
				mu.Unlock()
				return
			}
			if fail && !r.IsError || !fail && r.IsError {
				mu.Lock()
				failures = append(failures, fmt.Sprintf("fail=%v result=%+v", fail, r))
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(failures) != 0 {
		t.Fatalf("concurrent calls crossed results: %v", failures)
	}
}
