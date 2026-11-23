package checker

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	core "github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/infra/conf/serial"

	_ "github.com/xtls/xray-core/proxy/freedom"
	_ "github.com/xtls/xray-core/proxy/vless/inbound"

	"uptimer/internal/model"
)

func TestParseCodes(t *testing.T) {
	r, err := ParseCodes("200-299, 301, 4xx")
	if err != nil {
		t.Fatal(err)
	}
	for code, want := range map[int]bool{200: true, 250: true, 299: true, 300: false, 301: true, 404: true, 500: false} {
		if got := codeAccepted(code, r); got != want {
			t.Errorf("code %d: got %v want %v", code, got, want)
		}
	}
	for _, bad := range []string{"abc", "300-200", "99", "6xx"} {
		if _, err := ParseCodes(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
	if r, _ := ParseCodes(""); !codeAccepted(204, r) || codeAccepted(404, r) {
		t.Error("empty spec must mean 200-299")
	}
}

func TestCheckHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("X-Cache", "HIT")
	ok := []model.HeaderExpect{
		{Name: "content-type", Op: "contains", Value: "JSON"},
		{Name: "X-Cache", Op: "equals", Value: "HIT"},
		{Name: "X-Cache", Op: "exists"},
		{Name: "X-Powered-By", Op: "absent"},
		{Name: "Content-Type", Op: "regex", Value: `^application/\w+`},
	}
	if msg := CheckHeaders(h, ok); msg != "" {
		t.Fatal(msg)
	}
	for _, e := range []model.HeaderExpect{
		{Name: "X-Cache", Op: "equals", Value: "MISS"},
		{Name: "X-Missing", Op: "exists"},
		{Name: "X-Cache", Op: "absent"},
		{Name: "Content-Type", Op: "regex", Value: `^text/`},
	} {
		if CheckHeaders(h, []model.HeaderExpect{e}) == "" {
			t.Errorf("expected failure for %+v", e)
		}
	}
}

func TestCheckKeyword(t *testing.T) {
	body := []byte("<html>status: OK all systems</html>")
	if CheckKeyword(body, "OK all", false, false) != "" {
		t.Error("plain keyword should match")
	}
	if CheckKeyword(body, "FAIL", false, false) == "" {
		t.Error("missing keyword should fail")
	}
	if CheckKeyword(body, "FAIL", false, true) != "" {
		t.Error("inverted missing keyword should pass")
	}
	if CheckKeyword(body, `status:\s+OK`, true, false) != "" {
		t.Error("regex keyword should match")
	}
}

func TestParseExpectHeaders(t *testing.T) {
	list, err := ParseExpectHeaders("Content-Type contains json\nX-Cache exists\n# comment\nServer: equals nginx 1.2")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[2].Name != "Server" || list[2].Value != "nginx 1.2" || list[1].Op != "exists" {
		t.Fatalf("unexpected %+v", list)
	}
	if _, err := ParseExpectHeaders("X bad"); err == nil {
		t.Error("expected error for unknown op")
	}
}

func newTestServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.Header().Set("X-App", "uptimer-test")
			fmt.Fprint(w, "hello healthy world")
		case "/slow":
			time.Sleep(2 * time.Second)
		case "/redirect":
			http.Redirect(w, r, "/ok", http.StatusFound)
		case "/auth":
			if r.Header.Get("Authorization") != "Bearer secret" {
				w.WriteHeader(http.StatusUnauthorized)
			}
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
}

func TestHTTPCheck(t *testing.T) {
	srv := newTestServer()
	defer srv.Close()
	c := New(nil)
	ctx := context.Background()
	base := model.Monitor{Type: model.TypeHTTP, TimeoutSec: 5, MaxRedirects: 10}

	cases := []struct {
		name string
		mod  func(m *model.Monitor)
		ok   bool
		msg  string
	}{
		{"ok", func(m *model.Monitor) { m.URL = srv.URL + "/ok" }, true, ""},
		{"500", func(m *model.Monitor) { m.URL = srv.URL + "/err" }, false, "status code 500"},
		{"500 accepted", func(m *model.Monitor) { m.URL = srv.URL + "/err"; m.AcceptedCodes = "5xx" }, true, ""},
		{"keyword", func(m *model.Monitor) { m.URL = srv.URL + "/ok"; m.Keyword = "healthy" }, true, ""},
		{"keyword missing", func(m *model.Monitor) { m.URL = srv.URL + "/ok"; m.Keyword = "broken" }, false, "not found"},
		{"header", func(m *model.Monitor) {
			m.URL = srv.URL + "/ok"
			m.ExpectHeaders = []model.HeaderExpect{{Name: "X-App", Op: "equals", Value: "nope"}}
		}, false, "header X-App"},
		{"timeout", func(m *model.Monitor) { m.URL = srv.URL + "/slow"; m.TimeoutSec = 1 }, false, "timeout"},
		{"redirect followed", func(m *model.Monitor) { m.URL = srv.URL + "/redirect"; m.Keyword = "healthy" }, true, ""},
		{"redirect not followed", func(m *model.Monitor) { m.URL = srv.URL + "/redirect"; m.MaxRedirects = 0 }, false, "302"},
		{"request headers", func(m *model.Monitor) {
			m.URL = srv.URL + "/auth"
			m.Headers = map[string]string{"Authorization": "Bearer secret"}
		}, true, ""},
		{"refused", func(m *model.Monitor) { m.URL = "http://127.0.0.1:1/" }, false, "refused"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := base
			tc.mod(&m)
			r := c.Check(ctx, &m)
			if r.OK != tc.ok {
				t.Fatalf("ok=%v msg=%q", r.OK, r.Message)
			}
			if tc.msg != "" && !strings.Contains(r.Message, tc.msg) {
				t.Fatalf("message %q does not contain %q", r.Message, tc.msg)
			}
		})
	}
}

