package notify

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const (
	outboxKeep   = 50                 // more than this waiting means something else is wrong: the oldest go
	outboxMaxAge = 7 * 24 * time.Hour // a message older than this says nothing useful any more
	retryFirst   = time.Minute
	retryMax     = time.Hour
)

// Outbox is a Telegram whose messages are not lost when it cannot be reached. Everything it is given
// is an alert that is sent once and never repeated, so a message is written to disk before the first
// attempt and stays there until Telegram has taken it, across restarts.
type Outbox struct {
	*Telegram
	Path string
	Now  func() time.Time

	sending sync.Mutex // one delivery at a time, so messages arrive in order and never twice
	mu      sync.Mutex
	waiting []queued
	next    time.Time // no attempt before this
	tries   int
	nudge   chan struct{}
	lastErr string
}

type queued struct {
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// NewOutbox loads what an earlier process could not deliver.
func NewOutbox(t *Telegram, path string) *Outbox {
	o := &Outbox{Telegram: t, Path: path, Now: time.Now, nudge: make(chan struct{}, 1)}
	b, err := os.ReadFile(path) //nolint:gosec // our own data directory
	if err == nil {
		err = json.Unmarshal(b, &o.waiting)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Error("could not read the messages still to be sent", "err", err)
	}
	return o
}

// Send records a message (Telegram HTML, see Text) and tries to deliver it at once.
func (o *Outbox) Send(ctx context.Context, text string) {
	o.Queue(text)
	o.Flush(ctx)
}

// Queue records a message and leaves the delivery to Run, for a caller that cannot wait for Telegram.
func (o *Outbox) Queue(text string) {
	slog.Info("notify", "text", text)
	if !o.Configured() {
		return
	}
	o.mu.Lock()
	o.waiting = append(o.waiting, queued{Text: text, At: o.Now()})
	if n := len(o.waiting) - outboxKeep; n > 0 {
		slog.Error("too many undelivered messages, dropping the oldest", "dropped", n)
		o.waiting = append([]queued{}, o.waiting[n:]...)
	}
	o.saveLocked()
	o.mu.Unlock()
	select {
	case o.nudge <- struct{}{}:
	default:
	}
}

// Run retries undelivered messages until ctx ends.
func (o *Outbox) Run(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		o.Flush(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-o.nudge:
		}
	}
}

// Flush delivers what is waiting, unless the last failure was too recent.
func (o *Outbox) Flush(ctx context.Context) {
	if !o.Configured() {
		return
	}
	o.sending.Lock()
	defer o.sending.Unlock()
	for ctx.Err() == nil {
		o.mu.Lock()
		for len(o.waiting) > 0 && o.Now().Sub(o.waiting[0].At) > outboxMaxAge {
			slog.Error("giving up on a message that could not be delivered for a week", "text", o.waiting[0].Text)
			o.waiting = o.waiting[1:]
			o.saveLocked()
		}
		if len(o.waiting) == 0 || o.Now().Before(o.next) {
			o.mu.Unlock()
			return
		}
		m := o.waiting[0]
		o.mu.Unlock()

		err := o.deliver(ctx, m.Text)
		if se, ok := errors.AsType[*statusError](err); ok && se.Code == 400 {
			err = o.post(ctx, plain(m.Text), "") // the formatting was refused: the words matter more
		}

		o.mu.Lock()
		if err != nil {
			wait := min(retryFirst<<min(o.tries, 10), retryMax)
			if se, ok := errors.AsType[*statusError](err); ok {
				wait = max(wait, se.RetryAfter)
			}
			o.tries++
			o.next, o.lastErr = o.Now().Add(wait), err.Error()
			slog.Warn("notify failed; it is tried again", "err", err, "waiting", len(o.waiting), "retry_in", wait)
			o.mu.Unlock()
			return
		}
		o.tries, o.next, o.lastErr = 0, time.Time{}, ""
		if len(o.waiting) > 0 && o.waiting[0] == m { // Send may have dropped it meanwhile
			o.waiting = o.waiting[1:]
		}
		o.saveLocked()
		o.mu.Unlock()
	}
}

// Undelivered says how many messages are waiting and why the last attempt failed.
func (o *Outbox) Undelivered() (n int, lastErr string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.waiting), o.lastErr
}

func (o *Outbox) saveLocked() {
	if len(o.waiting) == 0 {
		_ = os.Remove(o.Path)
		return
	}
	b, err := json.MarshalIndent(o.waiting, "", "  ")
	if err == nil {
		tmp := o.Path + ".tmp"
		if err = os.MkdirAll(filepath.Dir(o.Path), 0o750); err == nil {
			if err = os.WriteFile(tmp, b, 0o600); err == nil {
				err = os.Rename(tmp, o.Path)
			}
		}
	}
	if err != nil {
		slog.Error("could not save the messages still to be sent", "err", err)
	}
}
