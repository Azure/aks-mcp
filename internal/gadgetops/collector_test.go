package gadgetops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/inspektor-gadget/inspektor-gadget/pkg/datasource"
	igjson "github.com/inspektor-gadget/inspektor-gadget/pkg/datasource/formatters/json"
	api "github.com/inspektor-gadget/inspektor-gadget/pkg/gadget-service/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	"k8s.io/client-go/rest"
)

func TestPrepareRejectsOpenEndedCaptureBeforeResolvingCluster(t *testing.T) {
	for _, image := range []string{
		"docker.io/example/anything",
		"ghcr.io/inspektor-gadget/gadget/trace_dns:v0.56.2",
		"mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:latest",
		"mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/unreviewed:v0.56.2",
	} {
		called := false
		c := &collector{resolve: func(context.Context, core.ClusterTarget) (*rest.Config, error) { called = true; return nil, nil }}
		_, err := c.Prepare(context.Background(), core.ClusterTarget{}, CaptureSpec{RuntimeNamespace: "gadget", Image: image, Duration: time.Second})
		if err == nil || called {
			t.Fatalf("expected image validation before cluster access for %q, err=%v called=%v", image, err, called)
		}
	}
}

func TestPrepareBoundsDurationAndParameters(t *testing.T) {
	c := &collector{resolve: func(context.Context, core.ClusterTarget) (*rest.Config, error) { return nil, nil }}
	for _, tc := range []CaptureSpec{
		{RuntimeNamespace: "gadget", Image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:v0.56.2", Duration: 500 * time.Millisecond},
		{RuntimeNamespace: "gadget", Image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:v0.56.2", Duration: 6 * time.Minute},
		{RuntimeNamespace: "gadget", Image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:v0.56.2", Duration: time.Second, Params: map[string]string{"bad key": "x"}},
	} {
		if _, err := c.Prepare(context.Background(), core.ClusterTarget{}, tc); err == nil {
			t.Fatalf("expected validation failure for %+v", tc)
		}
	}
}

type protocolFixture struct {
	api.UnimplementedGadgetManagerServer
	t             *testing.T
	info, payload []byte
	delay         time.Duration
	seq           uint32
}

func (f *protocolFixture) RunGadget(stream api.GadgetManager_RunGadgetServer) error {
	request, err := stream.Recv()
	if err != nil {
		return err
	}
	run := request.GetRunRequest()
	if run == nil || run.ImageName != "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:v0.56.2" || run.Timeout != int64(time.Second) || len(run.Args) != 0 || run.Version != api.VersionGadgetRunProtocol {
		f.t.Errorf("wrong run request: %+v", run)
	}
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
	seq := f.seq
	if seq == 0 {
		seq = 1
	}
	for _, event := range []*api.GadgetEvent{
		{Type: api.EventTypeGadgetInfo, Payload: f.info},
		{Type: 1 << api.EventLogShift, DataSourceID: 42, Payload: []byte("secret log")},
		{Type: api.EventTypeGadgetPayload, Seq: seq, DataSourceID: 42, Payload: f.payload},
	} {
		if err = stream.Send(event); err != nil {
			return err
		}
	}
	return nil
}
func TestCollectorBinaryProtocolAndArrayProjection(t *testing.T) {
	for _, tc := range []struct {
		typ   datasource.Type
		seq   uint32
		delay time.Duration
	}{{datasource.TypeSingle, 1, time.Second + 20*time.Millisecond}, {datasource.TypeArray, 1, 7 * time.Second}, {datasource.TypeSingle, 3, 0}} {
		typ := tc.typ
		t.Run(fmt.Sprintf("%d/%d", typ, tc.seq), func(t *testing.T) {
			ds, err := datasource.New(typ, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			k8s, err := ds.AddField("k8s", api.Kind_Invalid, datasource.WithFlags(datasource.FieldFlagEmpty))
			if err != nil {
				t.Fatal(err)
			}
			_, err = k8s.AddSubField("hostnetwork", api.Kind_Bool, datasource.WithFlags(datasource.FieldFlagHidden))
			if err != nil {
				t.Fatal(err)
			}
			ns, err := k8s.AddSubField("namespace", api.Kind_String, datasource.WithFlags(datasource.FieldFlagHidden))
			if err != nil {
				t.Fatal(err)
			}
			name, err := ds.AddField("name", api.Kind_String)
			if err != nil {
				t.Fatal(err)
			}
			var packet datasource.Packet
			if typ == datasource.TypeSingle {
				single, e := ds.NewPacketSingle()
				if e != nil {
					t.Fatal(e)
				}
				_ = ns.Set(single, []byte("default"))
				_ = name.Set(single, []byte("example.com"))
				packet = single
			} else {
				array, e := ds.NewPacketArray()
				if e != nil {
					t.Fatal(e)
				}
				for range 2 {
					row := array.New()
					_ = ns.Set(row, []byte("default"))
					_ = name.Set(row, []byte("example.com"))
					array.Append(row)
				}
				packet = array
			}
			payload, err := proto.Marshal(packet.Raw())
			if err != nil {
				t.Fatal(err)
			}
			info, err := proto.Marshal(&api.GadgetInfo{DataSources: []*api.DataSource{{Id: 42, Name: ds.Name(), Type: uint32(typ), Fields: ds.Fields()}}})
			if err != nil {
				t.Fatal(err)
			}
			listener := bufconn.Listen(1 << 20)
			server := grpc.NewServer()
			api.RegisterGadgetManagerServer(server, &protocolFixture{t: t, info: info, payload: payload, delay: tc.delay, seq: tc.seq})
			go func() { _ = server.Serve(listener) }()
			defer server.Stop()
			dial := func(ctx context.Context, _ *rest.Config, namespace, pod string) (*grpc.ClientConn, error) {
				if namespace != "gadget" || pod != "gadget-abc" {
					t.Error("incorrect runtime pod")
				}
				return grpc.NewClient("passthrough:///fixture", grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }), grpc.WithTransportCredentials(insecure.NewCredentials()))
			}
			capture := &capture{runtimeNamespace: "gadget", image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:v0.56.2", duration: time.Second, pods: []podRef{{name: "gadget-abc", node: "node-a"}}, dial: dial}
			defer func() { _ = capture.Close() }()
			var events [][]byte
			err = capture.Run(context.Background(), func(raw []byte) {
				projected, ok := projectEvent(raw, CaptureSpec{Namespace: "default", Node: "node-a"})
				if !ok {
					t.Errorf("real-format event failed scope projection: %s", raw)
				}
				events = append(events, projected)
			})
			if tc.seq != 1 {
				if err == nil || len(events) != 0 {
					t.Fatalf("sequence gap lost: events=%d err=%v", len(events), err)
				}
				return
			}
			count := 1
			if typ == datasource.TypeArray {
				count = 2
			}
			if err != nil || len(events) != count {
				t.Fatalf("events=%d err=%v", len(events), err)
			}
			for _, event := range events {
				if !bytes.Contains(event, []byte("example.com")) {
					t.Fatalf("event lost DNS name: %s", event)
				}
			}
		})
	}
}

func TestPrepareUsesBudgetAndBindsWorkloadNode(t *testing.T) {
	var requests atomic.Int32
	var next atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/namespaces/default/pods/workload" {
			_ = json.NewEncoder(w).Encode(v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "workload", Namespace: "default"}, Spec: v1.PodSpec{NodeName: "n"}})
			return
		}
		if r.URL.Path != "/api/v1/namespaces/gadget/pods" || r.URL.Query().Get("labelSelector") != "k8s-app=gadget" || r.URL.Query().Get("fieldSelector") != "spec.nodeName=n" || r.URL.Query().Get("limit") != "100" {
			t.Errorf("incorrect runtime list %s", r.URL)
		}
		list := v1.PodList{Items: []v1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "gadget-abc", Namespace: "gadget", Labels: map[string]string{"k8s-app": "gadget"}}, Spec: v1.PodSpec{NodeName: "n"}, Status: v1.PodStatus{Phase: v1.PodRunning, Conditions: []v1.PodCondition{{Type: v1.PodReady, Status: v1.ConditionTrue}}}}}}
		if next.Load() {
			list.Continue = "more"
		}
		_ = json.NewEncoder(w).Encode(list)
	}))
	defer server.Close()
	c := NewCollector(func(context.Context, core.ClusterTarget) (*rest.Config, error) { return testTLSConfig(server), nil })
	spec := CaptureSpec{RuntimeNamespace: "gadget", Namespace: "default", Pod: "workload", Image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:v0.56.2", Duration: time.Second}
	if _, err := c.Prepare(context.Background(), core.ClusterTarget{}, spec); err == nil || requests.Load() != 0 {
		t.Fatal("Prepare bypassed budget")
	}
	prepared, err := c.Prepare(mutationContext("gadget_start"), core.ClusterTarget{}, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prepared.Close() }()
	if requests.Load() != 2 {
		t.Fatalf("requests=%d", requests.Load())
	}
	capture := prepared.(*capture)
	if len(capture.pods) != 1 || capture.pods[0].name != "gadget-abc" {
		t.Fatalf("selected %+v", capture.pods)
	}
	next.Store(true)
	if _, err := c.Prepare(mutationContext("gadget_start"), core.ClusterTarget{}, spec); err == nil {
		t.Fatal("truncated runtime list accepted")
	}
}
func TestCollectorRejectsMalformedMetadataAndConflictingNode(t *testing.T) {
	for _, fields := range [][]*api.Field{{nil}, {{Name: "cycle", FullName: "cycle", Index: 0, Parent: 0, Flags: datasource.FieldFlagHasParent.Uint32()}}} {
		raw, _ := proto.Marshal(&api.GadgetInfo{DataSources: []*api.DataSource{{Id: 1, Type: uint32(datasource.TypeSingle), Name: "bad", Fields: fields}}})
		if err := registerInfo(raw, map[uint32]datasource.DataSource{}, map[uint32]*igjson.Formatter{}); err == nil {
			t.Fatal("malformed metadata accepted")
		}
	}
	if _, err := stampNode([]byte(`{"k8s":{"node":"different"}}`), "n"); err == nil {
		t.Fatal("conflicting node accepted")
	}
	raw, err := stampNode([]byte(`{"timestamp":18446744073709551615}`), "n")
	if err != nil || !bytes.Contains(raw, []byte("18446744073709551615")) {
		t.Fatalf("precision lost: %s %v", raw, err)
	}
}

