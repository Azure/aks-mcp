package gadgetops

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	spdystream "k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
)

func testTLSConfig(server *httptest.Server) *rest.Config {
	return &rest.Config{Host: server.URL, BearerToken: "fixture-token", TLSClientConfig: rest.TLSClientConfig{CAData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})}}
}
func TestPortForwardFixedEndpointAndCancellation(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/v1/namespaces/gadget/pods/gadget-abc/portforward" || r.Header.Get("Authorization") != "Bearer fixture-token" {
			t.Errorf("incorrect request %s %s", r.Method, r.URL)
		}
		if _, err := httpstream.Handshake(r, w, []string{portforward.PortForwardProtocolV1Name}); err != nil {
			t.Error(err)
			return
		}
		connection := spdystream.NewResponseUpgrader().UpgradeResponse(w, r, func(stream httpstream.Stream, replySent <-chan struct{}) error {
			if stream.Headers().Get(v1.PortHeader) != "8080" || stream.Headers().Get(v1.PortForwardRequestIDHeader) != "0" {
				t.Error("wrong port-forward stream target")
			}
			if stream.Headers().Get(v1.StreamType) == v1.StreamTypeData {
				go func() { <-replySent; _, _ = io.Copy(stream, stream) }()
			}
			return nil
		})
		if connection == nil {
			return
		}
		defer func() { _ = connection.Close() }()
		<-connection.CloseChan()
	}))
	defer server.Close()
	cfg := testTLSConfig(server)
	ctx, cancel := context.WithTimeout(core.WithBudget(context.Background(), "gadget_start"), 2*time.Second)
	defer cancel()
	conn, err := defaultPortForward(ctx, cfg, "gadget", "gadget-abc")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if len(cfg.NextProtos) != 0 {
		t.Fatal("transport mutated source config")
	}
	if _, err = conn.Write([]byte("test")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err = io.ReadFull(conn, got); err != nil || string(got) != "test" {
		t.Fatalf("stream %q %v", got, err)
	}
	cancelled := make(chan error, 1)
	go func() { _, err := conn.Read(make([]byte, 1)); cancelled <- err }()
	cancel()
	select {
	case err := <-cancelled:
		if err == nil {
			t.Fatal("cancelled stream succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("stream cancellation hung")
	}
}
func TestPortForwardStalledUpgradeHonorsContext(t *testing.T) {
	entered := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { close(entered); <-r.Context().Done() }))
	defer server.Close()
	ctx, cancel := context.WithCancel(core.WithBudget(context.Background(), "gadget_start"))
	finished := make(chan error, 1)
	go func() {
		_, err := defaultPortForward(ctx, testTLSConfig(server), "gadget", "gadget-abc")
		finished <- err
	}()
	<-entered
	cancel()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("stalled upgrade accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("stalled headers ignored cancellation")
	}
}
func TestPortForwardRequiresBudgetAndRejectsRedirect(t *testing.T) {
	hits := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "https://example.com/", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	cfg := testTLSConfig(server)
	if _, err := defaultPortForward(context.Background(), cfg, "gadget", "pod"); err == nil || hits != 0 {
		t.Fatal("port-forward bypassed request budget")
	}
	if _, err := defaultPortForward(mutationContext("gadget_start"), cfg, "gadget", "pod"); err == nil || hits != 1 {
		t.Fatal("redirect was followed")
	}
	for _, pod := range []string{"../escape", "p?port=22", "pod/exec"} {
		if _, err := defaultPortForward(mutationContext("gadget_start"), cfg, "gadget", pod); err == nil {
			t.Fatal("invalid target accepted")
		}
	}
}
