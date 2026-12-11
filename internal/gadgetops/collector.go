package gadgetops

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	api "github.com/inspektor-gadget/inspektor-gadget/pkg/gadget-service/api"
	"google.golang.org/grpc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// CaptureSpec is deliberately a closed capture request. Args, endpoints and
// gadget instance IDs are intentionally absent from this type.
type CaptureSpec struct {
	RuntimeNamespace string
	Namespace        string
	Pod              string
	Container        string
	Node             string
	Image            string
	Params           map[string]string
	Duration         time.Duration
}

type PreparedCapture interface {
	Run(context.Context, func([]byte)) error
	Close() error
}
type Collector interface {
	Prepare(context.Context, core.ClusterTarget, CaptureSpec) (PreparedCapture, error)
}
type resolveConfig func(context.Context, core.ClusterTarget) (*rest.Config, error)

type collector struct {
	resolve resolveConfig
	dial    dialer
}
type dialer func(context.Context, *rest.Config, string) (*grpc.ClientConn, error)

func NewCollector(resolve func(context.Context, core.ClusterTarget) (*rest.Config, error)) Collector {
	return &collector{resolve: resolve, dial: defaultDial}
}

var imageName = regexp.MustCompile(`^ghcr\.io/inspektor-gadget/[A-Za-z0-9._/-]+$`)
var paramName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

func (c *collector) Prepare(ctx context.Context, target core.ClusterTarget, spec CaptureSpec) (PreparedCapture, error) {
	if c == nil || c.resolve == nil {
		return nil, core.Error("capability_unavailable", "Gadget Kubernetes connection is unavailable")
	}
	if strings.TrimSpace(spec.RuntimeNamespace) == "" || strings.TrimSpace(spec.Image) == "" || !imageName.MatchString(spec.Image) {
		return nil, core.Invalid("invalid gadget capture")
	}
	if spec.Duration < time.Second || spec.Duration > 5*time.Minute {
		return nil, core.Invalid("gadget duration must be between 1s and 5m")
	}
	if len(spec.Params) > 32 {
		return nil, core.Invalid("too many gadget parameters")
	}
	for k, v := range spec.Params {
		if !paramName.MatchString(k) || len(v) > 256 {
			return nil, core.Invalid("invalid gadget parameter")
		}
	}
	cfg, err := c.resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, core.Error("capability_unavailable", "Gadget Kubernetes connection is unavailable")
	}
	client, err := kubernetes.NewForConfig(rest.CopyConfig(cfg))
	if err != nil {
		return nil, core.Error("upstream_unavailable", "Gadget Kubernetes client could not be initialized")
	}
	pods, err := client.CoreV1().Pods(spec.RuntimeNamespace).List(ctx, metav1.ListOptions{LabelSelector: "k8s-app=gadget"})
	if err != nil {
		return nil, core.SafeError(err)
	}
	selected := make([]podRef, 0, 4)
	for _, p := range pods.Items {
		if p.Spec.NodeName == "" || (spec.Node != "" && p.Spec.NodeName != spec.Node) {
			continue
		}
		if spec.Pod != "" && p.Name != spec.Pod {
			continue
		}
		selected = append(selected, podRef{name: p.Name, node: p.Spec.NodeName})
	}
	if spec.Pod != "" && len(selected) == 0 {
		return nil, core.Error("not_found", "Gadget runtime pod was not found")
	}
	if len(selected) == 0 {
		return nil, core.Error("capability_unavailable", "Gadget runtime is not ready")
	}
	if len(selected) > 4 {
		return nil, core.Error("budget_exceeded", "Gadget capture selects too many nodes")
	}
	return &capture{cfg: cfg, runtimeNamespace: spec.RuntimeNamespace, image: spec.Image, params: clone(spec.Params), duration: spec.Duration, pods: selected, dial: c.dial}, nil
}

type podRef struct{ name, node string }

func clone(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func defaultDial(ctx context.Context, cfg *rest.Config, _ string) (*grpc.ClientConn, error) {
	// The address is supplied by the narrowly scoped port-forward dialer in
	// production. Keeping this fallback unavailable prevents accidental direct
	// connections to arbitrary endpoints when that dialer is not installed.
	_ = cfg
	return nil, core.Error("capability_unavailable", "Gadget port-forward transport is unavailable")
}

type capture struct {
	cfg                     *rest.Config
	runtimeNamespace, image string
	params                  map[string]string
	duration                time.Duration
	pods                    []podRef
	dial                    dialer
	mu                      sync.Mutex
	conns                   []*grpc.ClientConn
}

func (x *capture) Run(ctx context.Context, emit func([]byte)) error {
	if emit == nil {
		return core.Invalid("gadget output callback is required")
	}
	runCtx, cancel := context.WithTimeout(ctx, x.duration)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, len(x.pods))
	for _, p := range x.pods {
		p := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := x.runPod(runCtx, p, emit); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && err != context.Canceled && err != io.EOF {
			return core.SafeError(err)
		}
	}
	return nil
}
func (x *capture) runPod(ctx context.Context, p podRef, emit func([]byte)) error {
	conn, err := x.dial(ctx, x.cfg, p.name)
	if err != nil {
		return err
	}
	x.mu.Lock()
	x.conns = append(x.conns, conn)
	x.mu.Unlock()
	defer conn.Close()
	stream, err := api.NewGadgetManagerClient(conn).RunGadget(ctx)
	if err != nil {
		return err
	}
	req := &api.GadgetControlRequest{Event: &api.GadgetControlRequest_RunRequest{RunRequest: &api.GadgetRunRequest{ImageName: x.image, ParamValues: clone(x.params), Version: api.VersionGadgetInfo, Timeout: x.duration.Nanoseconds(), Args: []string{}}}}
	if err = stream.Send(req); err != nil {
		return err
	}
	if err = stream.CloseSend(); err != nil {
		return err
	}
	for {
		ev, err := stream.Recv()
		if err != nil {
			return err
		}
		if len(ev.GetPayload()) > 256*1024 {
			return fmt.Errorf("gadget event exceeds limit")
		}
		if ev.GetType() == api.EventTypeGadgetInfo {
			continue
		}
		if !json.Valid(ev.GetPayload()) {
			continue
		}
		emit(ev.GetPayload())
	}
}
func (x *capture) Close() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, c := range x.conns {
		_ = c.Close()
	}
	x.conns = nil
	return nil
}
