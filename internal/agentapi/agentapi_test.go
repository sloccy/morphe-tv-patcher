package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sloccy/morphe-tv-patcher/internal/store"
)

type rig struct {
	t      *testing.T
	st     *store.Store
	srv    *Server
	h      http.Handler
	now    time.Time
	remote string // the address requests come from
}

func newRig(t *testing.T) *rig {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, st: st, now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), remote: "192.168.1.50:41000"}
	// most tests are about the code flow; the automatic mode has its own tests below
	if err := st.SetManualPairing(true); err != nil {
		t.Fatal(err)
	}
	r.srv = &Server{Store: st, Version: "test", Now: func() time.Time { return r.now }, Interval: time.Hour,
		TelegramToken: "tg-token", TelegramChat: "42"}
	r.h = r.srv.Handler()
	return r
}

func (r *rig) do(method, path, token string, body any, hdr ...string) *httptest.ResponseRecorder {
	r.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequestWithContext(context.Background(), method, path, rd)
	req.RemoteAddr = r.remote
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	return w
}

// pair runs the whole pairing the way the app and the page do, and returns the device and its token.
func (r *rig) pair() (dev store.Device, token string) {
	r.t.Helper()
	w := r.do("POST", "/agent/enroll", "", enrollIn{Name: "Living room", Model: "Chromecast", ABIs: []string{"arm64-v8a", "armeabi-v7a"}, SDK: 34})
	if w.Code != http.StatusCreated {
		r.t.Fatalf("enroll: %d %s", w.Code, w.Body)
	}
	var e struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
		Code   string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &e)

	w = r.do("GET", "/agent/enroll/"+e.ID, "", nil, "X-Enroll-Secret", e.Secret)
	if !strings.Contains(w.Body.String(), `"pending"`) {
		r.t.Fatalf("before approval: %s", w.Body)
	}
	dev, err := r.st.ApproveEnrollment(e.ID, e.Code, "", "", r.now)
	if err != nil {
		r.t.Fatal(err)
	}
	w = r.do("GET", "/agent/enroll/"+e.ID, "", nil, "X-Enroll-Secret", e.Secret)
	var got struct {
		State    string            `json:"state"`
		Token    string            `json:"token"`
		Telegram map[string]string `json:"telegram"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.State != "approved" || got.Token == "" || got.Telegram["token"] != "tg-token" {
		r.t.Fatalf("after approval: %s", w.Body)
	}
	if again := r.do("GET", "/agent/enroll/"+e.ID, "", nil, "X-Enroll-Secret", e.Secret); again.Code != http.StatusNotFound {
		r.t.Fatalf("the token must be handed over once, second ask gave %d", again.Code)
	}
	return dev, got.Token
}

func TestEnrollmentNeedsTheRightCodeAndSecret(t *testing.T) {
	r := newRig(t)
	w := r.do("POST", "/agent/enroll", "", enrollIn{Name: "TV"})
	var e struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
		Code   string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if _, err := r.st.ApproveEnrollment(e.ID, "000000x", "", "", r.now); err == nil && e.Code != "000000" {
		t.Fatal("a wrong code approved the TV")
	}
	if w := r.do("GET", "/agent/enroll/"+e.ID, "", nil, "X-Enroll-Secret", "nope"); w.Code != http.StatusNotFound {
		t.Fatalf("a wrong secret got %d", w.Code)
	}
	r.now = r.now.Add(enrollTTLForTest)
	if _, err := r.st.ApproveEnrollment(e.ID, e.Code, "", "", r.now); err == nil {
		t.Fatal("an expired pairing was approved")
	}
}

const enrollTTLForTest = 16 * time.Minute

func TestPairingCreatesTheDeviceFromTheRequestAddress(t *testing.T) {
	r := newRig(t)
	dev, _ := r.pair()
	if dev.Host != "192.168.1.50" || dev.Name != "Living room" {
		t.Fatalf("device = %+v", dev)
	}
	info, _ := r.st.DeviceInfo(dev.ID)
	if len(info.ABIs) != 2 || info.SDK != 34 {
		t.Fatalf("what the TV said about itself was not kept: %+v", info)
	}
}

func TestEveryRouteButEnrollingNeedsTheToken(t *testing.T) {
	r := newRig(t)
	_, tok := r.pair()
	for _, p := range []string{"/agent/manifest", "/agent/apk/abc"} {
		if w := r.do("GET", p, "", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s without a token: %d", p, w.Code)
		}
		if w := r.do("GET", p, "wrong", nil); w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s with a wrong token: %d", p, w.Code)
		}
	}
	if w := r.do("GET", "/agent/manifest", tok, nil); w.Code != http.StatusOK {
		t.Fatalf("manifest with the token: %d %s", w.Code, w.Body)
	}
}

func TestManifestListsWhatTheDeviceShouldHaveAndServesOnlyThose(t *testing.T) {
	r := newRig(t)
	dev, tok := r.pair()
	file := filepath.Join(t.TempDir(), "prime.apk")
	if err := os.WriteFile(file, []byte("patched apk bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	sha, size, err := FileSHA(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.SetDesired(dev.ID, "com.amazon.amazonvideo.livingroom", store.Desired{Name: "Prime Video", APKVersion: "3.0.1",
		VersionName: "3.0.1", VersionCode: 301, PatchesVersion: "v1", ContentID: "1:abc", File: file, SHA256: sha, Size: size, AllowUninstall: true}); err != nil {
		t.Fatal(err)
	}
	w := r.do("GET", "/agent/manifest", tok, nil)
	var m manifestOut
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Packages) != 1 || m.Packages[0].ContentID != "1:abc" || m.Packages[0].URL != "/agent/apk/"+sha || m.Telegram["chat"] != "42" {
		t.Fatalf("manifest = %s", w.Body)
	}
	if m.Packages[0].VersionName != "3.0.1" || m.Packages[0].VersionCode != 301 {
		t.Fatalf("the APK's own version is not in the manifest: %s", w.Body)
	}
	if m.Settings["interval_minutes"] != float64(60) {
		t.Fatalf("settings = %v", m.Settings)
	}

	w = r.do("GET", m.Packages[0].URL, tok, nil)
	if w.Code != http.StatusOK || w.Body.String() != "patched apk bytes" {
		t.Fatalf("download: %d %q", w.Code, w.Body)
	}
	if w := r.do("GET", "/agent/apk/"+strings.Repeat("0", 64), tok, nil); w.Code != http.StatusNotFound {
		t.Fatalf("a file nobody listed was served: %d", w.Code)
	}
}

func TestReportTurnsAWantedBuildIntoAnInstallRecord(t *testing.T) {
	r := newRig(t)
	dev, tok := r.pair()
	pkg := "com.amazon.amazonvideo.livingroom"
	_ = r.st.SetDesired(dev.ID, pkg, store.Desired{APKVersion: "3.0.1", PatchesVersion: "v1", PatchSource: "s1", ContentID: "1:abc",
		File: "/x", SHA256: "aa", InstalledPackage: pkg})

	body := map[string]any{"agent_version": 3, "result": "ok", "abis": []string{"armeabi-v7a"}, "sdk": 34,
		"late_minutes": 95, "standby_bucket": 40, "battery_exempt": false,
		"packages": []map[string]string{{"package": pkg, "version_name": "3.0.1", "content_id": "1:other"}}}
	if w := r.do("POST", "/agent/report", tok, body); w.Code != http.StatusOK {
		t.Fatalf("report: %d %s", w.Code, w.Body)
	}
	if _, ok := r.st.Install(dev.ID, pkg); ok {
		t.Fatal("a different build on the TV was recorded as the wanted one")
	}
	body["packages"] = []map[string]string{{"package": pkg, "version_name": "3.0.1", "content_id": "1:abc"}}
	r.do("POST", "/agent/report", tok, body)
	in, ok := r.st.Install(dev.ID, pkg)
	if !ok || in.APKVersion != "3.0.1" || in.PatchesVersion != "v1" || in.PatchSource != "s1" || in.ContentID != "1:abc" {
		t.Fatalf("install = %+v %v", in, ok)
	}
	a, _ := r.st.Agent(dev.ID)
	if a.Report != nil && (a.Report.LateMinutes != 95 || a.Report.StandbyBucket != 40) {
		t.Fatalf("the TV's lateness and standby bucket were not kept: %+v", a.Report)
	}
	if a.Version != 3 || a.Report == nil || a.Report.Result != "ok" {
		t.Fatalf("agent = %+v", a)
	}
}

func TestLogUploadAndSendLogFlag(t *testing.T) {
	r := newRig(t)
	dev, tok := r.pair()
	_ = r.st.UpdateAgent(dev.ID, func(a *store.Agent) { a.SendLog = true })
	var m manifestOut
	_ = json.Unmarshal(r.do("GET", "/agent/manifest", tok, nil).Body.Bytes(), &m)
	if !m.SendLog {
		t.Fatal("the request for a log did not reach the TV")
	}
	req := httptest.NewRequestWithContext(context.Background(), "POST", "/agent/log", strings.NewReader("line 1\nline 2\n"))
	req.Header.Set("Authorization", "Bearer "+tok)
	w := httptest.NewRecorder()
	r.h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("upload: %d", w.Code)
	}
	if text, ok := r.st.AgentLog(dev.ID); !ok || text != "line 1\nline 2\n" {
		t.Fatalf("log = %q %v", text, ok)
	}
	if a, _ := r.st.Agent(dev.ID); a.SendLog {
		t.Fatal("the request stayed after the log arrived")
	}
}

func TestSilencePolicyAlertsOnceWithoutRecoveryMessages(t *testing.T) {
	r := newRig(t)
	var said []string
	r.srv.AlertAfter = 168 * time.Hour
	r.srv.Notify = func(_ context.Context, s string) { said = append(said, s) }
	dev, tok := r.pair()
	r.now = r.now.Add(169 * time.Hour)
	r.srv.CheckSilence(context.Background())
	r.srv.CheckSilence(context.Background())
	if len(said) != 1 || !strings.Contains(said[0], "has not checked in") {
		t.Fatalf("messages = %q", said)
	}
	r.do("GET", "/agent/manifest", tok, nil)
	if len(said) != 1 {
		t.Fatalf("recovery must be silent, messages = %q", said)
	}
	agent, ok := r.st.Agent(dev.ID)
	if !ok || agent.ReconnectedAt == "" {
		t.Fatal("reconnect did not record the stale-clock reset")
	}
	// A later offline period is a new condition and may alert once again.
	r.now = r.now.Add(169 * time.Hour)
	r.srv.CheckSilence(context.Background())
	if len(said) != 2 || strings.Contains(said[1], "checking in again") || !strings.Contains(said[1], "has not checked in") {
		t.Fatalf("messages after a new offline period = %q", said)
	}
}

func TestADismissedPairingIsGoneAndARetryReplacesTheEarlierOne(t *testing.T) {
	r := newRig(t)
	ask := func() (id string) {
		w := r.do("POST", "/agent/enroll", "", enrollIn{Name: "Den"})
		var e struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		return e.ID
	}
	first := ask()
	second := ask() // the same TV tries again
	if n := len(r.st.Enrollments(r.now)); n != 1 {
		t.Fatalf("%d pairings are waiting, want 1 (a retry replaces the earlier request)", n)
	}
	if err := r.st.DismissEnrollment(first); err == nil {
		t.Fatal("the replaced request should already be gone")
	}
	if err := r.st.DismissEnrollment(second); err != nil {
		t.Fatal(err)
	}
	if n := len(r.st.Enrollments(r.now)); n != 0 {
		t.Fatalf("%d pairings are waiting after dismissing", n)
	}
	// the TV that asked is told it is gone
	if w := r.do("GET", "/agent/enroll/"+second, "", nil, "X-Enroll-Secret", "x"); w.Code != http.StatusNotFound {
		t.Fatalf("polling a dismissed pairing gave %d", w.Code)
	}
}

func TestTheDownloadPageAndFileWorkInAPlainBrowser(t *testing.T) {
	r := newRig(t)
	apk := filepath.Join(t.TempDir(), "agent.apk")
	if err := os.WriteFile(apk, []byte("apk bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.srv.AgentAPK = apk
	for _, path := range []string{"/d", "/d/"} {
		w := r.do("GET", path, "", nil)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") ||
			strings.Contains(body, "<script") || !strings.Contains(body, `href="/d/tv-patcher.apk"`) {
			t.Fatalf("GET %s: %d %q", path, w.Code, w.Header().Get("Content-Type"))
		}
	}
	for _, method := range []string{"GET", "HEAD"} {
		w := r.do(method, "/d/tv-patcher.apk", "", nil)
		h := w.Header()
		if w.Code != http.StatusOK || h.Get("Content-Type") != "application/vnd.android.package-archive" ||
			!strings.Contains(h.Get("Content-Disposition"), `attachment; filename="tv-patcher.apk"`) || h.Get("Content-Length") != "9" ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Location") != "" {
			t.Fatalf("%s the file: %d %v", method, w.Code, h)
		}
	}
	if w := r.do("GET", "/d/other", "", nil); w.Code != http.StatusNotFound {
		t.Fatalf("an unknown path under /d gave %d", w.Code)
	}
}

func TestTheManifestSaysWhenTheServerIsPreparingAndKeepsTheLastCompleteSet(t *testing.T) {
	r := newRig(t)
	dev, tok := r.pair()
	pkg := "com.amazon.amazonvideo.livingroom"
	_ = r.st.SetDesired(dev.ID, pkg, store.Desired{APKVersion: "1", ContentID: "1:old", File: "/x", SHA256: "aa"})

	read := func() manifestOut {
		var m manifestOut
		_ = json.Unmarshal(r.do("GET", "/agent/manifest", tok, nil).Body.Bytes(), &m)
		return m
	}
	if m := read(); m.Preparing != nil {
		t.Fatalf("preparing is set with nothing running: %+v", m.Preparing)
	}
	r.st.SetPreparing(dev.ID, store.Prep{Total: 8, Done: 3, Step: "Patching Netflix", Since: r.now})
	m := read()
	if m.Preparing == nil || m.Preparing.Total != 8 || m.Preparing.Done != 3 || m.Preparing.Step != "Patching Netflix" {
		t.Fatalf("preparing = %+v", m.Preparing)
	}
	if len(m.Packages) != 1 || m.Packages[0].ContentID != "1:old" {
		t.Fatalf("the TV must keep its last complete set while the server prepares: %+v", m.Packages)
	}
	r.st.ClearPreparing(dev.ID)
	if m := read(); m.Preparing != nil {
		t.Fatal("preparing stayed after it was cleared")
	}
}

// enrollFrom is a TV at remote asking to pair; it returns what the server answered.
func (r *rig) enrollFrom(remote, name string) (approved bool) {
	r.t.Helper()
	old := r.remote
	r.remote = remote
	defer func() { r.remote = old }()
	w := r.do("POST", "/agent/enroll", "", enrollIn{Name: name, ABIs: []string{"armeabi-v7a"}, SDK: 34})
	var e struct {
		Approved bool `json:"approved"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return e.Approved
}

