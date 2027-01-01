// Package notify sends Telegram messages with the same bot as the rest of the homelab.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Telegram sends to one chat. A zero value (no token or chat) only logs.
type Telegram struct {
	Token, Chat string
	HC          *http.Client
	API         string // default https://api.telegram.org
}

// Configured says whether messages are actually delivered (a token and a chat are set).
func (t *Telegram) Configured() bool { return t != nil && t.Token != "" && t.Chat != "" }

// Send logs the message and delivers it if configured. text is Telegram HTML (<b> only; escape
// the rest). Errors are logged without the URL, which contains the bot token.
func (t *Telegram) Send(ctx context.Context, text string) {
	slog.Info("notify", "text", text)
	if !t.Configured() {
		return
	}
	if err := t.deliver(ctx, text); err != nil {
		slog.Warn("notify failed", "err", err)
	}
}

// Test sends a short message and reports why it failed, if it did.
func (t *Telegram) Test(ctx context.Context) error {
	if !t.Configured() {
		return errors.New("Telegram is not set up")
	}
	return t.deliver(ctx, "This is a test message from the TV Patcher page.")
}

// statusError is an answer from Telegram that is not a success.
type statusError struct {
	Code       int
	Why        string
	RetryAfter time.Duration
}

func (e *statusError) Error() string {
	if e.Why == "" {
		return fmt.Sprintf("Telegram answered HTTP %d", e.Code)
	}
	return fmt.Sprintf("Telegram answered HTTP %d: %s", e.Code, e.Why)
}

// deliver posts one message. Its errors never contain the bot token.
func (t *Telegram) deliver(ctx context.Context, text string) error { return t.post(ctx, text, "HTML") }

func (t *Telegram) post(ctx context.Context, text, mode string) error {
	api := t.API
	if api == "" {
		api = "https://api.telegram.org"
	}
	hc := t.HC
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	form := url.Values{"chat_id": {t.Chat}, "text": {clip(text, maxText)}}
	if mode != "" {
		form.Set("parse_mode", mode)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/bot%s/sendMessage", api, t.Token),
		strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("could not build the request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := hc.Do(req)
	if err != nil {
		return errors.New(redact(err.Error(), t.Token))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	var said struct {
		Description string `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&said) // no reason given is fine
	return &statusError{Code: resp.StatusCode, Why: redact(clip(said.Description, 200), t.Token),
		RetryAfter: time.Duration(min(max(said.Parameters.RetryAfter, 0), 86400)) * time.Second}
}

// maxText is the most of one message that is sent; Telegram refuses more than 4096 characters.
const maxText = 4000

// clip cuts a message that is too long, between lines so that a tag, an entity or a character is
// never cut in half (Telegram refuses the whole message then).
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := strings.ToValidUTF8(s[:n], "")
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		cut = cut[:i]
	}
	return cut + "\n…"
}

// Text builds a message: a bold title and one line for each thing to say. Everything is escaped, so
// a TV called "Kids <3" cannot make Telegram refuse it.
func Text(title string, lines ...string) string {
	var out strings.Builder
	out.WriteString("<b>" + html.EscapeString(title) + "</b>")
	for _, l := range lines {
		out.WriteString("\n" + html.EscapeString(l))
	}
	return out.String()
}

// plain undoes the formatting of Text.
func plain(s string) string {
	return html.UnescapeString(strings.NewReplacer("<b>", "", "</b>", "").Replace(s))
}

func redact(s, secret string) string { return strings.ReplaceAll(s, secret, "***") }
