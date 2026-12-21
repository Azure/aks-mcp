package gadgetops

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/aks-mcp/internal/core"
	api "github.com/inspektor-gadget/inspektor-gadget/pkg/gadget-service/api"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	spdystream "k8s.io/apimachinery/pkg/util/httpstream/spdy"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
)

// streamConn adapts an upgraded HTTP connection or SPDY stream without exposing
// a local listener. Context cancellation supplies the connection lifetime.
type streamConn struct {
	io.ReadWriteCloser
	address   string
	closeOnce sync.Once
	closeFn   func()
}

func (c *streamConn) Close() error {
	c.closeOnce.Do(func() {
		if c.closeFn != nil {
			c.closeFn()
		}
		_ = c.ReadWriteCloser.Close()
	})
	return nil
}
func (c *streamConn) LocalAddr() net.Addr              { return gadgetAddr("local") }
func (c *streamConn) RemoteAddr() net.Addr             { return gadgetAddr(c.address) }
func (c *streamConn) SetDeadline(time.Time) error      { return nil }
func (c *streamConn) SetReadDeadline(time.Time) error  { return nil }
func (c *streamConn) SetWriteDeadline(time.Time) error { return nil }

type gadgetAddr string

func (g gadgetAddr) Network() string { return "gadget-portforward" }
func (g gadgetAddr) String() string  { return string(g) }

func defaultPortForward(ctx context.Context, cfg *rest.Config, namespace, pod string) (net.Conn, error) {
	if cfg == nil || len(validation.IsDNS1123Label(namespace)) != 0 || len(validation.IsDNS1123Subdomain(pod)) != 0 {
		return nil, core.Invalid("invalid Gadget port-forward target")
	}
	base, err := url.Parse(cfg.Host)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		return nil, core.Error("capability_unavailable", "invalid Kubernetes API endpoint")
	}
	copied := rest.CopyConfig(cfg)
	copied.Timeout = 0
	copied.NextProtos = []string{"http/1.1"}
	client, err := rest.HTTPClientFor(copied)
	if err != nil {
		return nil, err
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base.Path = "/api/v1/namespaces/" + namespace + "/pods/" + pod + "/portforward"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(httpstream.HeaderConnection, httpstream.HeaderUpgrade)
	req.Header.Set(httpstream.HeaderUpgrade, spdystream.HeaderSpdy31)
	req.Header.Set(httpstream.HeaderProtocolVersion, portforward.PortForwardProtocolV1Name)
	if err = core.TakeRequest(ctx); err != nil {
		return nil, err
	}
	// Use net/http for the upgrade: the client-go SPDY round tripper's raw
	// ReadResponse does not cancel a stalled response-header read with its context.
	// #nosec G704 -- cfg comes from the authorized target's trusted context or ARM-bound AKS connection; HTTPS is validated and redirects are disabled.
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(response.Header.Get(httpstream.HeaderUpgrade), spdystream.HeaderSpdy31) || response.Header.Get(httpstream.HeaderProtocolVersion) != portforward.PortForwardProtocolV1Name {
		_ = response.Body.Close()
		return nil, core.Error("upstream_unavailable", "Kubernetes port-forward upgrade failed")
	}
	duplex, ok := response.Body.(io.ReadWriteCloser)
	if !ok {
		_ = response.Body.Close()
		return nil, fmt.Errorf("port-forward response is not bidirectional")
	}
	wire := &streamConn{ReadWriteCloser: duplex, address: pod}
	stopWire := context.AfterFunc(ctx, func() { _ = wire.Close() })
	connection, err := spdystream.NewClientConnectionWithPings(wire, 5*time.Second)
	if err != nil {
		stopWire()
		_ = wire.Close()
		return nil, err
	}
	stopConnection := context.AfterFunc(ctx, func() { _ = connection.Close() })
	cleanup := func() { stopWire(); stopConnection(); _ = wire.Close(); _ = connection.Close() }
	headers := http.Header{}
	headers.Set(v1.StreamType, v1.StreamTypeError)
	headers.Set(v1.PortHeader, strconv.Itoa(api.GadgetServicePort))
	headers.Set(v1.PortForwardRequestIDHeader, "0")
	errorStream, err := connection.CreateStream(headers)
	if err != nil {
		cleanup()
		return nil, err
	}
	_ = errorStream.Close() // Close only our sending side; consume server errors below.
	headers = headers.Clone()
	headers.Set(v1.StreamType, v1.StreamTypeData)
	dataStream, err := connection.CreateStream(headers)
	if err != nil {
		cleanup()
		return nil, err
	}
	result := &streamConn{ReadWriteCloser: dataStream, address: pod, closeFn: cleanup}
	go func() {
		// Never expose remote error text and never read an unbounded error stream.
		raw, readErr := io.ReadAll(io.LimitReader(errorStream, 4097))
		if len(raw) > 0 || readErr != nil {
			_ = result.Close()
		}
	}()
	return result, nil
}
