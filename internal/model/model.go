// Package model contains domain types shared across the application.
package model

import "time"

// Status of a monitor heartbeat. Values match Uptime Kuma semantics.
type Status int8

const (
	StatusDown    Status = 0
	StatusUp      Status = 1
	StatusPending Status = 2
	StatusPaused  Status = 3
	StatusUnknown Status = -1
)

func (s Status) String() string {
	switch s {
	case StatusDown:
		return "DOWN"
	case StatusUp:
		return "UP"
	case StatusPending:
		return "PENDING"
	case StatusPaused:
		return "PAUSED"
	default:
		return "UNKNOWN"
	}
}

// CSS returns a short class name used in templates.
func (s Status) CSS() string {
	switch s {
	case StatusDown:
		return "down"
	case StatusUp:
		return "up"
	case StatusPending:
		return "pending"
	case StatusPaused:
		return "paused"
	default:
		return "unknown"
	}
}

// Monitor types.
const (
	TypeHTTP  = "http"
	TypeVLESS = "vless"
)

// HeaderExpect describes an assertion on a response header.
type HeaderExpect struct {
	Name  string `json:"name"`
	Op    string `json:"op"` // exists | absent | equals | contains | regex
	Value string `json:"value"`
}

// Monitor is a configured check.
type Monitor struct {
	ID               int64
	Name             string
	Type             string
	URL              string
	Method           string
	Headers          map[string]string
	Body             string
	IntervalSec      int
	TimeoutSec       int
	RetryIntervalSec int
	MaxRetries       int
	AcceptedCodes    string
	Keyword          string
	KeywordInvert    bool
	KeywordRegex     bool
	ExpectHeaders    []HeaderExpect
	IgnoreTLS        bool
	MaxRedirects     int
	VLESSLink        string
	Active           bool

	// Notification throttling.
	NotifyCooldownSec int  // minimal pause between DOWN notifications
	ResendEvery       int  // remind every N checks while DOWN (0 = off)
	NotifyOnRecovery  bool // send UP notification after DOWN

	NotificationIDs []int64

	CreatedAt time.Time
	UpdatedAt time.Time
}

// Heartbeat is a single check result.
type Heartbeat struct {
	ID        int64
	MonitorID int64
	Status    Status
	LatencyMs int
	HTTPCode  int
	Message   string
	Important bool // status change (UP<->DOWN)
	CreatedAt time.Time
}

// Notification is a Telegram notification channel.
type Notification struct {
	ID        int64
	Name      string
	BotToken  string
	ChatID    string
	ThreadID  int64
	Silent    bool
	IsDefault bool
}

// MonitorState is the persisted runtime state of a monitor's state machine.
type MonitorState struct {
	MonitorID      int64
	LastStatus     Status
	LastStable     Status // last UP or DOWN status
	FailCount      int
	DownCount      int  // checks since monitor became DOWN
	DownNotified   bool // DOWN notification was actually sent
	LastNotifiedAt time.Time
	DownSince      time.Time
}

// Stats is an aggregated uptime summary.
type Stats struct {
	Up         int64
	Down       int64
	LatencySum int64
	LatencyCnt int64
}

// Uptime returns percentage of successful checks (or -1 when no data).
func (s Stats) Uptime() float64 {
	total := s.Up + s.Down
	if total == 0 {
		return -1
	}
	return float64(s.Up) * 100 / float64(total)
}

// AvgLatency returns average latency in ms.
func (s Stats) AvgLatency() int64 {
	if s.LatencyCnt == 0 {
		return 0
	}
	return s.LatencySum / s.LatencyCnt
}
