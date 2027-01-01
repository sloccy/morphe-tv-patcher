package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Agent is the app on a TV that pulls its updates from this server. It is the only link between a
// TV and the server: the server never connects to the TV.
type Agent struct {
	DeviceID   string `json:"device_id"`
	TokenHash  string `json:"token_hash"` // sha256 of the bearer token; the token itself is never kept
	EnrolledAt string `json:"enrolled_at"`
	LastSeen   string `json:"last_seen,omitempty"` // the last time it asked for the manifest or reported
	// Version is the agent app's version code as the TV last reported it.
	Version int `json:"version,omitempty"`
	// RunSeq goes up every time Run now is pressed for the TV; the agent installs without waiting for
	// the TV to be idle when it sees a number it has not seen before.
	RunSeq int `json:"run_seq,omitempty"`
	// SendLog asks the agent to send its debug log to Telegram (and upload it) at its next check.
	SendLog bool `json:"send_log,omitempty"`
	// SilentAlerted is set once the "has not checked in" message went out, and cleared without a word
	// by the next check-in, so one outage is one message.
	SilentAlerted bool `json:"silent_alerted,omitempty"`
	// ReconnectedAt marks a check-in after a long gap. The runner uses it once to restart stale-update
	// clocks, then clears it; see ReconnectGap.
	ReconnectedAt string `json:"reconnected_at,omitempty"`
	// BackAt is the same moment, kept for the page.
	BackAt string       `json:"back_at,omitempty"`
	Report *AgentReport `json:"report,omitempty"`
	// Troubles are the problems the TV keeps reporting, by package (SelfPackage for the app itself).
	Troubles map[string]Trouble `json:"troubles,omitempty"`
}

// SelfPackage is TV Patcher's own package name on the TV.
const SelfPackage = "com.sloccy.tvagent"

// Kinds of Trouble that only need a person at the TV; every other kind is a failure.
const (
	TroublePending = "pending"
	TroubleOldApp  = "old-app"
)

// Trouble is a problem a TV has reported at every check since it began.
type Trouble struct {
	Kind    string `json:"kind"`    // what sort of problem: the same kind is the same problem
	Since   string `json:"since"`   // the first report of this kind in a row
	Count   int    `json:"count"`   // reports of this kind in a row
	Message string `json:"message"` // the TV's own words, the last time
	// Alerted lists the kinds a message went out for. It is kept until the app is in order again, so a
	// problem that comes and goes between two kinds is two messages at most.
	Alerted []string `json:"alerted,omitempty"`
}

// AwayAfter is how long a TV may go without a check-in before it counts as having been away, rather
// than merely late: a day, or a few of its own intervals when those are longer.
func (a Agent) AwayAfter() time.Duration {
	every := time.Duration(0)
	if a.Report != nil {
		if m, ok := a.Report.Settings["interval_minutes"].(float64); ok && m > 0 && m < 1e6 {
			every = time.Duration(m) * time.Minute
		}
	}
	return max(ReconnectGap, 3*every)
}

