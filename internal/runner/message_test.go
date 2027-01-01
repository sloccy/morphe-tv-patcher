package runner

import (
	"strings"
	"testing"
)

func TestTelegramTextOmitsSuccessfulInstalls(t *testing.T) {
	res := []Result{
		{OK: true, Changed: true, Alert: true, From: "1", To: "2", Patches: "v1"},
	}
	if got := telegramText(res); got != "" {
		t.Errorf("a successful install must not send Telegram: %q", got)
	}
}

func TestTelegramTextListsProblemsBrieflyOnce(t *testing.T) {
	res := []Result{
		{Device: "Living <Room>", Name: "YouTube", OK: true, Changed: true, Alert: true, From: "4.10.1", To: "4.12.0", Patches: "v1.5.0"},
		{Device: "Bedroom", OK: false, Alert: true, Short: "Bedroom: not reachable", Message: "long text. more"},
		{Device: "Bedroom", OK: false, Message: "Hulu: patching failed. details"},
		{Device: "Bedroom", OK: false, Alert: true, Short: "Bedroom: not reachable"},
	}
	want := "<b>Problems</b>\nBedroom: not reachable\nHulu: patching failed"
	if got := telegramText(res); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

func TestTelegramTextIsEmptyWithoutAnAlert(t *testing.T) {
	res := []Result{
		{OK: true, Message: "up to date"},
		{OK: false, Message: "still under the alert threshold"},
		{OK: true, Changed: true, From: "1", To: "2", Patches: "v1"}, // e.g. a dry run: not an alert
	}
	if got := telegramText(res); got != "" {
		t.Errorf("nothing to say: %q", got)
	}
}

func TestBriefKeepsTheFirstSentenceOnOneLine(t *testing.T) {
	if got := brief("first part. second part"); got != "first part" {
		t.Errorf("%q", got)
	}
	if got := brief(strings.Repeat("x", 300)); len([]rune(got)) != 120 {
		t.Errorf("%d", len([]rune(got)))
	}
}
