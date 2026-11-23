package checker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// VLESSLink is a parsed vless:// share link.
type VLESSLink struct {
	UUID       string
	Address    string
	Port       int
	Name       string
	Flow       string
	Encryption string
	Network    string // raw/tcp, ws, grpc, httpupgrade, xhttp
	Security   string // none, tls, reality
	SNI        string
	FP         string
	ALPN       []string
	Insecure   bool
	PBK        string // reality public key
	SID        string // reality short id
	SPX        string // reality spider x
	PQV        string // reality mldsa65 verify
	Path       string
	Host       string
	Service    string // grpc serviceName
	Authority  string // grpc authority
	Mode       string // grpc multi / xhttp mode
	HeaderType string // tcp header type
	Extra      string // xhttp extra JSON
	ECH        string // ech config list
}

// ParseVLESS parses a vless:// link.
func ParseVLESS(link string) (*VLESSLink, error) {
	link = strings.TrimSpace(link)
	if !strings.HasPrefix(strings.ToLower(link), "vless://") {
		return nil, errors.New("link must start with vless://")
	}
	u, err := url.Parse(link)
	if err != nil {
		return nil, fmt.Errorf("parse link: %w", err)
	}
	l := &VLESSLink{UUID: u.User.Username(), Name: u.Fragment}
	if l.UUID == "" {
		return nil, errors.New("uuid is missing")
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		return nil, fmt.Errorf("address: %w", err)
	}
	l.Address = strings.Trim(host, "[]")
	l.Port, err = strconv.Atoi(portStr)
	if err != nil || l.Port <= 0 || l.Port > 65535 {
		return nil, fmt.Errorf("invalid port %q", portStr)
	}
	q := u.Query()
	l.Flow = q.Get("flow")
	l.Encryption = q.Get("encryption")
	if l.Encryption == "" {
		l.Encryption = "none"
	}
	l.Network = strings.ToLower(q.Get("type"))
	if l.Network == "" || l.Network == "tcp" {
		l.Network = "raw"
	}
	if l.Network == "splithttp" {
		l.Network = "xhttp"
	}
	switch l.Network {
	case "raw", "ws", "grpc", "httpupgrade", "xhttp":
	default:
		return nil, fmt.Errorf("unsupported transport type %q", l.Network)
	}
	l.Security = strings.ToLower(q.Get("security"))
	if l.Security == "" {
		l.Security = "none"
	}
	switch l.Security {
	case "none", "tls", "reality":
	default:
		return nil, fmt.Errorf("unsupported security %q", l.Security)
	}
	l.SNI = q.Get("sni")
	if l.SNI == "" {
		l.SNI = q.Get("peer")
	}
	l.FP = q.Get("fp")
	if a := q.Get("alpn"); a != "" {
		for _, p := range strings.Split(a, ",") {
			if p = strings.TrimSpace(p); p != "" {
				l.ALPN = append(l.ALPN, p)
			}
		}
	}
	l.Insecure = q.Get("allowInsecure") == "1" || q.Get("allowInsecure") == "true" || q.Get("insecure") == "1"
	l.PBK = q.Get("pbk")
	l.SID = q.Get("sid")
	l.SPX = q.Get("spx")
	l.PQV = q.Get("pqv")
	l.Path = q.Get("path")
	l.Host = q.Get("host")
	l.Service = q.Get("serviceName")
	l.Authority = q.Get("authority")
	l.Mode = q.Get("mode")
	l.HeaderType = q.Get("headerType")
	l.Extra = q.Get("extra")
	l.ECH = q.Get("ech")
	if l.Security == "reality" && l.PBK == "" {
		return nil, errors.New("reality requires pbk (public key)")
	}
	return l, nil
}

// OutboundJSON builds Xray outbound JSON for the link.
func (l *VLESSLink) OutboundJSON() ([]byte, error) {
	user := map[string]any{"id": l.UUID, "encryption": l.Encryption}
	if l.Flow != "" {
		user["flow"] = l.Flow
	}
	stream := map[string]any{"network": l.Network, "security": l.Security}

	switch l.Security {
	case "tls":
		t := map[string]any{"allowInsecure": l.Insecure}
		if l.SNI != "" {
			t["serverName"] = l.SNI
		}
		if l.FP != "" {
			t["fingerprint"] = l.FP
		}
		if len(l.ALPN) > 0 {
			t["alpn"] = l.ALPN
		}
		if l.ECH != "" {
			t["echConfigList"] = l.ECH
		}
		stream["tlsSettings"] = t
	case "reality":
		fp := l.FP
		if fp == "" {
			fp = "chrome"
		}
		r := map[string]any{"publicKey": l.PBK, "fingerprint": fp, "serverName": l.SNI}
		if l.SID != "" {
			r["shortId"] = l.SID
		}
		if l.SPX != "" {
			r["spiderX"] = l.SPX
		}
		if l.PQV != "" {
			r["mldsa65Verify"] = l.PQV
		}
		stream["realitySettings"] = r
	}

	switch l.Network {
	case "raw":
		if l.HeaderType == "http" {
			req := map[string]any{}
			if l.Host != "" {
				req["headers"] = map[string]any{"Host": strings.Split(l.Host, ",")}
			}
			if l.Path != "" {
				req["path"] = strings.Split(l.Path, ",")
			}
			stream["rawSettings"] = map[string]any{"header": map[string]any{"type": "http", "request": req}}
		}
	case "ws":
		ws := map[string]any{"path": orDefault(l.Path, "/")}
		if l.Host != "" {
			ws["host"] = l.Host
		}
		stream["wsSettings"] = ws
	case "httpupgrade":
		hu := map[string]any{"path": orDefault(l.Path, "/")}
		if l.Host != "" {
			hu["host"] = l.Host
		}
		stream["httpupgradeSettings"] = hu
	case "grpc":
		g := map[string]any{"serviceName": l.Service, "multiMode": l.Mode == "multi"}
		if l.Authority != "" {
			g["authority"] = l.Authority
		}
		stream["grpcSettings"] = g
	case "xhttp":
		x := map[string]any{"path": orDefault(l.Path, "/")}
		if l.Host != "" {
			x["host"] = l.Host
		}
		if l.Mode != "" {
			x["mode"] = l.Mode
		}
		if l.Extra != "" {
			var extra any
			if err := json.Unmarshal([]byte(l.Extra), &extra); err != nil {
				return nil, fmt.Errorf("xhttp extra: %w", err)
			}
			x["extra"] = extra
		}
		stream["xhttpSettings"] = x
	}

	out := map[string]any{
		"tag":      "proxy",
		"protocol": "vless",
		"settings": map[string]any{
			"vnext": []any{map[string]any{
				"address": l.Address,
				"port":    l.Port,
				"users":   []any{user},
			}},
		},
		"streamSettings": stream,
	}
	return json.Marshal(out)
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
