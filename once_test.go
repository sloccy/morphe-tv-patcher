package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/config"
	"github.com/sloccy/morphe-tv-patcher/internal/runner"
)

func TestOnceBesideARunningServerWaitsForItsOwnRun(t *testing.T) {
	var asked runRequest
	polls := 0
	earlier := time.Now().Add(-time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/run" {
			_ = json.NewDecoder(r.Body).Decode(&asked)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"queued":true}`))
			return
		}
		polls++
		st := runner.Status{StartedAt: earlier, FinishedAt: earlier, Results: []runner.Result{{OK: true, Message: "an earlier run"}}}
		switch polls {
		case 1: // the earlier run is still what there is
		case 2:
			st = runner.Status{Running: true, StartedAt: time.Now()}
		default:
			st = runner.Status{StartedAt: time.Now(), Results: []runner.Result{{OK: true, Message: "fine"}, {Message: "broken"}}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": st})
	}))
	defer srv.Close()
	var out strings.Builder
	err := askServer(context.Background(), srv.URL, runRequest{Device: "den", Apps: []string{"a"}}, time.Millisecond, &out)
	if err == nil || out.String() != "ok   fine\nFAIL broken\n" || asked.Device != "den" || len(asked.Apps) != 1 {
		t.Fatalf("%v %q %+v", err, out.String(), asked)
	}
}

func TestServerURLAndOnlyLocal(t *testing.T) {
	for bind, want := range map[string]string{"0.0.0.0": "http://127.0.0.1:80", "": "http://127.0.0.1:80", "::": "http://127.0.0.1:80", "[::]": "http://127.0.0.1:80", "[fd00::1]": "http://[fd00::1]:80", "10.0.0.2": "http://10.0.0.2:80"} {
		if got := serverURL(config.Config{WebBind: bind, WebPort: 80}); got != want {
			t.Errorf("%q: %s", bind, got)
		}
	}
	for bind, want := range map[string]bool{"127.0.0.1": true, "localhost": true, "::1": true, "0.0.0.0": false, "192.168.1.2": false, "": false} {
		if onlyLocal(bind) != want {
			t.Errorf("onlyLocal(%q) = %v", bind, !want)
		}
	}
}
