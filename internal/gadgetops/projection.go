package gadgetops

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"strings"

	"k8s.io/apimachinery/pkg/labels"
)

// projectEvent never returns a remote event wholesale. Scope is checked again
// after enrichment; unenriched and host-network events fail closed.
func projectEvent(raw []byte, spec CaptureSpec) (json.RawMessage, bool) {
	if len(raw) > 256<<10 {
		return nil, false
	}
	var event map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&event) != nil || event == nil {
		return nil, false
	}
	if spec.Namespace != "" {
		host, known := valueAt(event, "k8s.hostnetwork").(bool)
		if !known || host || valueAt(event, "k8s.hostNetwork") == true || valueAt(event, "k8s.namespace") != spec.Namespace {
			return nil, false
		}
		if spec.Pod != "" && valueAt(event, "k8s.podName") != spec.Pod {
			return nil, false
		}
		if spec.Container != "" && valueAt(event, "k8s.containerName") != spec.Container {
			return nil, false
		}
		if selector := spec.Params["operator.KubeManager.selector"]; selector != "" {
			parsed, err := labels.Parse(selector)
			if err != nil {
				return nil, false
			}
			set := labels.Set{}
			switch values := valueAt(event, "k8s.podLabels").(type) {
			case map[string]any:
				for k, v := range values {
					if text, ok := v.(string); ok {
						set[k] = text
					}
				}
			case string:
				if len(values) > 16384 {
					return nil, false
				}
				for _, pair := range strings.Split(values, ",") {
					k, v, ok := strings.Cut(pair, "=")
					if !ok || k == "" {
						return nil, false
					}
					if _, exists := set[k]; exists {
						return nil, false
					}
					set[k] = v
				}
			default:
				return nil, false
			}
			if !parsed.Matches(set) {
				return nil, false
			}
		}
	}
	if spec.Node != "" && valueAt(event, "k8s.node") != spec.Node {
		return nil, false
	}
	out := map[string]any{}
	for _, field := range strings.Fields("timestamp k8s.namespace k8s.podName k8s.containerName k8s.node proc.comm proc.pid proc.tid proc.ppid comm pid tid ppid uid gid type name qr qtype rcode latency_ns latency_ns_raw nameserver.addr src.addr src.port dst.addr dst.port src.proto dst.proto fname error error_raw ret sig sig_raw syscall duration duration_raw rbytes_raw wbytes_raw reads writes sent_raw received_raw bytes operations major minor rw disk dev packet_type packet_size ifindex file inode t io us rw_raw tpid num_answers pkt_type") {
		switch v := valueAt(event, field).(type) {
		case string:
			if len(v) <= 512 && !strings.ContainsAny(v, "\x00\r\n") {
				out[field] = v
			}
		case json.Number, bool:
			out[field] = v
		}
	}
	// Histogram buckets are numeric only. No arbitrary nested objects, command
	// arguments, syscall parameters, environment, labels or packet bytes escape.
	if values, ok := event["latency"].([]any); ok && len(values) <= 64 {
		valid := true
		for _, value := range values {
			if _, ok := value.(json.Number); !ok {
				valid = false
			}
		}
		if valid {
			out["latency"] = values
		}
	}
	if strings.Contains(spec.Image, "/tcpdump:") {
		if payload, ok := event["payload"].(string); ok && len(payload) <= 4096 {
			if packet, err := hex.DecodeString(payload); err == nil {
				for k, v := range packetSummary(packet) {
					out[k] = v
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, false
	}
	b, err := json.Marshal(out)
	return b, err == nil
}

func valueAt(event map[string]any, path string) any {
	var value any = event
	for _, key := range strings.Split(path, ".") {
		obj, ok := value.(map[string]any)
		if !ok {
			return nil
		}
		value = obj[key]
	}
	return value
}

// packetSummary decodes only Ethernet/IP/transport headers. Fragment and
// extension-header payloads are intentionally not interpreted as ports.
func packetSummary(packet []byte) map[string]any {
	out := map[string]any{}
	if len(packet) < 14 {
		return out
	}
	et, off := binary.BigEndian.Uint16(packet[12:14]), 14
	if (et == 0x8100 || et == 0x88a8) && len(packet) >= 18 {
		et, off = binary.BigEndian.Uint16(packet[16:18]), 18
	}
	var protocol byte
	switch et {
	case 0x0800:
		if len(packet) < off+20 || packet[off]>>4 != 4 {
			return out
		}
		header := int(packet[off]&15) * 4
		if header < 20 || len(packet) < off+header {
			return out
		}
		out["src.addr"] = netip.AddrFrom4([4]byte(packet[off+12 : off+16])).String()
		out["dst.addr"] = netip.AddrFrom4([4]byte(packet[off+16 : off+20])).String()
		protocol = packet[off+9]
		if binary.BigEndian.Uint16(packet[off+6:off+8])&0x1fff != 0 {
			out["ip.protocol"] = protocol
			return out
		}
		off += header
	case 0x86dd:
		if len(packet) < off+40 || packet[off]>>4 != 6 {
			return out
		}
		out["src.addr"] = netip.AddrFrom16([16]byte(packet[off+8 : off+24])).String()
		out["dst.addr"] = netip.AddrFrom16([16]byte(packet[off+24 : off+40])).String()
		protocol = packet[off+6]
		off += 40
	default:
		return out
	}
	out["ip.protocol"] = protocol
	if (protocol == 6 || protocol == 17) && len(packet) >= off+4 {
		out["src.port"] = binary.BigEndian.Uint16(packet[off : off+2])
		out["dst.port"] = binary.BigEndian.Uint16(packet[off+2 : off+4])
	}
	return out
}