func (r *rig) automatic() {
	r.t.Helper()
	if err := r.st.SetManualPairing(false); err != nil {
		r.t.Fatal(err)
	}
}

func TestATVOnTheNetworkPairsItselfToTheDeviceAlreadyAtItsAddressOrName(t *testing.T) {
	r := newRig(t)
	r.automatic()
	bedroom, _ := r.st.AddDevice("Bedroom", "192.168.1.50")

	if !r.enrollFrom("192.168.1.50:5000", "onn 4K") {
		t.Fatal("a TV on the network was not paired by itself")
	}
	if _, ok := r.st.Agent(bedroom.ID); !ok {
		t.Fatal("the existing device at that address did not get the app")
	}
	if n := len(r.st.Settings().Devices); n != 1 {
		t.Fatalf("a second device was made for a TV the page already had (%d)", n)
	}

	// a new address but the same name still means the same TV
	if !r.enrollFrom("192.168.1.77:5000", "bedroom") {
		t.Fatal("not paired")
	}
	if n := len(r.st.Settings().Devices); n != 1 {
		t.Fatalf("matching by name made another device (%d)", n)
	}
	// a TV nobody has heard of becomes a new device
	if !r.enrollFrom("192.168.1.90:5000", "Den") {
		t.Fatal("not paired")
	}
	if n := len(r.st.Settings().Devices); n != 2 {
		t.Fatalf("a new TV should be a new device (%d)", n)
	}
}