// LastContact is the last check-in, or the pairing before the first one.
func (a Agent) LastContact() (time.Time, bool) {
	s := a.LastSeen
	if s == "" {
		s = a.EnrolledAt
	}
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// AgentReport is what the agent said about itself the last time it checked in.
type AgentReport struct {
	At       string         `json:"at"`
	Result   string         `json:"result"`            // "ok" or a one-line failure
	Pending  []AgentPending `json:"pending,omitempty"` // things that need someone at the TV
	Items    []AgentItem    `json:"items,omitempty"`   // the state of each wanted package
	Settings map[string]any `json:"settings,omitempty"`
	Model    string         `json:"model,omitempty"`
	Android  string         `json:"android,omitempty"`
	LogAt    string         `json:"log_at,omitempty"` // when the stored log was uploaded
	// LateMinutes is how far behind its schedule the TV's checks ran at the last scheduled check
	// (0 = on time); StandbyBucket is Android's rank for the app (10 active, 20 working set,
	// 30 frequent, 40 rare, 45 restricted), which is what defers background work.
	LateMinutes   int  `json:"late_minutes,omitempty"`
	StandbyBucket int  `json:"standby_bucket,omitempty"`
	BatteryExempt bool `json:"battery_exempt,omitempty"`
	// Wake is what happened the last time the app woke its device, in the app's words.
	Wake string `json:"wake,omitempty"`
}

// AgentPending is an install the TV cannot do by itself.
type AgentPending struct {
	Package string `json:"package"`
	Reason  string `json:"reason"`
}

// AgentItem is the agent's own verdict on one wanted package.
type AgentItem struct {
	Package string `json:"package"`
	State   string `json:"state"` // current | installed | deferred | pending | failed
	Message string `json:"message,omitempty"`
}

// Desired is the build a device should have of one app: what the agent is told to install.
type Desired struct {
	Package          string `json:"package"`
	Name             string `json:"name,omitempty"`
	InstalledPackage string `json:"installed_package"` // what the APK is called on the TV (a clone has another name)
	APKVersion       string `json:"apk_version"`
	// VersionName and VersionCode are what the patched APK says about itself, which is what Android
	// reports once it is installed. APKVersion is the label the patches use ("13.2.2 build 27250"),
	// which the TV cannot compare with that.
	VersionName    string `json:"version_name,omitempty"`
	VersionCode    uint32 `json:"version_code,omitempty"`
	PatchesVersion string `json:"patches_version"`
	PatchSource    string `json:"patch_source,omitempty"`
	// Choice identifies the patch choice the build was made for (PatchChoice.Key, after dropping what
	// the bundle does not have), so a changed choice is noticed like a new release is.
	Choice         string `json:"choice,omitempty"`
	Source         string `json:"source,omitempty"` // where the unpatched file came from
	ContentID      string `json:"content_id"`
	File           string `json:"file"` // path of the patched APK on this server
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"`
	AllowUninstall bool   `json:"allow_uninstall"`
	// ForceSeq goes up when a forced run wants the app installed again even though the TV already
	// has this exact content.
	ForceSeq int    `json:"force_seq,omitempty"`
	At       string `json:"at"`
}

// Enrollment is a TV that asked to be paired and waits for someone to approve it on the page.
type Enrollment struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Model     string    `json:"model,omitempty"`
	Host      string    `json:"host"` // the address the request came from
	ABIs      []string  `json:"abis"`
	SDK       int       `json:"sdk"`
	CreatedAt time.Time `json:"created_at"`
	// Remote marks a request that came in on the public listener. Its Host is only for display.
	Remote bool `json:"remote,omitempty"`

	secret   string // proves the poller is the app that enrolled
	token    string // set once approved, handed over once
	deviceID string
}

type agentFile struct {
	Agents  map[string]*Agent   `json:"agents"`
	Desired map[string]*Desired `json:"desired"` // "<device id>/<package>"
	// Alive is when this server last noted that it was running, and WatchFrom when it was last back
	// after being away itself. No TV can check in with a server that is off.
	Alive     string `json:"alive,omitempty"`
	WatchFrom string `json:"watch_from,omitempty"`
}

// ReconnectGap is how long a TV can be away before its stale-update wait starts over on return.
// The agent API records the reconnect and the runner consumes it once.
const ReconnectGap = 24 * time.Hour

// enrollTTL is how long an unapproved enrollment is kept.
const enrollTTL = 15 * time.Minute

// EnrollTTL is how long a pairing waits to be approved, for the page to say so.
const EnrollTTL = enrollTTL

// maxEnrollments bounds what an unauthenticated caller can make the server remember.
const maxEnrollments = 20

// Requests from the public listener have their own, smaller limits, so strangers who find it can
// neither fill the page nor use up the places for TVs on the LAN.
const (
	maxRemoteEnrollments = 5
	maxRemotePerHour     = 20
)

func (s *Store) writeAgents() error { return s.write("agents.json", s.agents) }

// Agent returns the agent for a device.
func (s *Store) Agent(deviceID string) (Agent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents.Agents[deviceID]
	if !ok {
		return Agent{}, false
	}
	return cloneAgent(a), true
}

func cloneAgent(a *Agent) Agent {
	out := *a
	if a.Report != nil {
		r := *a.Report
		r.Pending = slices.Clone(a.Report.Pending)
		r.Items = slices.Clone(a.Report.Items)
		r.Settings = maps.Clone(a.Report.Settings)
		out.Report = &r
	}
	out.Troubles = maps.Clone(a.Troubles)
	for k, t := range out.Troubles {
		t.Alerted = slices.Clone(t.Alerted)
		out.Troubles[k] = t
	}
	return out
}

