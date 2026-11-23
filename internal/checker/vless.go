package checker

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"

	xnet "github.com/xtls/xray-core/common/net"
	core "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf/serial"

	// Only the features needed for a VLESS client are linked in.
	_ "github.com/xtls/xray-core/app/dispatcher"
	_ "github.com/xtls/xray-core/app/log"
	_ "github.com/xtls/xray-core/app/policy"
	_ "github.com/xtls/xray-core/app/proxyman/inbound" // config builder always emits an InboundConfig
	_ "github.com/xtls/xray-core/app/proxyman/outbound"
	_ "github.com/xtls/xray-core/proxy/vless/outbound"
	_ "github.com/xtls/xray-core/transport/internet/grpc"
	_ "github.com/xtls/xray-core/transport/internet/headers/http"
	_ "github.com/xtls/xray-core/transport/internet/headers/noop"
	_ "github.com/xtls/xray-core/transport/internet/httpupgrade"
	_ "github.com/xtls/xray-core/transport/internet/reality"
	_ "github.com/xtls/xray-core/transport/internet/splithttp"
	_ "github.com/xtls/xray-core/transport/internet/tcp"
	_ "github.com/xtls/xray-core/transport/internet/tls"
	_ "github.com/xtls/xray-core/transport/internet/websocket"
)

type vlessEntry struct {
	link string
	inst *core.Instance
}

// VLESSPool keeps one embedded Xray instance per VLESS monitor.
// Instances only contain a single outbound (no listening ports) and are reused between checks.
type VLESSPool struct {
	mu      sync.Mutex
	entries map[int64]*vlessEntry
}

func NewVLESSPool() *VLESSPool {
	return &VLESSPool{entries: map[int64]*vlessEntry{}}
}

// BuildXrayConfig converts a vless:// link to an Xray core config.
func BuildXrayConfig(link string) (*core.Config, error) {
	l, err := ParseVLESS(link)
	if err != nil {
		return nil, err
	}
	ob, err := l.OutboundJSON()
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	level := os.Getenv("XRAY_LOG_LEVEL") // debug | info | warning | error | none
	if level == "" {
		level = "none"
	}
	fmt.Fprintf(&buf, `{"log":{"loglevel":%q,"access":"none"},"outbounds":[`, level)
	buf.Write(ob)
	buf.WriteString(`]}`)
	cfg, err := serial.LoadJSONConfig(&buf)
	if err != nil {
		return nil, fmt.Errorf("xray config: %w", err)
	}
	return cfg, nil
}

// Validate checks that the link can be turned into a working Xray config.
func ValidateVLESS(link string) error {
	_, err := BuildXrayConfig(link)
	return err
}

// Dialer returns a dial function tunnelling TCP connections through the VLESS server.
func (p *VLESSPool) Dialer(monitorID int64, link string) (dialFunc, error) {
	inst, err := p.instance(monitorID, link)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		dest, err := xnet.ParseDestination("tcp:" + addr)
		if err != nil {
			return nil, err
		}
		return core.Dial(ctx, inst, dest)
	}, nil
}

func (p *VLESSPool) instance(monitorID int64, link string) (*core.Instance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.entries[monitorID]; ok {
		if e.link == link {
			return e.inst, nil
		}
		_ = e.inst.Close()
		delete(p.entries, monitorID)
	}
	cfg, err := BuildXrayConfig(link)
	if err != nil {
		return nil, err
	}
	inst, err := core.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("xray init: %w", err)
	}
	if err := inst.Start(); err != nil {
		_ = inst.Close()
		return nil, fmt.Errorf("xray start: %w", err)
	}
	p.entries[monitorID] = &vlessEntry{link: link, inst: inst}
	slog.Debug("xray instance started", "monitor", monitorID)
	return inst, nil
}

// Remove stops the instance of a monitor (on delete/pause/type change).
func (p *VLESSPool) Remove(monitorID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e, ok := p.entries[monitorID]; ok {
		_ = e.inst.Close()
		delete(p.entries, monitorID)
	}
}

// Close stops all instances.
func (p *VLESSPool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, e := range p.entries {
		_ = e.inst.Close()
		delete(p.entries, id)
	}
}
