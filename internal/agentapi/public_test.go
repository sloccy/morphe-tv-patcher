package agentapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func newPublicRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	// automatic pairing on and a private source address: exactly what a proxy on the LAN looks like
	if err := r.st.SetManualPairing(false); err != nil {
		t.Fatal(err)
	}
	r.h = r.srv.PublicHandler()
	return r
}

func TestPublicHandlerServesOnlyWhatTheAppNeeds(t *testing.T) {
	r := newPublicRig(t)
	r.srv.AgentAPK = filepath.Join(t.TempDir(), "agent.apk")
	if err := os.WriteFile(r.srv.AgentAPK, []byte("apk"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/", "/api/state", "/api/log", "/api/health", "/d", "/d/", "/d/tv-patcher.apk", "/favicon.svg", "/agent/"} {
		if w := r.do("GET", p, "", nil); w.Code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", p, w.Code)
		}
	}
	for _, p := range []string{"/agent.apk", "/agent/ping"} {
		if w := r.do("GET", p, "", nil); w.Code != http.StatusOK {
			t.Errorf("GET %s: %d, want 200", p, w.Code)
		}
	}
	for _, p := range []string{"/agent/manifest", "/agent/wait", "/agent/apk/abc"} {
		if w := r.do("GET", p, "", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a token: %d, want 401", p, w.Code)
		}
	}
}

func TestPublicPairingAlwaysNeedsTheCode(t *testing.T) {
	r := newPublicRig(t)
	w := r.do("POST", "/agent/enroll", "", enrollIn{Name: "Grandma"}, "Cf-Connecting-Ip", "203.0.113.7")
	if w.Code != http.StatusCreated {
		t.Fatalf("enroll: %d %s", w.Code, w.Body)
	}
	var e struct {
		ID       string `json:"id"`
		Secret   string `json:"secret"`
		Code     string `json:"code"`
		Approved bool   `json:"approved"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Approved {
		t.Fatalf("must wait for its code: %+v %v", e, err)
	}
	list := r.st.Enrollments(r.now)
	if len(list) != 1 || !list[0].Remote || list[0].Host != "203.0.113.7" {
		t.Fatalf("%+v", list)
	}
	if len(r.st.Settings().Devices) != 0 {
		t.Fatal("a device was made before anyone approved it")
	}
	dev, err := r.st.ApproveEnrollment(e.ID, e.Code, "", "Grandma", r.now)
	if err != nil || dev.Host != "" {
		t.Fatalf("%+v %v", dev, err)
	}
	w = r.do("GET", "/agent/enroll/"+e.ID, "", nil, "X-Enroll-Secret", e.Secret)
	var got struct {
		State string `json:"state"`
		Token string `json:"token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.State != "approved" || got.Token == "" {
		t.Fatalf("collect: %d %s", w.Code, w.Body)
	}
	if w := r.do("GET", "/agent/manifest", got.Token, nil); w.Code != http.StatusOK {
		t.Fatalf("manifest with the token: %d", w.Code)
	}
}

func TestPublicPairingIsLimited(t *testing.T) {
	r := newPublicRig(t)
	for i := range 5 {
		if w := r.do("POST", "/agent/enroll", "", enrollIn{Name: strconv.Itoa(i)}); w.Code != http.StatusCreated {
			t.Fatalf("enroll %d: %d", i, w.Code)
		}
	}
	if w := r.do("POST", "/agent/enroll", "", enrollIn{Name: "one too many"}); w.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth: %d, want 429", w.Code)
	}
}