// Watching notes that the server is running and returns since when it has been, apart from
// interruptions shorter than gap. A TV's silence only counts from there. It is called every few minutes.
func (s *Store) Watching(now time.Time, gap time.Duration) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	alive, err := time.Parse(time.RFC3339, s.agents.Alive)
	from, _ := time.Parse(time.RFC3339, s.agents.WatchFrom) // zero when it was never away
	away := err == nil && now.Sub(alive) >= gap
	if away || from.After(now) { // the second: the clock was wrong then, or is now
		from = now
		s.agents.WatchFrom = now.Format(time.RFC3339)
	}
	if away || err != nil || alive.After(now) || now.Sub(alive) >= min(time.Hour, gap/4) {
		s.agents.Alive = now.Format(time.RFC3339)
		_ = s.writeAgents()
	}
	return from
}

// HasAgent says whether a device is served by an agent.
func (s *Store) HasAgent(deviceID string) bool {
	_, ok := s.Agent(deviceID)
	return ok
}

// AgentByToken finds the agent a bearer token belongs to.
func (s *Store) AgentByToken(token string) (Agent, bool) {
	if token == "" {
		return Agent{}, false
	}
	h := hashToken(token)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents.Agents {
		if subtle.ConstantTimeCompare([]byte(a.TokenHash), []byte(h)) == 1 {
			return cloneAgent(a), true
		}
	}
	return Agent{}, false
}

// UpdateAgent changes an agent's record under the lock and saves it.
func (s *Store) UpdateAgent(deviceID string, fn func(*Agent)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents.Agents[deviceID]
	if !ok {
		return errors.New("no agent for this device")
	}
	fn(a)
	return s.writeAgents()
}

// RevokeAgent forgets a TV's agent: its token stops working at once. What it has installed stays.
func (s *Store) RevokeAgent(deviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.agents.Agents[deviceID]; !ok {
		return errors.New("no agent for this device")
	}
	delete(s.agents.Agents, deviceID)
	for k := range s.agents.Desired {
		if strings.HasPrefix(k, deviceID+"/") {
			delete(s.agents.Desired, k)
		}
	}
	_ = os.Remove(s.agentLogPath(deviceID))
	s.kickLocked(deviceID) // a waiting app finds out it was unpaired instead of waiting on a dead token
	return s.writeAgents()
}

// BumpRunSeq tells a device's agent that Run now was pressed, and returns the new number.
func (s *Store) BumpRunSeq(deviceID string) int {
	n := 0
	_ = s.UpdateAgent(deviceID, func(a *Agent) { a.RunSeq++; n = a.RunSeq })
	return n
}

// ---- wanted state ----

// Desired returns what a device should have, by package.
func (s *Store) Desired(deviceID string) map[string]Desired {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Desired{}
	for k, d := range s.agents.Desired {
		if pkg, ok := strings.CutPrefix(k, deviceID+"/"); ok {
			out[pkg] = *d
		}
	}
	return out
}

// DesiredFor is Desired for one package.
func (s *Store) DesiredFor(deviceID, pkg string) (Desired, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.agents.Desired[deviceID+"/"+pkg]
	if !ok {
		return Desired{}, false
	}
	return *d, true
}

