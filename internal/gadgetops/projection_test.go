package gadgetops

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestProjectEventScopeAndSecrets(t *testing.T) {
	spec := CaptureSpec{Namespace: "app", Pod: "p", Container: "c", Node: "n"}
	for _, raw := range []string{
		`{"k8s":{"hostnetwork":false,"namespace":"other","podName":"p","containerName":"c","node":"n"},"name":"secret"}`,
		`{"namespace":"app","name":"secret"}`,
		`{"k8s":{"hostnetwork":false,"namespace":"app","podName":"other","containerName":"c","node":"n"}}`,
		`{"k8s":{"hostnetwork":false,"namespace":"app","podName":"p","containerName":"other","node":"n"}}`,
		`{"k8s":{"hostnetwork":false,"namespace":"app","podName":"p","containerName":"c","node":"other"}}`,
		`{"k8s":{"hostnetwork":false,"namespace":"app","podName":"p","containerName":"c","node":"n","hostNetwork":true}}`,
		`[{"k8s":{"hostnetwork":false,"namespace":"app"}}]`,
	} {
		if _, ok := projectEvent([]byte(raw), spec); ok {
			t.Fatalf("out-of-scope event admitted: %s", raw)
		}
	}
	raw := `{"k8s":{"hostnetwork":false,"namespace":"app","podName":"p","containerName":"c","node":"n","podLabels":{"secret":"hidden"}},"proc":{"comm":"sh","pid":3,"args":"hidden"},"args":"hidden","parameters":"hidden","payload":"hidden","environment":"hidden","name":"example.com","latency_ns_raw":20}`
	got, ok := projectEvent([]byte(raw), spec)
	if !ok || strings.Contains(string(got), "hidden") || !strings.Contains(string(got), "example.com") || !strings.Contains(string(got), `"proc.pid":3`) {
		t.Fatalf("incorrect projection: %s", got)
	}
}

func TestProjectionLabelAndHistogramBounds(t *testing.T) {
	spec := CaptureSpec{Namespace: "app", Params: map[string]string{"operator.KubeManager.selector": "app=checkout"}}
	for _, raw := range []string{`{"k8s":{"hostnetwork":false,"namespace":"app"}}`, `{"k8s":{"hostnetwork":false,"namespace":"app","podLabels":{"app":"other"}}}`} {
		if _, ok := projectEvent([]byte(raw), spec); ok {
			t.Fatal("unproven label scope accepted")
		}
	}
	got, ok := projectEvent([]byte(`{"k8s":{"hostnetwork":false,"namespace":"app","podLabels":{"app":"checkout"}},"latency":[1,2,3]}`), spec)
	if !ok || !strings.Contains(string(got), `"latency":[1,2,3]`) {
		t.Fatalf("histogram lost: %s", got)
	}
	got, _ = projectEvent([]byte(`{"k8s":{"hostnetwork":false,"namespace":"app","podLabels":{"app":"checkout"}},"latency":["secret"]}`), spec)
	if strings.Contains(string(got), "secret") {
		t.Fatal("arbitrary histogram content escaped")
	}
}

func TestPacketProjectionHeadersOnly(t *testing.T) {
	packet := make([]byte, 64)
	binary.BigEndian.PutUint16(packet[12:14], 0x0800)
	packet[14], packet[23] = 0x45, 6
	copy(packet[26:30], []byte{10, 0, 0, 1})
	copy(packet[30:34], []byte{10, 0, 0, 2})
	binary.BigEndian.PutUint16(packet[34:36], 1234)
	binary.BigEndian.PutUint16(packet[36:38], 443)
	copy(packet[54:], "secret")
	raw, _ := json.Marshal(map[string]any{"k8s": map[string]any{"namespace": "app", "hostnetwork": false}, "payload": hex.EncodeToString(packet)})
	got, ok := projectEvent(raw, CaptureSpec{Namespace: "app", Image: "mcr.microsoft.com/oss/v2/inspektor-gadget/gadget/tcpdump:v0.56.2"})
	if !ok || !strings.Contains(string(got), `"dst.port":443`) || strings.Contains(string(got), "payload") || strings.Contains(string(got), "secret") {
		t.Fatalf("incorrect packet projection: %s", got)
	}
	for i := range len(packet) {
		_ = packetSummary(packet[:i]) // Truncated headers must not panic.
	}
}

func TestRealGadgetLabelsAndTopFields(t *testing.T) {
	spec := CaptureSpec{Namespace: "app", Params: map[string]string{"operator.KubeManager.selector": "app=checkout"}}
	raw := []byte(`{"k8s":{"hostnetwork":false,"namespace":"app","podLabels":"app=checkout,foo=bar"},"file":"/data/db","inode":31,"io":8,"us":90,"rw_raw":1}`)
	got, ok := projectEvent(raw, spec)
	if !ok || !strings.Contains(string(got), `"file":"/data/db"`) || !strings.Contains(string(got), `"io":8`) {
		t.Fatalf("lost real-format event: %s", got)
	}
	if _, ok := projectEvent([]byte(`{"k8s":{"hostnetwork":false,"namespace":"app","podLabels":"app=checkout,app=other"}}`), spec); ok {
		t.Fatal("ambiguous labels accepted")
	}
}
