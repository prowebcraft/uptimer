package web

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"net/url"
	"slices"
	"strings"
	"time"

	"uptimer/internal/model"
)

const (
	chartW = 1000
	chartH = 180
)

type chartPoint struct {
	X, Y float64
}

type chartData struct {
	Line     string       // polyline points of latency (UP beats)
	Downs    []chartPoint // X positions of DOWN beats
	Pendings []chartPoint
	MaxMs    int
	From, To string
	Empty    bool
	W, H     int
}

// buildChart renders 24h latency series into SVG coordinates (downsampled to chart width).
func buildChart(beats []model.Heartbeat, loc *time.Location) chartData {
	c := chartData{W: chartW, H: chartH}
	if len(beats) == 0 {
		c.Empty = true
		return c
	}
	start, end := beats[0].CreatedAt, beats[len(beats)-1].CreatedAt
	span := end.Sub(start).Seconds()
	if span <= 0 {
		span = 1
	}
	// cap Y axis at p98 latency so one spike does not flatten the chart
	var lats []int
	for _, b := range beats {
		if b.Status == model.StatusUp {
			lats = append(lats, b.LatencyMs)
		}
	}
	maxMs := 100
	if len(lats) > 0 {
		slices.Sort(lats)
		maxMs = lats[min(len(lats)-1, len(lats)*98/100)]
		maxMs = max(maxMs*11/10, 10)
	}
	c.MaxMs = maxMs
	xOf := func(t time.Time) float64 { return t.Sub(start).Seconds() / span * chartW }

	// bucket by pixel column (average)
	type agg struct{ sum, n int }
	buckets := map[int]*agg{}
	var cols []int
	for _, b := range beats {
		x := xOf(b.CreatedAt)
		switch b.Status {
		case model.StatusUp:
			col := int(x)
			a := buckets[col]
			if a == nil {
				a = &agg{}
				buckets[col] = a
				cols = append(cols, col)
			}
			a.sum += b.LatencyMs
			a.n++
		case model.StatusDown:
			c.Downs = append(c.Downs, chartPoint{X: x})
		case model.StatusPending:
			c.Pendings = append(c.Pendings, chartPoint{X: x})
		}
	}
	var sb strings.Builder
	for _, col := range cols {
		a := buckets[col]
		v := min(a.sum/a.n, maxMs)
		y := chartH - float64(v)/float64(maxMs)*(chartH-10)
		fmt.Fprintf(&sb, "%d,%.1f ", col, y)
	}
	c.Line = sb.String()
	c.From = start.In(loc).Format("02.01 15:04")
	c.To = end.In(loc).Format("02.01 15:04")
	return c
}

// assetVersion is a short content hash of embedded static files used for cache busting.
var assetVersion = func() string {
	h := sha256.New()
	_ = fs.WalkDir(staticFS, "static", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := staticFS.ReadFile(path)
			h.Write(b)
		}
		return nil
	})
	return hex.EncodeToString(h.Sum(nil))[:10]
}()

func (s *Server) funcs() template.FuncMap {
	return template.FuncMap{
		"asset": func(p string) string { return "/static/" + p + "?v=" + assetVersion },
		"fmtTime": func(t time.Time) string {
			if t.IsZero() {
				return "—"
			}
			return t.In(s.loc).Format("2006-01-02 15:04:05")
		},
		"ago": func(t time.Time) string {
			if t.IsZero() {
				return "never"
			}
			d := time.Since(t).Round(time.Second)
			switch {
			case d < time.Minute:
				return fmt.Sprintf("%ds ago", int(d.Seconds()))
			case d < time.Hour:
				return fmt.Sprintf("%dm ago", int(d.Minutes()))
			case d < 48*time.Hour:
				return fmt.Sprintf("%dh ago", int(d.Hours()))
			default:
				return fmt.Sprintf("%dd ago", int(d.Hours()/24))
			}
		},
		"since": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			d := time.Since(t).Round(time.Minute)
			if d < time.Minute {
				return "<1m"
			}
			h := int(d.Hours())
			m := int(d.Minutes()) % 60
			if h >= 24 {
				return fmt.Sprintf("%dd %dh", h/24, h%24)
			}
			if h > 0 {
				return fmt.Sprintf("%dh %dm", h, m)
			}
			return fmt.Sprintf("%dm", m)
		},
		"uptime": func(st model.Stats) string {
			u := st.Uptime()
			if u < 0 {
				return "—"
			}
			if u == 100 {
				return "100%"
			}
			return fmt.Sprintf("%.2f%%", u)
		},
		"uptimeClass": func(st model.Stats) string {
			u := st.Uptime()
			switch {
			case u < 0:
				return "muted"
			case u >= 99:
				return "up"
			case u >= 95:
				return "pending"
			default:
				return "down"
			}
		},
		"has": func(list []int64, id int64) bool { return slices.Contains(list, id) },
		"seq": func(n int) []int {
			if n <= 0 {
				return nil
			}
			return make([]int, n)
		},
		"vlessHost": func(link string) string {
			u, err := url.Parse(link)
			if err != nil {
				return ""
			}
			s := u.Host
			if u.Fragment != "" {
				s += " #" + u.Fragment
			}
			return s
		},
		"maskToken": func(t string) string {
			if i := strings.IndexByte(t, ':'); i > 0 {
				return t[:i] + ":••••••"
			}
			return "••••••"
		},
		"truncate": func(s string, n int) string {
			if len([]rune(s)) <= n {
				return s
			}
			return string([]rune(s)[:n]) + "…"
		},
		"err": func(errs map[string]string, key string) string { return errs[key] },
	}
}
