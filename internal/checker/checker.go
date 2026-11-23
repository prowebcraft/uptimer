// Package checker performs monitor checks.
package checker

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"uptimer/internal/model"
)

// DefaultVLESSTarget is used when a VLESS monitor has no URL set.
const DefaultVLESSTarget = "https://cp.cloudflare.com/generate_204"

const maxBody = 1 << 20 // 1 MiB

// Result of a single check.
type Result struct {
	OK        bool
	Message   string
	LatencyMs int
	HTTPCode  int
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// Checker runs checks; it is safe for concurrent use.
type Checker struct {
	vless     *VLESSPool
	userAgent string
}

func New(vless *VLESSPool) *Checker {
	return &Checker{vless: vless, userAgent: "Uptimer/1.0 (+uptime monitor)"}
}

// Check runs a check for the monitor honoring its timeout.
func (c *Checker) Check(ctx context.Context, m *model.Monitor) Result {
	timeout := time.Duration(m.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	switch m.Type {
	case model.TypeVLESS:
		if c.vless == nil {
			return Result{Message: "vless support is disabled"}
		}
		dial, err := c.vless.Dialer(m.ID, m.VLESSLink)
		if err != nil {
			return Result{Message: "vless: " + err.Error()}
		}
		target := m.URL
		if target == "" {
			target = DefaultVLESSTarget
		}
		r := c.checkHTTP(ctx, m, target, dial)
		if !r.OK {
			if strings.Contains(r.Message, "closed pipe") || strings.HasSuffix(r.Message, ": EOF") || r.Message == "EOF" {
				r.Message = "tunnel closed by proxy (server unreachable, wrong uuid/keys or blocked)"
			}
			r.Message = "via vless: " + r.Message
		}
		return r
	default:
		return c.checkHTTP(ctx, m, m.URL, nil)
	}
}

func (c *Checker) checkHTTP(ctx context.Context, m *model.Monitor, target string, dial dialFunc) Result {
	codes, err := ParseCodes(m.AcceptedCodes)
	if err != nil {
		return Result{Message: err.Error()}
	}
	method := m.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if m.Body != "" {
		body = strings.NewReader(m.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return Result{Message: "bad request: " + err.Error()}
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "*/*")
	for k, v := range m.Headers {
		if strings.EqualFold(k, "host") {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}

	tr := &http.Transport{
		Proxy:                  nil,
		DisableKeepAlives:      true, // fresh connection every check; nothing idle kept in memory
		TLSHandshakeTimeout:    time.Duration(m.TimeoutSec) * time.Second,
		ResponseHeaderTimeout:  time.Duration(m.TimeoutSec) * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		ForceAttemptHTTP2:      true,
		TLSClientConfig:        &tls.Config{InsecureSkipVerify: m.IgnoreTLS}, //nolint:gosec // user option
	}
	if dial != nil {
		tr.DialContext = dial
	} else {
		tr.DialContext = (&net.Dialer{Timeout: time.Duration(m.TimeoutSec) * time.Second, KeepAlive: -1}).DialContext
	}
	defer tr.CloseIdleConnections()

	maxRedirects := m.MaxRedirects
	client := &http.Client{
		Transport: tr,
		CheckRedirect: func(_ *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}

	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return Result{Message: describeErr(err), LatencyMs: int(time.Since(start).Milliseconds())}
	}
	defer resp.Body.Close()

	var data []byte
	if m.Keyword != "" {
		data, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
	} else {
		_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
	}
	latency := int(time.Since(start).Milliseconds())
	res := Result{LatencyMs: latency, HTTPCode: resp.StatusCode}
	if err != nil && !errors.Is(err, io.EOF) {
		res.Message = "read body: " + describeErr(err)
		return res
	}
	if !codeAccepted(resp.StatusCode, codes) {
		res.Message = fmt.Sprintf("status code %d not in accepted [%s]", resp.StatusCode, displayCodes(m.AcceptedCodes))
		return res
	}
	if msg := CheckHeaders(resp.Header, m.ExpectHeaders); msg != "" {
		res.Message = msg
		return res
	}
	if msg := CheckKeyword(bytes.ToValidUTF8(data, nil), m.Keyword, m.KeywordRegex, m.KeywordInvert); msg != "" {
		res.Message = msg
		return res
	}
	res.OK = true
	res.Message = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	return res
}

func displayCodes(s string) string {
	if strings.TrimSpace(s) == "" {
		return "200-299"
	}
	return s
}

func describeErr(err error) string {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		err = uerr.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		return "timeout"
	}
	return err.Error()
}