func TestTheFirstPollAfterAutomaticPairingHandsOverTheToken(t *testing.T) {
	r := newRig(t)
	r.automatic()
	w := r.do("POST", "/agent/enroll", "", enrollIn{Name: "Den", ABIs: []string{"armeabi-v7a"}, SDK: 34})
	var e struct {
		ID       string `json:"id"`
		Secret   string `json:"secret"`
		Approved bool   `json:"approved"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if !e.Approved {
		t.Fatalf("not approved: %s", w.Body)
	}
	p := r.do("GET", "/agent/enroll/"+e.ID, "", nil, "X-Enroll-Secret", e.Secret)
	if !strings.Contains(p.Body.String(), `"approved"`) || !strings.Contains(p.Body.String(), `"token"`) {
		t.Fatalf("the first poll should hand over the token: %s", p.Body)
	}
}

func TestOnlyAPrivateAddressThatIsNotThisMachineIsPairedByItself(t *testing.T) {
	r := newRig(t)
	r.automatic()
	for _, remote := range []string{"8.8.8.8:1000", "127.0.0.1:1000", "[::1]:1000"} {
		if r.enrollFrom(remote, "Stranger") {
			t.Errorf("%s was paired without its code", remote)
		}
	}
	if n := len(r.st.Settings().Devices); n != 0 {
		t.Fatalf("%d devices were made for requests that should have needed the code", n)
	}
}

func TestPairingByItselfStopsAfterAFewAnHourAndManualModeTurnsItOff(t *testing.T) {
	r := newRig(t)
	r.automatic()
	for i := 1; i <= 5; i++ {
		if !r.enrollFrom(fmt.Sprintf("192.168.1.%d:1", 100+i), fmt.Sprintf("TV %d", i)) {
			t.Fatalf("TV %d should have been paired by itself", i)
		}
	}
	if r.enrollFrom("192.168.1.120:1", "TV 6") {
		t.Fatal("the sixth in an hour must fall back to the code")
	}
	r.now = r.now.Add(61 * time.Minute)
	if !r.enrollFrom("192.168.1.121:1", "TV 7") {
		t.Fatal("after an hour another may pair itself")
	}
	if err := r.st.SetManualPairing(true); err != nil {
		t.Fatal(err)
	}
	if r.enrollFrom("192.168.1.122:1", "TV 8") {
		t.Fatal("manual pairing must turn automatic approval off")
	}
}

func TestAWaitingAppIsToldAsSoonAsSomethingChangesAndOtherwiseGetsNothing(t *testing.T) {
	r := newRig(t)
	r.srv.WaitFor = 80 * time.Millisecond
	dev, tok := r.pair()
	type waitOut struct {
		Kick    int  `json:"kick"`
		Changed bool `json:"changed"`
	}
	ask := func(since int) waitOut {
		var o waitOut
		_ = json.Unmarshal(r.do("GET", "/agent/wait?since="+strconv.Itoa(since), tok, nil).Body.Bytes(), &o)
		return o
	}
	if o := ask(0); o.Changed {
		t.Fatalf("nothing happened but it says changed: %+v", o)
	}
	r.st.Kick(dev.ID)
	if o := ask(0); !o.Changed || o.Kick != 1 {
		t.Fatalf("after a kick: %+v", o)
	}
	// publishing a set wakes a waiter that is already waiting
	r.srv.WaitFor = 5 * time.Second
	got := make(chan waitOut, 1)
	go func() { got <- ask(1) }()
	time.Sleep(50 * time.Millisecond)
	if err := r.st.SetDesiredBatch(dev.ID, map[string]store.Desired{"com.a.one": {APKVersion: "1", ContentID: "1:a", File: "/a", SHA256: "aa"}}); err != nil {
		t.Fatal(err)
	}
	select {
	case o := <-got:
		if !o.Changed || o.Kick != 2 {
			t.Fatalf("publishing a set: %+v", o)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("publishing a set did not wake the waiting app")
	}
	// the server restarted: its counter is back to zero, below what the app has seen
	r.st.Kick(dev.ID)
	if o := ask(99); !o.Changed || o.Kick == 99 {
		t.Fatalf("a counter that went backwards must read as changed: %+v", o)
	}
	if w := r.do("GET", "/agent/wait?since=0", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("wait without a token gave %d", w.Code)
	}
}
