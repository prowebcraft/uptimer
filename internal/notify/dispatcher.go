package notify

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"uptimer/internal/model"
)

// Sender delivers a message to a notification channel.
type Sender interface {
	Send(ctx context.Context, n *model.Notification, text string) error
}

type job struct {
	n    *model.Notification
	text string
}

// Dispatcher queues messages and sends them in the background, respecting
// Telegram limits: global rate (~25 msg/s) and one message per second per chat.
type Dispatcher struct {
	sender     Sender
	queue      chan job
	globalGap  time.Duration
	perChatGap time.Duration
	maxRetries int

	mu       sync.Mutex
	lastChat map[string]time.Time
	wg       sync.WaitGroup
}

func NewDispatcher(sender Sender) *Dispatcher {
	return &Dispatcher{
		sender:     sender,
		queue:      make(chan job, 500),
		globalGap:  40 * time.Millisecond,
		perChatGap: 1100 * time.Millisecond,
		maxRetries: 3,
		lastChat:   map[string]time.Time{},
	}
}

// Enqueue adds a message for each notification; drops it when the queue is full.
func (d *Dispatcher) Enqueue(list []*model.Notification, text string) {
	for _, n := range list {
		select {
		case d.queue <- job{n: n, text: text}:
		default:
			slog.Warn("notification queue is full, message dropped", "notification", n.Name)
		}
	}
}

// SendNow sends synchronously (used for test messages from UI).
func (d *Dispatcher) SendNow(ctx context.Context, n *model.Notification, text string) error {
	d.waitChat(ctx, n.ChatID)
	return d.sender.Send(ctx, n, text)
}

// Run processes the queue until ctx is cancelled, then drains it with a short deadline.
func (d *Dispatcher) Run(ctx context.Context) {
	d.wg.Add(1)
	defer d.wg.Done()
	for {
		select {
		case <-ctx.Done():
			drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			for {
				select {
				case j := <-d.queue:
					d.deliver(drainCtx, j)
				default:
					cancel()
					return
				}
			}
		case j := <-d.queue:
			d.deliver(ctx, j)
			time.Sleep(d.globalGap)
		}
	}
}

// Wait blocks until Run returns.
func (d *Dispatcher) Wait() { d.wg.Wait() }

func (d *Dispatcher) waitChat(ctx context.Context, chat string) {
	d.mu.Lock()
	next := d.lastChat[chat].Add(d.perChatGap)
	now := time.Now()
	if next.Before(now) {
		next = now
	}
	d.lastChat[chat] = next
	d.mu.Unlock()
	if wait := time.Until(next); wait > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}
}

func (d *Dispatcher) deliver(ctx context.Context, j job) {
	for attempt := 0; attempt <= d.maxRetries; attempt++ {
		d.waitChat(ctx, j.n.ChatID)
		sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := d.sender.Send(sendCtx, j.n, j.text)
		cancel()
		if err == nil {
			return
		}
		var ra *RetryAfterError
		wait := time.Duration(attempt+1) * 2 * time.Second
		if errors.As(err, &ra) {
			wait = ra.After
		}
		slog.Warn("notification failed", "notification", j.n.Name, "attempt", attempt+1, "err", err)
		if attempt == d.maxRetries || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
