package gadgetops

import (
	"context"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"k8s.io/client-go/rest"
)

func TestPrepareRejectsOpenEndedCaptureBeforeResolvingCluster(t *testing.T) {
	called := false
	c := &collector{resolve: func(context.Context, core.ClusterTarget) (*rest.Config, error) { called = true; return nil, nil }}
	_, err := c.Prepare(context.Background(), core.ClusterTarget{}, CaptureSpec{RuntimeNamespace: "gadget", Image: "docker.io/example/anything", Duration: time.Second})
	if err == nil || called {
		t.Fatalf("expected closed image validation before cluster access, err=%v called=%v", err, called)
	}
}

func TestPrepareBoundsDurationAndParameters(t *testing.T) {
	c := &collector{resolve: func(context.Context, core.ClusterTarget) (*rest.Config, error) { return nil, nil }}
	for _, tc := range []CaptureSpec{
		{RuntimeNamespace: "gadget", Image: "ghcr.io/inspektor-gadget/gadget/observe_dns", Duration: 500 * time.Millisecond},
		{RuntimeNamespace: "gadget", Image: "ghcr.io/inspektor-gadget/gadget/observe_dns", Duration: 6 * time.Minute},
		{RuntimeNamespace: "gadget", Image: "ghcr.io/inspektor-gadget/gadget/observe_dns", Duration: time.Second, Params: map[string]string{"bad key": "x"}},
	} {
		if _, err := c.Prepare(context.Background(), core.ClusterTarget{}, tc); err == nil {
			t.Fatalf("expected validation failure for %+v", tc)
		}
	}
}