// SetDesired records the build a device should have of an app.
func (s *Store) SetDesired(deviceID, pkg string, d Desired) error {
	if !ValidPackage(pkg) || (d.InstalledPackage != "" && !ValidPackage(d.InstalledPackage)) {
		return fmt.Errorf("%q is not a valid package name", pkg)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.agents.Agents[deviceID]; !ok {
		return errors.New("no agent for this device")
	}
	d.Package = pkg
	s.agents.Desired[deviceID+"/"+pkg] = &d
	return s.writeAgents()
}

// SetDesiredBatch records several wanted builds for one device in a single write, so a TV that
// asks for its list never sees some of them new and the rest old.
func (s *Store) SetDesiredBatch(deviceID string, m map[string]Desired) error {
	for pkg, d := range m {
		if !ValidPackage(pkg) || (d.InstalledPackage != "" && !ValidPackage(d.InstalledPackage)) {
			return fmt.Errorf("%q is not a valid package name", pkg)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.agents.Agents[deviceID]; !ok {
		return errors.New("no agent for this device")
	}
	if len(m) == 0 {
		return nil
	}
	for pkg, d := range m {
		d.Package = pkg
		s.agents.Desired[deviceID+"/"+pkg] = &d
	}
	err := s.writeAgents()
	s.kickLocked(deviceID) // the TV's waiting app can pick the new set up at once
	return err
}

// Prep says a run is still building a device's set of apps. It is kept in memory only, so a
// restart can never leave a TV waiting for a run that no longer exists.
type Prep struct {
	Total int       `json:"total"`
	Done  int       `json:"done"`
	Step  string    `json:"step"`
	Since time.Time `json:"since"`
}

// SetPreparing records (or updates) the progress of the run building a device's apps.
func (s *Store) SetPreparing(deviceID string, p Prep) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.preparing[deviceID] = p
}

// Preparing returns the progress of a device's set, if a run is building it now.
func (s *Store) Preparing(deviceID string) (Prep, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.preparing[deviceID]
	return p, ok
}

// ClearPreparing says the run has finished with a device's set (published or given up).
func (s *Store) ClearPreparing(deviceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.preparing, deviceID)
}

// ClearDesired drops the wanted build of an app a device no longer gets.
func (s *Store) ClearDesired(deviceID, pkg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.agents.Desired[deviceID+"/"+pkg]; !ok {
		return nil
	}
	delete(s.agents.Desired, deviceID+"/"+pkg)
	return s.writeAgents()
}

// DesiredFiles is the set of patched files some device still has to take, so cleaning up the
// output folder never removes a file a TV has not downloaded yet.
func (s *Store) DesiredFiles() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]bool{}
	for _, d := range s.agents.Desired {
		out[d.File] = true
	}
	return out
}

// ---- pairing mode ----

// maxAutoPerHour caps how many TVs are approved by themselves in an hour. Past it, pairing falls back
// to typing the code, so a misbehaving or hostile device on the network cannot create devices without end.
const maxAutoPerHour = 5

// ManualPairing says whether every pairing needs its code typed on the page.
func (s *Store) ManualPairing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings.ManualPairing
}

// SetManualPairing chooses between approving TVs by themselves (the default) and asking for the code.
func (s *Store) SetManualPairing(manual bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settings.ManualPairing = manual
	return s.write("settings.json", s.settings)
}

// TryAutoApprove says whether another TV may be approved without its code, and counts it if so.
func (s *Store) TryAutoApprove(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings.ManualPairing {
		return false
	}
	recent := s.autoPaired[:0]
	for _, t := range s.autoPaired {
		if now.Sub(t) < time.Hour {
			recent = append(recent, t)
		}
	}
	s.autoPaired = recent
	if len(s.autoPaired) >= maxAutoPerHour {
		return false
	}
	s.autoPaired = append(s.autoPaired, now)
	return true
}

// DeviceForTV finds the device a TV that asks to pair most likely is: the one at its address, else
// the one with its name. Empty when it is new.
func (s *Store) DeviceForTV(host, name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.settings.Devices {
		if d.Host != "" && d.Host == host {
			return d.ID
		}
	}
	for _, d := range s.settings.Devices {
		// a device without an address was paired over the internet: a LAN TV that happens to have the
		// same name must not take it over
		if d.Host != "" && name != "" && strings.EqualFold(d.Name, strings.TrimSpace(name)) {
			return d.ID
		}
	}
	return ""
}

// ---- waking a TV ----

func (s *Store) kickLocked(deviceID string) {
	s.kicks[deviceID]++
	if ch, ok := s.kickCh[deviceID]; ok {
		close(ch)
		delete(s.kickCh, deviceID)
	}
}

// Kick tells a TV's waiting app that something changed for it (its set was published, a log was
// asked for). Counters live in memory: after a restart they start again from zero, which the app
// reads as "changed" once.
func (s *Store) Kick(deviceID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kickLocked(deviceID)
}

