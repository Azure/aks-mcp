package gadgetops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"github.com/inspektor-gadget/inspektor-gadget/pkg/datasource"
	igjson "github.com/inspektor-gadget/inspektor-gadget/pkg/datasource/formatters/json"
	api "github.com/inspektor-gadget/inspektor-gadget/pkg/gadget-service/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	v1 "k8s.io/api/core/v1"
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
type dialer func(context.Context, *rest.Config, string, string) (*grpc.ClientConn, error)

func NewCollector(resolve func(context.Context, core.ClusterTarget) (*rest.Config, error)) Collector {
	return &collector{resolve: resolve, dial: defaultDial}
}

var imageName = regexp.MustCompile(`^mcr\.microsoft\.com/oss/v2/inspektor-gadget/gadget/(trace_dns|trace_tcp|trace_open|trace_exec|trace_signal|traceloop|top_file|top_tcp|top_blockio|profile_blockio|tcpdump):v[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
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
	if len(spec.Params) > 64 {
		return nil, core.Invalid("too many gadget parameters")
	}
	totalParams := 0
	for k, v := range spec.Params {
		totalParams += len(k) + len(v)
		if !paramName.MatchString(k) || len(v) > 4096 {
			return nil, core.Invalid("invalid gadget parameter")
		}
	}
	if totalParams > 4096 {
		return nil, core.Invalid("gadget parameters exceed limit")
	}
	cfg, err := c.resolve(ctx, target)
	if err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, core.Error("capability_unavailable", "Gadget Kubernetes connection is unavailable")
	}
	readCfg := rest.CopyConfig(cfg)
	readCfg.Wrap(func(base http.RoundTripper) http.RoundTripper { return core.BudgetTransport{Base: base} })
	httpClient, err := rest.HTTPClientFor(readCfg)
	if err != nil {
		return nil, core.SafeError(err)
	}
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client, err := kubernetes.NewForConfigAndClient(readCfg, httpClient)
	if err != nil {
		return nil, core.Error("upstream_unavailable", "Gadget Kubernetes client could not be initialized")
	}
	var workloadNode string
	if spec.Pod != "" {
		if spec.Namespace == "" {
			return nil, core.Invalid("workload pod requires namespace")
		}
		w, e := client.CoreV1().Pods(spec.Namespace).Get(ctx, spec.Pod, metav1.GetOptions{})
		if e != nil {
			return nil, core.SafeError(e)
		}
		workloadNode = w.Spec.NodeName
		if workloadNode == "" {
			return nil, core.Error("capability_unavailable", "workload pod is not scheduled")
		}
		if spec.Node != "" && spec.Node != workloadNode {
			return nil, core.Error("invalid_target", "workload pod is on a different node")
		}
	}
	// Fetch a bounded superset: unready/terminating pods must not consume the
	// small selection budget. The continuation guard still prevents silent loss.
	const listCap int64 = 100
	pods, err := client.CoreV1().Pods(spec.RuntimeNamespace).List(ctx, metav1.ListOptions{LabelSelector: "k8s-app=gadget", FieldSelector: fieldSelector(spec, workloadNode), Limit: listCap})
	if err != nil {
		return nil, core.SafeError(err)
	}
	if pods.Continue != "" {
		return nil, core.Error("budget_exceeded", "Gadget runtime pod list exceeds limit")
	}
	selected := make([]podRef, 0, 4)
	seenNodes := map[string]bool{}
	for _, p := range pods.Items {
		if p.Namespace != spec.RuntimeNamespace || p.Labels["k8s-app"] != "gadget" || p.Spec.NodeName == "" || p.DeletionTimestamp != nil || p.Status.Phase != v1.PodRunning || !podReady(p) || (spec.Node != "" && p.Spec.NodeName != spec.Node) || (workloadNode != "" && p.Spec.NodeName != workloadNode) {
			continue
		}
		if seenNodes[p.Spec.NodeName] {
			return nil, core.Error("capability_unavailable", "multiple ready Gadget pods found on one node")
		}
		seenNodes[p.Spec.NodeName] = true
		selected = append(selected, podRef{name: p.Name, node: p.Spec.NodeName})
	}
	if spec.Pod != "" && len(selected) == 0 {
		return nil, core.Error("not_found", "Gadget runtime pod was not found")
	}
	if len(selected) == 0 {
		return nil, core.Error("capability_unavailable", "Gadget runtime is not ready")
	}
	if len(selected) > 4 {
		return nil, core.Error("budget_exceeded", "Gadget capture selects more than four nodes; specify a pod or node")
	}
	return &capture{cfg: cfg, runtimeNamespace: spec.RuntimeNamespace, image: spec.Image, params: clone(spec.Params), duration: spec.Duration, pods: selected, dial: c.dial}, nil
}

func fieldSelector(spec CaptureSpec, workloadNode string) string {
	n := spec.Node
	if n == "" {
		n = workloadNode
	}
	if n != "" {
		return "spec.nodeName=" + n
	}
	return ""
}
func podReady(p v1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == v1.PodReady {
			return c.Status == v1.ConditionTrue
		}
	}
	return false
}

type podRef struct{ name, node string }

func clone(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

func defaultDial(ctx context.Context, cfg *rest.Config, namespace, pod string) (*grpc.ClientConn, error) {
	var used atomic.Bool
	return grpc.NewClient("passthrough:///gadget-portforward",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
			if used.Swap(true) {
				return nil, core.Error("mutation_retry_denied", "Gadget transport is not reconnected")
			}
			return defaultPortForward(ctx, cfg, namespace, pod)
		}), grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(512*1024)), grpc.WithDisableRetry())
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
	closed                  bool
	started                 bool
	cancel                  context.CancelFunc
}

func (x *capture) Run(ctx context.Context, emit func([]byte)) error {
	if emit == nil {
		return core.Invalid("gadget output callback is required")
	}
	// The runtime starts its observation timeout after initialization. Leave a
	// bounded allowance for image verification/loading and final batch emission.
	runCtx, cancel := context.WithTimeout(ctx, x.duration+captureSetupGrace+captureDrainGrace)
	defer cancel()
	x.mu.Lock()
	if x.closed || x.started {
		x.mu.Unlock()
		return core.Error("capture_closed", "capture cannot be restarted")
	}
	x.started = true
	x.cancel = cancel
	x.mu.Unlock()
	var wg sync.WaitGroup
	errs := make(chan error, len(x.pods))
	for _, p := range x.pods {
		p := p
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if recover() != nil {
					errs <- core.Error("invalid_capture_data", "Gadget datasource decoding failed")
					cancel()
				}
			}()
			if err := x.runPod(runCtx, p, emit); err != nil {
				errs <- err
				if !errors.Is(err, io.EOF) && !errors.Is(err, context.Canceled) {
					cancel()
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	// Preserve deadline identity even if this inner deadline wins the race with
	// the service deadline. A truncated final batch is never a successful capture.
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	for err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
			return core.SafeError(err)
		}
	}
	return nil
}
func (x *capture) runPod(ctx context.Context, p podRef, emit func([]byte)) error {
	dataSources := map[uint32]datasource.DataSource{}
	formatters := map[uint32]*igjson.Formatter{}
	eventCount, eventBytes := 0, 0
	wireCount, wireBytes := 0, 0
	expectedSeq := uint32(1)
	nodeName := p.node
	conn, err := x.dial(ctx, x.cfg, x.runtimeNamespace, p.name)
	if err != nil {
		return err
	}
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		_ = conn.Close()
		return context.Canceled
	}
	x.conns = append(x.conns, conn)
	x.mu.Unlock()
	defer func() { _ = conn.Close() }()
	stream, err := api.NewGadgetManagerClient(conn).RunGadget(ctx)
	if err != nil {
		return err
	}
	req := &api.GadgetControlRequest{Event: &api.GadgetControlRequest_RunRequest{RunRequest: &api.GadgetRunRequest{ImageName: x.image, ParamValues: clone(x.params), Version: api.VersionGadgetRunProtocol, Timeout: x.duration.Nanoseconds(), Args: []string{}}}}
	if err = stream.Send(req); err != nil {
		return err
	}
	for {
		ev, err := stream.Recv()
		if err != nil {
			return err
		}
		wireCount++
		wireBytes += len(ev.GetPayload())
		if wireCount > 12000 || wireBytes > 8<<20 {
			return core.Error("budget_exceeded", "Gadget stream exceeds limit")
		}
		if len(ev.GetPayload()) > 256*1024 {
			return fmt.Errorf("gadget event exceeds limit")
		}
		if ev.GetType() == api.EventTypeGadgetInfo {
			if err := registerInfo(ev.GetPayload(), dataSources, formatters); err != nil {
				return err
			}
			continue
		}
		if ev.GetType() == api.EventTypeGadgetPayload {
			if ev.Seq != expectedSeq {
				return core.Error("capture_data_lost", "Gadget stream dropped events")
			}
			expectedSeq++
		}
		ds := dataSources[ev.GetDataSourceID()]
		f := formatters[ev.GetDataSourceID()]
		if ds == nil || f == nil {
			if ev.GetType() == api.EventTypeGadgetPayload {
				return core.Error("invalid_capture_data", "Gadget payload has no datasource metadata")
			}
			continue
		}
		if ev.GetType() != api.EventTypeGadgetPayload {
			continue
		}
		err = decodePayload(ds, f, ev.GetPayload(), func(raw []byte) error {
			if len(raw) > 256<<10 || !json.Valid(raw) {
				return core.Error("invalid_capture_data", "invalid Gadget event payload")
			}
			out, err := stampNode(raw, nodeName)
			if err != nil {
				return err
			}
			eventCount++
			eventBytes += len(out)
			if eventCount > 10000 || eventBytes > 8<<20 {
				return core.Error("budget_exceeded", "Gadget output exceeds limit")
			}
			emit(out)
			return ctx.Err()
		})
		if err != nil {
			return err
		}
	}
}
func decodePayload(ds datasource.DataSource, f *igjson.Formatter, raw []byte, emit func([]byte) error) error {
	if ds.Type() == datasource.TypeArray {
		packet, err := ds.NewPacketArrayFromRaw(raw)
		if err != nil {
			return err
		}
		defer ds.Release(packet)
		if packet.Len() > 1000 {
			return core.Error("budget_exceeded", "Gadget event array exceeds limit")
		}
		for i := 0; i < packet.Len(); i++ {
			if err := validateElement(ds.Fields(), packet.Raw().(*api.GadgetDataArray).DataArray[i]); err != nil {
				return err
			}
			if err := emit(f.Marshal(packet.Get(i))); err != nil {
				return err
			}
		}
		return nil
	}
	packet, err := ds.NewPacketSingleFromRaw(raw)
	if err != nil {
		return err
	}
	defer ds.Release(packet)
	if err := validateElement(ds.Fields(), packet.Raw().(*api.GadgetData).Data); err != nil {
		return err
	}
	return emit(f.Marshal(packet))
}
func stampNode(raw []byte, node string) ([]byte, error) {
	var v map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&v) != nil || v == nil {
		return nil, core.Error("invalid_capture_data", "invalid Gadget event payload")
	}
	metadata, ok := v["k8s"].(map[string]any)
	if !ok {
		if v["k8s"] != nil {
			return nil, core.Error("invalid_capture_data", "invalid Gadget metadata")
		}
		metadata = map[string]any{}
		v["k8s"] = metadata
	}
	if old, ok := metadata["node"]; ok && old != "" && old != node {
		return nil, core.Error("scope_denied", "Gadget event node does not match target")
	}
	metadata["node"] = node
	return json.Marshal(v)
}
func registerInfo(raw []byte, dataSources map[uint32]datasource.DataSource, formatters map[uint32]*igjson.Formatter) error {
	var info api.GadgetInfo
	if err := proto.Unmarshal(raw, &info); err != nil {
		return core.Error("invalid_capture_data", "invalid Gadget metadata")
	}
	if len(info.DataSources) == 0 || len(info.DataSources) > 16 || len(dataSources) != 0 {
		return core.Error("budget_exceeded", "invalid or repeated Gadget metadata")
	}
	for _, in := range info.DataSources {
		if in == nil || len(in.Fields) > 512 || len(in.Name) > 128 {
			return core.Error("budget_exceeded", "Gadget datasource metadata exceeds limit")
		}
		if _, exists := dataSources[in.Id]; exists {
			return core.Error("invalid_capture_data", "duplicate Gadget datasource ID")
		}
		for index, field := range in.Fields {
			if field == nil || field.Name == "" || field.FullName == "" || field.Index != uint32(index) || field.PayloadIndex > 512 || field.Size > 256<<10 || field.Offs > 256<<10 || len(field.Name) > 128 || len(field.FullName) > 512 || strings.Count(field.FullName, ".") > 8 {
				return core.Error("invalid_capture_data", "invalid Gadget field metadata")
			}
			if datasource.FieldFlagHasParent.In(field.Flags) && (field.Parent >= uint32(index)) {
				return core.Error("invalid_capture_data", "invalid Gadget field hierarchy")
			}
		}
		ds, err := datasource.NewFromAPI(in)
		if err != nil {
			return core.SafeError(err)
		}
		f, err := igjson.New(ds, igjson.WithShowAll(true))
		if err != nil {
			return core.SafeError(err)
		}
		dataSources[in.Id] = ds
		formatters[in.Id] = f
	}
	return nil
}

func (x *capture) Close() error {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.closed = true
	if x.cancel != nil {
		x.cancel()
	}
	for _, c := range x.conns {
		_ = c.Close()
	}
	x.conns = nil
	return nil
}

// The upstream datasource decoder assumes field offsets and payload indices
// are valid. Check them before invoking accessors or allocating formatted output.
func validateElement(fields []*api.Field, data *api.DataElement) error {
	if data == nil || len(data.Payload) > 513 {
		return core.Error("invalid_capture_data", "invalid Gadget data element")
	}
	total := uint64(0)
	for _, field := range fields {
		if datasource.FieldFlagEmpty.In(field.Flags) || datasource.FieldFlagContainer.In(field.Flags) {
			continue
		}
		if int(field.PayloadIndex) >= len(data.Payload) {
			return core.Error("invalid_capture_data", "invalid Gadget payload index")
		}
		size := uint64(len(data.Payload[field.PayloadIndex]))
		if field.Size > 0 {
			if uint64(field.Offs)+uint64(field.Size) > size {
				return core.Error("invalid_capture_data", "invalid Gadget field extent")
			}
			size = uint64(field.Size)
		}
		total += size
		if total > 32<<10 {
			return core.Error("budget_exceeded", "Gadget event fields exceed limit")
		}
	}
	return nil
}
