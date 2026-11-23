// Package notify delivers notifications to Telegram with rate limiting.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"uptimer/internal/model"
)

// RetryAfterError is returned when Telegram asks to slow down (HTTP 429).
type RetryAfterError struct{ After time.Duration }

func (e *RetryAfterError) Error() string { return fmt.Sprintf("telegram: retry after %s", e.After) }

// Telegram is a minimal Bot API client.
type Telegram struct {
	APIURL string
	Client *http.Client
}

func NewTelegram(apiURL string) *Telegram {
	return &Telegram{
		APIURL: strings.TrimRight(apiURL, "/"),
		// Proxy from environment allows HTTPS_PROXY for networks where api.telegram.org is blocked.
		Client: &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			MaxIdleConns:        2,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 10 * time.Second,
		}},
	}
}

// Send posts an HTML formatted message.
func (t *Telegram) Send(ctx context.Context, n *model.Notification, text string) error {
	form := url.Values{}
	form.Set("chat_id", n.ChatID)
	form.Set("text", text)
	form.Set("parse_mode", "HTML")
	form.Set("disable_web_page_preview", "true")
	if n.ThreadID != 0 {
		form.Set("message_thread_id", strconv.FormatInt(n.ThreadID, 10))
	}
	if n.Silent {
		form.Set("disable_notification", "true")
	}
	endpoint := t.APIURL + "/bot" + n.BotToken + "/sendMessage"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := t.Client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			// do not leak the bot token through the URL in logs
			return fmt.Errorf("telegram request failed: %w", uerr.Err)
		}
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var r struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal(body, &r)
	if resp.StatusCode == http.StatusTooManyRequests {
		after := time.Duration(r.Parameters.RetryAfter) * time.Second
		if after <= 0 {
			after = 5 * time.Second
		}
		return &RetryAfterError{After: after}
	}
	if !r.OK {
		desc := r.Description
		if desc == "" {
			desc = resp.Status
		}
		return fmt.Errorf("telegram: %s", desc)
	}
	return nil
}

// Event kinds.
const (
	KindDown     = "down"
	KindUp       = "up"
	KindReminder = "reminder"
	KindTest     = "test"
)

// Event describes a monitor status change to be reported.
type Event struct {
	Kind      string
	Monitor   *model.Monitor
	Message   string
	LatencyMs int
	At        time.Time
	DownSince time.Time
}

// Format renders an event as Telegram HTML.
func Format(ev Event, loc *time.Location) string {
	var sb strings.Builder
	name := html.EscapeString(ev.Monitor.Name)
	switch ev.Kind {
	case KindDown:
		sb.WriteString("🔴 <b>" + name + "</b> is DOWN\n")
	case KindReminder:
		fmt.Fprintf(&sb, "🔴 <b>%s</b> is still DOWN (for %s)\n", name, humanDuration(ev.At.Sub(ev.DownSince)))
	case KindUp:
		sb.WriteString("🟢 <b>" + name + "</b> is UP")
		if !ev.DownSince.IsZero() {
			sb.WriteString(" (was down " + humanDuration(ev.At.Sub(ev.DownSince)) + ")")
		}
		sb.WriteString("\n")
	case KindTest:
		sb.WriteString("✅ <b>Uptimer</b>: test notification\n")
	}
	if ev.Message != "" {
		sb.WriteString(html.EscapeString(ev.Message) + "\n")
	}
	if ev.Kind == KindUp && ev.LatencyMs > 0 {
		fmt.Fprintf(&sb, "Latency: %d ms\n", ev.LatencyMs)
	}
	if ev.Kind != KindTest {
		target := ev.Monitor.URL
		if ev.Monitor.Type == model.TypeVLESS {
			target = "vless " + vlessName(ev.Monitor.VLESSLink)
		}
		if target != "" {
			sb.WriteString("<code>" + html.EscapeString(target) + "</code>\n")
		}
	}
	sb.WriteString("<i>" + ev.At.In(loc).Format("2006-01-02 15:04:05 MST") + "</i>")
	return sb.String()
}

// vlessName returns host:port#name of a link without credentials.
func vlessName(link string) string {
	u, err := url.Parse(strings.TrimSpace(link))
	if err != nil {
		return ""
	}
	s := u.Host
	if u.Fragment != "" {
		s += " #" + u.Fragment
	}
	return s
}

func humanDuration(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Minute {
		return d.String()
	}
	days := d / (24 * time.Hour)
	d -= days * 24 * time.Hour
	h := d / time.Hour
	d -= h * time.Hour
	m := d / time.Minute
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, h, m)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	default:
		return fmt.Sprintf("%dm", m)
	}
}