// WaitKick returns as soon as the device's counter differs from since, or after timeout. changed is
// false when it timed out (or ctx ended) with nothing new.
func (s *Store) WaitKick(ctx context.Context, deviceID string, since int, timeout time.Duration) (n int, changed bool) {
	s.mu.Lock()
	if cur := s.kicks[deviceID]; cur != since {
		s.mu.Unlock()
		return cur, true
	}
	ch, ok := s.kickCh[deviceID]
	if !ok {
		ch = make(chan struct{})
		s.kickCh[deviceID] = ch
	}
	s.mu.Unlock()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-ch:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.kicks[deviceID], true
	case <-t.C:
	case <-ctx.Done():
	}
	return since, false
}

// ---- enrollment ----

var nonDigit = regexp.MustCompile(`\D`)

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func sixDigits() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "000000"
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func (s *Store) expireEnrollmentsLocked(now time.Time) {
	for id, e := range s.enrollments {
		if now.Sub(e.CreatedAt) > enrollTTL {
			delete(s.enrollments, id)
		}
	}
}

// NewEnrollment starts a pairing: the TV shows the code, the person types it on the page. The
// returned secret is what the app polls with; it is shown to nobody else.
func (s *Store) NewEnrollment(name, model, host string, abis []string, sdk int, now time.Time) (Enrollment, string, error) {
	return s.newEnrollment(name, model, host, abis, sdk, false, now)
}

// NewRemoteEnrollment is NewEnrollment for a request that came in on the public listener. host is
// whatever the caller or its proxy claims, and is never used to find a device.
func (s *Store) NewRemoteEnrollment(name, model, host string, abis []string, sdk int, now time.Time) (Enrollment, string, error) {
	return s.newEnrollment(name, model, host, abis, sdk, true, now)
}

