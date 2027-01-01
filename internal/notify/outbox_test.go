package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// bot is a fake Telegram: answer decides each reply, got keeps what was accepted.
type bot struct {
	answer func(n int, mode, text string) (int, string)
	calls  int
	got    []string
	*httptest.Server
}

func newBot(t *testing.T) *bot {
	t.Helper()
	b := &bot{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		b.calls++
		code, body := http.StatusOK, `{"ok":true}`
		if b.answer != nil {
			code, body = b.answer(b.calls, r.PostForm.Get("parse_mode"), r.PostForm.Get("text"))
		}
		if code == http.StatusOK {
			b.got = append(b.got, r.PostForm.Get("text"))
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(b.Close)
	return b
}

func outbox(b *bot, path string, now *time.Time) *Outbox {
	o := NewOutbox(&Telegram{Token: "TOK", Chat: "1", API: b.URL}, path)
	o.Now = func() time.Time { return *now }
	return o
}

func TestAnAlertSurvivesATelegramOutageAndARestartAndArrivesOnce(t *testing.T) {
	b, now, path := newBot(t), time.Unix(1_800_000_000, 0), filepath.Join(t.TempDir(), "outbox.json")
	down := true
	b.answer = func(int, string, string) (int, string) {
		if down {
			return http.StatusBadGateway, ""
		}
		return http.StatusOK, ""
	}
	o := outbox(b, path, &now)
	o.Send(context.Background(), "first")
	o.Send(context.Background(), "second")
	if n, why := o.Undelivered(); n != 2 || !strings.Contains(why, "502") || b.calls != 1 {
		t.Fatalf("waiting %d (%s) after %d calls; the second must wait its turn", n, why, b.calls)
	}

	down = false
	o = outbox(b, path, &now) // the server restarts
	o.Flush(context.Background())
	o.Flush(context.Background())
	if strings.Join(b.got, ",") != "first,second" {
		t.Fatalf("delivered %q", b.got)
	}
	if o = outbox(b, path, &now); len(o.waiting) != 0 {
		t.Fatalf("a delivered message is still on disk: %+v", o.waiting)
	}
}

func TestRetriesBackOffAndRespectTelegramsOwnPause(t *testing.T) {
	b, now := newBot(t), time.Unix(1_800_000_000, 0)
	b.answer = func(int, string, string) (int, string) {
		return http.StatusTooManyRequests, `{"description":"Too Many Requests","parameters":{"retry_after":300}}`
	}
	o := outbox(b, filepath.Join(t.TempDir(), "o.json"), &now)
	o.Send(context.Background(), "x")
	now = now.Add(4 * time.Minute)
	o.Flush(context.Background())
	if b.calls != 1 {
		t.Fatalf("asked again after 4 of the 5 minutes Telegram wanted")
	}
	now = now.Add(time.Minute)
	o.Flush(context.Background())
	if b.calls != 2 {
		t.Fatalf("calls = %d", b.calls)
	}
	now = now.Add(8 * 24 * time.Hour)
	o.Flush(context.Background())
	if n, _ := o.Undelivered(); n != 0 || b.calls != 2 {
		t.Fatal("a week-old message must be given up on, not sent")
	}
}

func TestAMessageShutDownMidSendIsKept(t *testing.T) {
	b, now, path := newBot(t), time.Unix(1_800_000_000, 0), filepath.Join(t.TempDir(), "o.json")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	outbox(b, path, &now).Send(ctx, "x")
	outbox(b, path, &now).Flush(context.Background())
	if len(b.got) != 1 {
		t.Fatalf("delivered %q", b.got)
	}
}

func TestRefusedFormattingFallsBackToPlainWords(t *testing.T) {
	b, now := newBot(t), time.Unix(1_800_000_000, 0)
	b.answer = func(_ int, mode, _ string) (int, string) {
		if mode == "HTML" {
			return http.StatusBadRequest, `{"description":"can't parse entities"}`
		}
		return http.StatusOK, ""
	}
	o := outbox(b, filepath.Join(t.TempDir(), "o.json"), &now)
	o.Send(context.Background(), Text("Kids <3", "Tom & Jerry"))
	if len(b.got) != 1 || b.got[0] != "Kids <3\nTom & Jerry" {
		t.Fatalf("delivered %q", b.got)
	}
}

func TestALongMessageIsCutBetweenLines(t *testing.T) {
	s := clip("<b>Problems</b>\n"+strings.Repeat("é &amp; ü\n", 1000), maxText)
	if len(s) > maxText+8 || !utf8.ValidString(s) || !strings.HasSuffix(s, "é &amp; ü\n…") {
		t.Fatalf("%d bytes, ends %q", len(s), s[len(s)-30:])
	}
}