func TestParseVLESS(t *testing.T) {
	link := "vless://0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90@example.com:443?type=tcp&security=reality&pbk=Z84J2IelR9ch3k8VtlVhhs5ycBUlXA7wHBWcBrjqnAw&sid=6ba85179e30d4fc2&sni=www.microsoft.com&fp=chrome&flow=xtls-rprx-vision&spx=%2F#My%20Server"
	l, err := ParseVLESS(link)
	if err != nil {
		t.Fatal(err)
	}
	if l.Address != "example.com" || l.Port != 443 || l.Security != "reality" || l.Network != "raw" ||
		l.Flow != "xtls-rprx-vision" || l.SID != "6ba85179e30d4fc2" || l.SNI != "www.microsoft.com" || l.Name != "My Server" || l.SPX != "/" {
		t.Fatalf("unexpected %+v", l)
	}
	if _, err := BuildXrayConfig(link); err != nil {
		t.Fatalf("build reality config: %v", err)
	}

	others := []string{
		"vless://0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90@1.2.3.4:443?type=ws&security=tls&sni=a.com&path=%2Fws&host=a.com",
		"vless://0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90@[2001:db8::1]:443?type=grpc&security=tls&serviceName=svc&mode=multi",
		"vless://0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90@a.com:443?type=xhttp&security=reality&pbk=Z84J2IelR9ch3k8VtlVhhs5ycBUlXA7wHBWcBrjqnAw&sni=a.com&path=%2Fx&mode=auto",
		"vless://0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90@a.com:80?type=httpupgrade&path=%2Fup",
		"vless://0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90@a.com:80?type=tcp&headerType=http&host=a.com&path=%2F",
	}
	for _, link := range others {
		if _, err := BuildXrayConfig(link); err != nil {
			t.Errorf("%s: %v", link, err)
		}
	}
	for _, bad := range []string{
		"vmess://abc",
		"vless://@a.com:443",
		"vless://id@a.com",
		"vless://id@a.com:443?security=reality",
		"vless://id@a.com:443?type=kcp2",
	} {
		if _, err := ParseVLESS(bad); err == nil {
			t.Errorf("expected error for %s", bad)
		}
	}
}

// TestVLESSEndToEnd starts a local Xray VLESS server and checks an HTTP target through it.
func TestVLESSEndToEnd(t *testing.T) {
	target := newTestServer()
	defer target.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	const id = "0b2a4bfa-5c1b-4a3e-9a3e-1d2f6c7b8a90"
	serverJSON := fmt.Sprintf(`{"log":{"loglevel":"none"},
		"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vless",
			"settings":{"clients":[{"id":"%s"}],"decryption":"none"},
			"streamSettings":{"network":"ws","wsSettings":{"path":"/tun"}}}],
		"outbounds":[{"protocol":"freedom"}]}`, port, id)
	cfg, err := serial.LoadJSONConfig(strings.NewReader(serverJSON))
	if err != nil {
		t.Fatal(err)
	}
	server, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	pool := NewVLESSPool()
	defer pool.Close()
	c := New(pool)
	m := &model.Monitor{
		ID: 1, Type: model.TypeVLESS, TimeoutSec: 5, MaxRedirects: 10,
		URL:       target.URL + "/ok",
		Keyword:   "healthy",
		VLESSLink: fmt.Sprintf("vless://%s@127.0.0.1:%d?type=ws&path=%%2Ftun#local", id, port),
	}
	r := c.Check(context.Background(), m)
	if !r.OK {
		t.Fatalf("expected OK, got %q", r.Message)
	}

	// Wrong UUID must fail.
	m.VLESSLink = fmt.Sprintf("vless://11111111-2222-3333-4444-555555555555@127.0.0.1:%d?type=ws&path=%%2Ftun", port)
	m.TimeoutSec = 3
	if r := c.Check(context.Background(), m); r.OK {
		t.Fatal("expected failure with wrong uuid")
	} else {
		t.Logf("wrong uuid: %s", r.Message)
	}
}

// TestVLESSLinkIntegration checks a real server: VLESS_TEST_LINK="vless://..." go test -run Integration ./internal/checker/
// (REALITY server and client can not be hosted in one process, so REALITY is verified against a real/standalone server).
func TestVLESSLinkIntegration(t *testing.T) {
	link := os.Getenv("VLESS_TEST_LINK")
	if link == "" {
		t.Skip("VLESS_TEST_LINK is not set")
	}
	pool := NewVLESSPool()
	defer pool.Close()
	c := New(pool)
	m := &model.Monitor{ID: 1, Type: model.TypeVLESS, TimeoutSec: 15, MaxRedirects: 10, AcceptedCodes: "200-299", VLESSLink: link}
	for i := 0; i < 2; i++ { // second run reuses the cached instance
		r := c.Check(context.Background(), m)
		if !r.OK {
			t.Fatalf("check %d failed: %s", i, r.Message)
		}
		t.Logf("check %d: %s in %dms", i, r.Message, r.LatencyMs)
	}
}