func (s *Store) newEnrollment(name, model, host string, abis []string, sdk int, remote bool, now time.Time) (Enrollment, string, error) {
	name = strings.TrimSpace(name)
	if len(name) > 60 {
		name = name[:60]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireEnrollmentsLocked(now)
	// a TV that tries again replaces its earlier request instead of piling up beside it
	waiting := 0
	for id, old := range s.enrollments {
		switch {
		case old.Remote != remote:
		case old.token == "" && old.Host == host && old.Name == name:
			delete(s.enrollments, id)
		default:
			waiting++
		}
	}
	limit := maxEnrollments
	if remote {
		limit = maxRemoteEnrollments
		s.remoteAsked = slices.DeleteFunc(s.remoteAsked, func(t time.Time) bool { return now.Sub(t) >= time.Hour })
		if len(s.remoteAsked) >= maxRemotePerHour {
			return Enrollment{}, "", errors.New("too many pairing requests; try again later")
		}
	}
	if waiting >= limit {
		return Enrollment{}, "", errors.New("too many pairings waiting; try again in a few minutes")
	}
	if remote {
		s.remoteAsked = append(s.remoteAsked, now)
	}
	e := &Enrollment{ID: randomHex(8), Code: sixDigits(), Name: name, Model: truncate(model, 80), Host: host,
		ABIs: slices.Clone(abis), SDK: sdk, CreatedAt: now, Remote: remote, secret: randomHex(16)}
	s.enrollments[e.ID] = e
	return *e, e.secret, nil
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// DismissEnrollment forgets a waiting pairing, so the TV that asked is told it is gone.
func (s *Store) DismissEnrollment(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.enrollments[id]; !ok {
		return errors.New("no such pairing (it may have expired already)")
	}
	delete(s.enrollments, id)
	return nil
}

// DismissRemoteEnrollments forgets every waiting pairing from the public listener, and the hour's
// count of them, so a TV that was crowded out can ask at once.
func (s *Store) DismissRemoteEnrollments() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, e := range s.enrollments {
		if e.Remote && e.token == "" {
			delete(s.enrollments, id)
		}
	}
	s.remoteAsked = nil
}

// Enrollments lists the pairings waiting for approval, oldest first.
func (s *Store) Enrollments(now time.Time) []Enrollment {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireEnrollmentsLocked(now)
	out := []Enrollment{} // never nil: the page reads it as a list
	for _, e := range s.enrollments {
		if e.token == "" {
			out = append(out, *e)
		}
	}
	slices.SortFunc(out, func(a, b Enrollment) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

// ErrBadCode is returned for a wrong pairing code.
var ErrBadCode = errors.New("that is not the code the TV shows")

// ApproveEnrollment links a waiting TV to a device (an existing one by id, or a new one named name
// and found at the address it enrolled from) and makes its token. The token is kept for the app to
// collect once.
func (s *Store) ApproveEnrollment(id, code, deviceID, newName string, now time.Time) (Device, error) {
	code = nonDigit.ReplaceAllString(code, "")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireEnrollmentsLocked(now)
	e, ok := s.enrollments[id]
	if !ok {
		return Device{}, errors.New("this pairing has expired: start it again on the TV")
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(e.Code)) != 1 {
		return Device{}, ErrBadCode
	}
	var dev Device
	if deviceID != "" {
		i := s.deviceIndex(deviceID)
		if i < 0 {
			return Device{}, errors.New("no such device")
		}
		dev = s.settings.Devices[i]
	} else {
		name := strings.TrimSpace(newName)
		if name == "" {
			name = e.Name
		}
		host := e.Host
		if e.Remote {
			host = "" // the address of a proxy or a claim in a header: not where the TV can be found
		}
		d, err := s.addDeviceLocked(name, host)
		if err != nil {
			return Device{}, err
		}
		dev = d
		// at once: a restart before the next change to the settings would otherwise leave the TV with a
		// valid token and no device, so it got nothing and nobody was told
		if err := s.write("settings.json", s.settings); err != nil {
			s.settings.Devices = s.settings.Devices[:len(s.settings.Devices)-1]
			return Device{}, err
		}
	}
	token := randomHex(32)
	prev := s.agents.Agents[dev.ID]
	// pairing is a fresh start: what waited for the TV before it does not count against it
	a := &Agent{DeviceID: dev.ID, TokenHash: hashToken(token), EnrolledAt: now.Format(time.RFC3339), ReconnectedAt: now.Format(time.RFC3339)}
	if prev != nil { // pairing again keeps the run counter, so the agent's last seen number stays valid
		a.RunSeq = prev.RunSeq
	}
	s.agents.Agents[dev.ID] = a
	if len(e.ABIs) > 0 {
		info := s.state.Devices[dev.ID]
		if info == nil {
			info = &DeviceInfo{}
			s.state.Devices[dev.ID] = info
		}
		info.ABIs, info.SDK, info.SeenAt = slices.Clone(e.ABIs), e.SDK, now.Format(time.RFC3339)
		if err := s.write("state.json", s.state); err != nil {
			return Device{}, err
		}
	}
	e.token, e.deviceID = token, dev.ID
	return dev, s.writeAgents()
}

// CollectEnrollment hands the token to the app that enrolled, once, when the person has approved.
// approved is false while the pairing is still waiting; ok is false when it is unknown or expired
// or the secret is wrong.
func (s *Store) CollectEnrollment(id, secret string, now time.Time) (token, deviceID string, approved, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expireEnrollmentsLocked(now)
	e, found := s.enrollments[id]
	if !found || subtle.ConstantTimeCompare([]byte(secret), []byte(e.secret)) != 1 {
		return "", "", false, false
	}
	if e.token == "" {
		return "", "", false, true
	}
	token, deviceID = e.token, e.deviceID
	delete(s.enrollments, id)
	return token, deviceID, true, true
}

// ---- logs ----

func (s *Store) agentLogPath(deviceID string) string {
	return filepath.Join(s.dir, "agent-"+safeFile(deviceID)+".log")
}

var nonFile = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func safeFile(s string) string { return nonFile.ReplaceAllString(s, "_") }

// maxAgentLog caps an uploaded log.
const maxAgentLog = 512 << 10

// SaveAgentLog keeps the last log a TV uploaded, for the page.
func (s *Store) SaveAgentLog(deviceID, text string, now time.Time) error {
	if len(text) > maxAgentLog {
		text = text[len(text)-maxAgentLog:]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents.Agents[deviceID]
	if !ok {
		return errors.New("no agent for this device")
	}
	if err := os.WriteFile(s.agentLogPath(deviceID), []byte(text), 0o600); err != nil {
		return err
	}
	if a.Report == nil {
		a.Report = &AgentReport{}
	}
	a.Report.LogAt = now.Format(time.RFC3339)
	return s.writeAgents()
}

// AgentLog returns the last uploaded log.
func (s *Store) AgentLog(deviceID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(s.agentLogPath(deviceID))
	if err != nil {
		return "", false
	}
	return string(b), true
}
