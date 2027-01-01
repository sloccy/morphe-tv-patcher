package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/config"
	"github.com/sloccy/morphe-tv-patcher/internal/runner"
)

type runRequest struct {
	Device string   `json:"device"`
	Force  bool     `json:"force"`
	Apps   []string `json:"apps,omitempty"`
}

// serverURL is where the server with this configuration answers on this machine.
func serverURL(c config.Config) string {
	host := strings.Trim(c.WebBind, "[]")
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(c.WebPort))
}

// askServer has the running server do a run, waits for it and prints the results as `once` does.
func askServer(ctx context.Context, base string, in runRequest, every time.Duration, out io.Writer) error {
	hc := &http.Client{Timeout: 30 * time.Second}
	call := func(method, path string, body []byte, v any) error {
		req, err := http.NewRequestWithContext(ctx, method, base+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := hc.Do(req)
		if err != nil {
			return err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 300 {
			var e struct {
				Error string `json:"error"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&e)
			return fmt.Errorf("the server answered HTTP %d %s", resp.StatusCode, e.Error)
		}
		return json.NewDecoder(resp.Body).Decode(v)
	}
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	asked := time.Now()
	var queued struct{}
	if err := call(http.MethodPost, "/api/run", body, &queued); err != nil {
		return err
	}
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return errors.New("stopped waiting; the server goes on with the run")
		case <-time.After(every):
		}
		var st struct {
			Status runner.Status `json:"status"`
		}
		if err := call(http.MethodGet, "/api/state", nil, &st); err != nil {
			failures++
			if failures >= 5 {
				return err
			}
			continue
		}
		failures = 0
		if st.Status.Running || st.Status.StartedAt.Before(asked) {
			continue // ours has not started (another run may be going on) or has not finished
		}
		bad := false
		for _, r := range st.Status.Results {
			word := "ok  "
			if !r.OK {
				word, bad = "FAIL", true
			}
			_, _ = fmt.Fprintf(out, "%s %s\n", word, r.Message)
		}
		if bad {
			return errors.New("some apps failed")
		}
		return nil
	}
}