func TestPrepareFiltersRolloutPodsBeforeApplyingNodeLimit(t *testing.T) {
	for _, ready := range []int{4, 5} {
		t.Run(fmt.Sprint(ready), func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("limit") != "100" {
					t.Error("rollout discovery must allow a bounded superset")
				}
				list := v1.PodList{}
				for i := range ready {
					pod := v1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("ready-%d", i), Namespace: "gadget", Labels: map[string]string{"k8s-app": "gadget"}}, Spec: v1.PodSpec{NodeName: fmt.Sprintf("node-%d", i)}, Status: v1.PodStatus{Phase: v1.PodRunning, Conditions: []v1.PodCondition{{Type: v1.PodReady, Status: v1.ConditionTrue}}}}
					old := pod.DeepCopy()
					old.Name = fmt.Sprintf("terminating-%d", i)
					now := metav1.Now()
					old.DeletionTimestamp = &now
					list.Items = append(list.Items, *old, pod)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(list)
			}))
			defer server.Close()
			collector := NewCollector(func(context.Context, core.ClusterTarget) (*rest.Config, error) { return testTLSConfig(server), nil })
			spec := CaptureSpec{RuntimeNamespace: "gadget", Namespace: "default", Image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/trace_dns:v0.56.2", Duration: time.Second}
			prepared, err := collector.Prepare(mutationContext("gadget_start"), core.ClusterTarget{}, spec)
			if ready > 4 {
				if err == nil || !strings.Contains(err.Error(), "specify a pod or node") {
					t.Fatalf("missing selection guidance: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal("rollout rejected", err)
			}
			defer func() { _ = prepared.Close() }()
			pods := prepared.(*capture).pods
			if len(pods) != 4 {
				t.Fatalf("wrong rollout selection: %+v", pods)
			}
			for _, pod := range pods {
				if !strings.HasPrefix(pod.name, "ready-") {
					t.Fatalf("terminating pod selected: %+v", pod)
				}
			}
		})
	}
}
