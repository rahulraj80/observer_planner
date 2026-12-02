//go:build !sbo_omit_apps_sandbox && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/componentstate"
	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/sandboxexec"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
	"github.com/marmutapp/superbased-observer/internal/sdkapptoken"
	"github.com/marmutapp/superbased-observer/internal/sdksandbox"
)

// sdk_sandbox.go is the node half of the AI Apps SDK's sandbox facility
// (component apps.sandbox, owner decision 2026-12-02, ledger rows
// SDKSBX-1..6): an app holding a node-issued app token with the sdk:sandbox
// scope creates boxes on the SandHold node this machine is connected to,
// writes files, runs commands or code with the output streamed back, reads
// files and deletes the boxes, through /api/sdk/sandbox/* (routes in
// sdk_sandbox_routes.go).
//
// What holds:
//
//   - the key or org token never leaves the daemon: the app sees box ids and
//     output (every answer is redacted with the credential's secrets);
//   - D-14 per connection: an org (STS) connection is org compute; a key or
//     SANDHOLD_API_KEY connection is vendor hosted and runs only once a
//     person recorded the app's data-leaves consent (sandboxremote consent
//     record, scope sdk-app:<id>);
//   - every run goes through the sandboxexec Service with the sandhold row
//     in its executor table, so the Recorder grants and clamps its limits
//     and books it (execledger in the private build; see
//     sdk_sandbox_recorder.go's note);
//   - the isolation floor is the strongest of the app's min_isolation,
//     [terminal.sandbox] min_isolation and the org floor in force; the org's
//     allowed backends and allow_remote apply; a box weaker than asked is
//     refused and deleted by the wire client;
//   - the network is none unless the app asks for internet;
//   - per-app quota (boxes at once, runs per minute, box-minutes per day)
//     and the machine's hosted spend caps (max_run_minutes,
//     daily_box_minutes) bound every box;
//   - an app's first box on a profile waits for a person (the ask rule
//     SDKSBX-ASK);
//   - every box carries the app and run labels and a hosted teardown record
//     whose helper is this daemon, so a box the daemon lost (a restart)
//     shows in the leftover list and is swept at the next start.

// sdkSandboxComponent is the component id.
const sdkSandboxComponent = "apps.sandbox"

// sdkSandboxBackend is the backend row the facility runs on.
const sdkSandboxBackend = "sandhold"

// sdkSandboxOrg is the ledger org of a node-local run.
const sdkSandboxOrg = "local"

func init() {
	componentOptInRules = append(componentOptInRules, func(snap componentstate.Snapshot, id string) (bool, bool) {
		if id != sdkSandboxComponent {
			return false, false
		}
		return true, sdkSandboxSelected(snap)
	})
}

// sdkSandboxSelected: the component is opt-in like the sandbox drivers (the
// [components] block must add it) and needs the SandHold driver.
func sdkSandboxSelected(snap componentstate.Snapshot) bool {
	return snap.BlockSelects(sdkSandboxComponent) && snap.ModuleActive(sdkSandboxComponent) && sandboxDriverSelected(snap, sandholdComponent)
}

// sdkSandboxActive reports whether the facility is on under the config at
// cfgPath (a variable so tests set it).
var sdkSandboxActive = func(cfgPath string) bool {
	cfg, _, err := config.LoadGovernance(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		return false
	}
	return sdkSandboxSelected(componentSnapshotForConfig(cfg))
}

// ---- the app store ---------------------------------------------------------

// sdkAppRecord is one app: its token record, its sandbox quota, the
// profiles a person allowed and its data-leaves consent.
type sdkAppRecord struct {
	sdkapptoken.App
	Quota sdksandbox.Quota `json:"quota"`
	// Profiles are the profiles a person allowed (the ask rule's keys).
	Profiles []string `json:"profiles_allowed,omitempty"`
	// Consent is the data-leaves consent for a key connection.
	Consent *sandboxremote.ConsentRecord `json:"consent,omitempty"`
	// BoxMinutes counts the box-minutes reserved per UTC day.
	BoxMinutes map[string]int `json:"box_minutes,omitempty"`
}

// sdkAppsFile is the stored shape.
type sdkAppsFile struct {
	Version int            `json:"version"`
	Apps    []sdkAppRecord `json:"apps"`
}

// sdkAppsPath is the owner-only app store.
func sdkAppsPath(observerDir string) string {
	return filepath.Join(observerDir, "sdk-apps", "apps.json")
}

// sdkBox is one open box as the daemon tracks it.
type sdkBox struct {
	ID, App, AppName, RunLabel, RunID string
	Profile, Network, Isolation       string
	Endpoint                          string
	Created, Expires                  time.Time
	Minutes                           int
}

// sdkConn is the connection a call goes over: the client and what it is.
type sdkConn struct {
	client   sandboxremote.Client
	via      string // "org", "key" or "env"
	endpoint string
	secrets  []string
}

// sdkSandbox is the daemon's facility.
type sdkSandbox struct {
	cfgPath     string
	observerDir string
	caller      sandholdCaller
	now         func() time.Time
	random      io.Reader
	pid         int
	// connect opens the connection (tests replace it).
	connect func(ctx context.Context) (sdkConn, error)
	// floors reads the org floor in force (min class, allowed backends,
	// forbid remote); tests replace it.
	floors func() (vocab.IsoClass, []string, bool)
	// recorder books every run (XL-1).
	recorder sandboxexec.Recorder

	mu    sync.Mutex
	boxes map[string]*sdkBox
	runs  map[string][]time.Time
	asks  map[string]map[string]time.Time
	// pending counts the creates in flight per app (boxes at once).
	pending map[string]int
	seq     uint64
}

// sdkSandboxRecorder builds the run recorder; the private build replaces it
// with the execledger recorder (sdk_sandbox_execledger.go). The default is
// sandboxexec's grant-and-clamp NopRecorder: the box-minutes still book in
// the hosted spend ledger.
var sdkSandboxRecorder = func(observerDir string) (sandboxexec.Recorder, string) {
	return sandboxexec.NopRecorder{}, "box-minutes in the hosted spend ledger (no execution ledger in this build)"
}

// newSDKSandbox builds the facility over the observer directory.
func newSDKSandbox(cfgPath, observerDir string, caller sandholdCaller) *sdkSandbox {
	rec, _ := sdkSandboxRecorder(observerDir)
	s := &sdkSandbox{
		cfgPath: cfgPath, observerDir: observerDir, caller: caller, now: time.Now, random: rand.Reader, pid: os.Getpid(),
		recorder: rec, boxes: map[string]*sdkBox{}, runs: map[string][]time.Time{}, asks: map[string]map[string]time.Time{},
		pending: map[string]int{},
	}
	s.connect = s.realConnect
	s.floors = sdkOrgFloors
	return s
}

// sdkOrgFloors reads the org floor in force.
func sdkOrgFloors() (vocab.IsoClass, []string, bool) {
	spec, ok := isolationFloorsInForce()
	if !ok {
		return "", nil, false
	}
	return spec.MinIsolation, spec.AllowedBackends, spec.ForbidRemote
}

// realConnect resolves this machine's SandHold connection.
func (s *sdkSandbox) realConnect(ctx context.Context) (sdkConn, error) {
	v, ok := sandboxremote.VendorFor(sandboxremote.VendorSandHold)
	if !ok {
		return sdkConn{}, errors.New("this build has no SandHold row")
	}
	endpoint := sandholdNode(s.observerDir)
	if endpoint == "" {
		return sdkConn{}, errors.New("this machine is not connected to a SandHold node; connect it on the dashboard (Terminals > Sandboxes)")
	}
	cred, err := sandholdHostedCredential(s.observerDir)
	if err != nil {
		return sdkConn{}, err
	}
	if err := sandboxremote.CheckBinding(cred, v, endpoint); err != nil {
		return sdkConn{}, err
	}
	// The key goes only to the node it is bound to (checked above); this
	// build connects with a key only.
	c, err := sandhold.NewBox(endpoint, cred.Get(sandhold.EnvKey))
	if err != nil {
		return sdkConn{}, err
	}
	via := "key"
	switch cred.Source {
	case sandboxremote.SourceMinted:
		via = "org"
	case sandboxremote.SourceEnv:
		via = "env"
	}
	return sdkConn{client: c, via: via, endpoint: endpoint, secrets: cred.Secrets()}, nil
}

// redact removes the connection's secrets from a message.
func (c sdkConn) redact(msg string) string { return sandboxremote.Redact(msg, c.secrets) }

// load reads the app store (an absent file is empty).
func (s *sdkSandbox) load() (sdkAppsFile, error) {
	var f sdkAppsFile
	b, err := hostedReadOwned(sdkAppsPath(s.observerDir))
	if errors.Is(err, fs.ErrNotExist) {
		return sdkAppsFile{Version: 1}, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("the SDK app store does not parse (%w); fix or remove %s", err, sdkAppsPath(s.observerDir))
	}
	return f, nil
}

// update reads, changes and writes the app store under the mutex.
func (s *sdkSandbox) update(change func(f *sdkAppsFile) error) error {
	f, err := s.load()
	if err != nil {
		return err
	}
	if err := change(&f); err != nil {
		return err
	}
	f.Version = 1
	return hostedWriteOwned(sdkAppsPath(s.observerDir), f)
}

// appTokens is the token records of the store.
func appTokens(f sdkAppsFile) []sdkapptoken.App {
	out := make([]sdkapptoken.App, 0, len(f.Apps))
	for _, a := range f.Apps {
		out = append(out, a.App)
	}
	return out
}

// find returns the record of app id (nil when none).
func (f *sdkAppsFile) find(id string) *sdkAppRecord {
	for i := range f.Apps {
		if f.Apps[i].ID == id {
			return &f.Apps[i]
		}
	}
	return nil
}

// requestToken mints a pending app token.
func (s *sdkSandbox) requestToken(name string, scopes []string) (string, sdkapptoken.App, *sdksandbox.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var tok string
	var app sdkapptoken.App
	err := s.update(func(f *sdkAppsFile) error {
		if err := sdkapptoken.CanRequest(appTokens(*f)); err != nil {
			return &sdksandbox.Refusal{Status: 429, Code: sdksandbox.CodeQuotaExceeded, Message: sentence(err.Error())}
		}
		t, a, err := sdkapptoken.Mint(s.random, name, scopes, s.now())
		if err != nil {
			return sdksandbox.BadRequest("%s", sentence(err.Error()))
		}
		tok, app = t, a
		f.Apps = append(f.Apps, sdkAppRecord{App: a, Quota: sdksandbox.DefaultQuota})
		return nil
	})
	if err != nil {
		return "", sdkapptoken.App{}, asRefusal(err)
	}
	return tok, app, nil
}

// authorize finds the app of a bearer token holding scope.
func (s *sdkSandbox) authorize(token string) (sdkAppRecord, *sdksandbox.Refusal) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.load()
	if err != nil {
		return sdkAppRecord{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
	}
	app, ref := sdkapptoken.Check(appTokens(f), token, sdkapptoken.ScopeSandbox)
	if ref != nil {
		return sdkAppRecord{}, &sdksandbox.Refusal{Status: ref.Status, Code: ref.Code, Message: ref.Message}
	}
	return *f.find(app.ID), nil
}

// decide applies a person's decision to an app (approve, deny, revoke) and
// records the data-leaves consent with an approval when the connection is
// a key.
func (s *sdkSandbox) decide(ctx context.Context, id string, ev sdkapptoken.Event) *sdksandbox.Refusal {
	var facts *sandboxremote.ConsentFacts
	if ev == sdkapptoken.EventApprove {
		if conn, err := s.connect(ctx); err == nil && conn.via != "org" {
			f := s.consentFacts(id, conn)
			facts = &f
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.update(func(f *sdkAppsFile) error {
		a := f.find(id)
		if a == nil {
			return &sdksandbox.Refusal{Status: 404, Code: sdksandbox.CodeNotFound, Message: "There is no such app on this node."}
		}
		next, err := sdkapptoken.Transition(a.Status, ev)
		if err != nil {
			return &sdksandbox.Refusal{Status: 409, Code: "bad_state", Message: sentence(err.Error())}
		}
		a.Status, a.DecidedAt, a.DecidedBy = next, s.now().UTC(), "dashboard"
		if facts != nil {
			rec := sandboxremote.NewConsent(*facts, s.now().UTC().Format(time.RFC3339))
			a.Consent = &rec
		}
		return nil
	})
	if err != nil {
		return asRefusal(err)
	}
	if ev == sdkapptoken.EventRevoke {
		go s.deleteAppBoxes(context.WithoutCancel(ctx), id)
	}
	return nil
}

// allowProfile records a person's allow of an app's runs on a profile, or
// its data-leaves consent on the current key connection.
func (s *sdkSandbox) allow(ctx context.Context, id, profile string, consent bool) *sdksandbox.Refusal {
	var facts *sandboxremote.ConsentFacts
	if consent {
		conn, err := s.connect(ctx)
		if err != nil {
			return &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
		}
		f := s.consentFacts(id, conn)
		facts = &f
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.update(func(f *sdkAppsFile) error {
		a := f.find(id)
		if a == nil {
			return &sdksandbox.Refusal{Status: 404, Code: sdksandbox.CodeNotFound, Message: "There is no such app on this node."}
		}
		if a.Status != sdkapptoken.StatusApproved {
			return &sdksandbox.Refusal{Status: 409, Code: "bad_state", Message: "Approve the app first."}
		}
		if facts != nil {
			rec := sandboxremote.NewConsent(*facts, s.now().UTC().Format(time.RFC3339))
			a.Consent = &rec
		}
		if !consent {
			key := sdksandbox.ProfileKey(profile)
			if !sdkContains(a.Profiles, key) {
				a.Profiles = append(a.Profiles, key)
				sort.Strings(a.Profiles)
			}
		}
		return nil
	})
	if err != nil {
		return asRefusal(err)
	}
	if !consent {
		delete(s.asks[id], sdksandbox.ProfileKey(profile))
	}
	return nil
}

// remove forgets an app that is not approved (deny or revoke first).
func (s *sdkSandbox) remove(id string) *sdksandbox.Refusal {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.update(func(f *sdkAppsFile) error {
		for i, a := range f.Apps {
			if a.ID != id {
				continue
			}
			if a.Status == sdkapptoken.StatusApproved {
				return &sdksandbox.Refusal{Status: 409, Code: "bad_state", Message: "Revoke the app before you remove it."}
			}
			f.Apps = append(f.Apps[:i], f.Apps[i+1:]...)
			return nil
		}
		return &sdksandbox.Refusal{Status: 404, Code: sdksandbox.CodeNotFound, Message: "There is no such app on this node."}
	})
	if err != nil {
		return asRefusal(err)
	}
	delete(s.asks, id)
	return nil
}

// consentFacts are the facts an app's data-leaves consent binds: the node,
// that no model key goes in, the network the app chooses per box (none by
// default), the app's scope and the machine's spend caps.
func (s *sdkSandbox) consentFacts(appID string, conn sdkConn) sandboxremote.ConsentFacts {
	maxRun, daily := s.hostedCaps()
	return sandboxremote.ConsentFacts{
		Provider: sandboxremote.VendorSandHold, Endpoint: conn.endpoint, Region: "the node's",
		Custody: "none", Tier: "none unless the app asks for internet", Capture: "none",
		ScopeKey: "sdk-app:" + appID, MaxRunMinutes: maxRun, DailyBoxMinutes: daily,
	}
}

// hostedCaps reads the machine's hosted spend caps (max_run_minutes,
// daily_box_minutes), with the config defaults.
func (s *sdkSandbox) hostedCaps() (int, int) {
	d := config.Default().Terminal.Sandbox.Hosted
	maxRun, daily := d.MaxRunMinutes, d.DailyBoxMinutes
	if cfg, _, err := config.LoadGovernance(config.LoadOptions{GlobalPath: s.cfgPath}); err == nil {
		h := cfg.Terminal.Sandbox.Hosted
		if h.MaxRunMinutes > 0 {
			maxRun = h.MaxRunMinutes
		}
		if h.DailyBoxMinutes > 0 {
			daily = h.DailyBoxMinutes
		}
	}
	return maxRun, daily
}

// machineFloor is [terminal.sandbox] min_isolation.
func (s *sdkSandbox) machineFloor() vocab.IsoClass {
	cfg, _, err := config.LoadGovernance(config.LoadOptions{GlobalPath: s.cfgPath})
	if err != nil {
		return ""
	}
	return vocab.IsoClass(strings.TrimSpace(cfg.Terminal.Sandbox.MinIsolation))
}

// ---- boxes -------------------------------------------------------------------

// reap drops tracked boxes past their lifetime (the backend ended them):
// their records go and their minutes settle. Called under s.mu.
func (s *sdkSandbox) reapLocked() {
	now := s.now()
	for id, b := range s.boxes {
		if now.Before(b.Expires) {
			continue
		}
		delete(s.boxes, id)
		s.settle(b, now)
	}
}

// usageLocked is an app's usage now. Called under s.mu.
func (s *sdkSandbox) usageLocked(rec sdkAppRecord) sdksandbox.Usage {
	u := sdksandbox.Usage{BoxMinutesToday: rec.BoxMinutes[sandboxremote.DayOf(s.now())], OpenBoxes: s.pending[rec.ID]}
	for _, b := range s.boxes {
		if b.App == rec.ID {
			u.OpenBoxes++
		}
	}
	u.RunsLastMinute, s.runs[rec.ID] = sdksandbox.RunsInLastMinute(s.runs[rec.ID], s.now())
	return u
}

// d14 decides whether the connection may run the app's code (plan decision
// D-14 per connection): an org connection is org compute; a key connection
// is vendor hosted and needs the app's data-leaves consent.
func (s *sdkSandbox) d14(rec sdkAppRecord, conn sdkConn) (sandboxexec.BackendFacts, *sdksandbox.Refusal) {
	facts := sandboxexec.BackendFacts{ID: sdkSandboxBackend, OrgCompute: conn.via == "org", VendorHosted: conn.via != "org"}
	if facts.VendorHosted {
		facts.DataLeavesConsented = sandboxremote.CheckConsent(rec.Consent, s.consentFacts(rec.ID, conn)) == sandboxremote.ConsentOK
	}
	if ok, _ := sandboxexec.AllowedByD14(facts); !ok {
		return facts, &sdksandbox.Refusal{Status: 409, Code: sdksandbox.CodeConsentRequired, Message: fmt.Sprintf(
			"This machine reaches SandHold with a key, so the files and code of the app %q leave this machine for %s. A person agrees to that once on the Observer dashboard (Terminals > Sandboxes > Apps).", rec.Name, conn.endpoint,
		)}
	}
	return facts, nil
}

// orgLock applies the org floor lock: allowed backends and allow_remote.
func (s *sdkSandbox) orgLock() (vocab.IsoClass, *sdksandbox.Refusal) {
	minClass, allowed, forbidRemote := s.floors()
	if allowed != nil && !sdkContains(allowed, sdkSandboxBackend) {
		return "", &sdksandbox.Refusal{Status: 403, Code: sdksandbox.CodeIsolationRefused, Message: "Your organization does not allow sandboxes on SandHold from this machine."}
	}
	if forbidRemote {
		return "", &sdksandbox.Refusal{Status: 403, Code: sdksandbox.CodeIsolationRefused, Message: "Your organization does not allow remote sandboxes from this machine."}
	}
	return minClass, nil
}

// create makes a box for app rec.
func (s *sdkSandbox) createBox(ctx context.Context, rec sdkAppRecord, in sdksandbox.Created) (sdksandbox.Box, *sdksandbox.Refusal) {
	orgMin, ref := s.orgLock()
	if ref != nil {
		return sdksandbox.Box{}, ref
	}
	conn, err := s.connect(ctx)
	if err != nil {
		return sdksandbox.Box{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
	}
	if _, ref := s.d14(rec, conn); ref != nil {
		return sdksandbox.Box{}, ref
	}
	if ref := sdksandbox.AskFirstRun(rec.Name, in.Profile, rec.Profiles); ref != nil {
		s.noteAsk(rec.ID, in.Profile)
		return sdksandbox.Box{}, ref
	}
	floor := sdksandbox.Floor(in.MinIsolation, s.machineFloor(), orgMin)
	maxRun, daily := s.hostedCaps()
	now := s.now()

	s.mu.Lock()
	s.reapLocked()
	ttl, ref := rec.Quota.PlanBox(rec.Name, s.usageLocked(rec), in.TTL)
	if ref != nil {
		s.mu.Unlock()
		return sdksandbox.Box{}, ref
	}
	minutes := int((ttl + time.Minute - 1) / time.Minute)
	if minutes > maxRun {
		minutes, ttl = maxRun, time.Duration(maxRun)*time.Minute
	}
	used := hostedLedgerUsed(s.observerDir, sandboxremote.VendorSandHold, now, daily)
	if m, err := sandboxremote.PlanTimeout(minutes, daily, used); err != nil {
		s.mu.Unlock()
		return sdksandbox.Box{}, &sdksandbox.Refusal{Status: 429, Code: sdksandbox.CodeQuotaExceeded, Message: fmt.Sprintf("This machine has used %d of its %d SandHold box-minutes today (daily_box_minutes). Boxes can be created again tomorrow (UTC).", used, daily)}
	} else if m < minutes {
		minutes, ttl = m, time.Duration(m)*time.Minute
	}
	s.seq++
	label := sdksandbox.RunLabel(rec.ID, uint64(now.UnixNano())+s.seq)
	s.pending[rec.ID]++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.pending[rec.ID]--; s.pending[rec.ID] <= 0 {
			delete(s.pending, rec.ID)
		}
		s.mu.Unlock()
	}()

	// The reservations and the record come before the create, so a killed
	// daemon still counts the box and the sweep can find it.
	if err := hostedUpdateLedger(s.observerDir, now, func(l *sandboxremote.Ledger) error {
		l.Reserve(sandboxremote.VendorSandHold, sandboxremote.DayOf(now), label, minutes)
		return nil
	}); err != nil {
		return sdksandbox.Box{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: "The spend ledger could not be written, so no box was created."}
	}
	if err := s.bookMinutes(rec.ID, now, minutes); err != nil {
		s.settleLabel(label, 0)
		return sdksandbox.Box{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: "The app store could not be written, so no box was created."}
	}
	record := sandboxremote.NewIntent(label, sandboxremote.VendorSandHold, conn.endpoint, "", label, now, ttl)
	record.Extra = map[string]string{hostedHelperPIDKey: strconv.Itoa(s.pid), sdksandbox.LabelApp: rec.ID}
	if err := hostedSaveRecord(s.observerDir, record); err != nil {
		s.settleLabel(label, 0)
		return sdksandbox.Box{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: "The box record could not be written, so no box was created."}
	}
	spec := sandboxremote.BoxSpec{
		RunID: label, Labels: sdksandbox.Labels(sandboxremote.LabelKey, label, rec.ID, in.RunID),
		Template: in.Profile, TimeoutSeconds: int(ttl / time.Second), Tier: sdkBoxTier(in), Isolation: floor,
	}
	info, err := conn.client.Create(ctx, spec)
	if err != nil {
		if errors.Is(err, sandboxremote.ErrCreateUnknown) {
			_ = record.Apply(sandboxremote.EvCreateLost)
			_ = hostedSaveRecord(s.observerDir, record)
		} else {
			_ = record.Apply(sandboxremote.EvCreateFailed)
			_ = hostedRemoveRecord(s.observerDir, record)
			s.settleLabel(label, 0)
		}
		return sdksandbox.Box{}, createRefusal(err, conn)
	}
	_ = record.Apply(sandboxremote.EvCreateOK)
	_ = record.Apply(sandboxremote.EvStarted)
	record.VendorID = info.ID
	if !info.Deadline.IsZero() {
		record.Deadline = info.Deadline
	}
	_ = hostedSaveRecord(s.observerDir, record)
	b := &sdkBox{
		ID: info.ID, App: rec.ID, AppName: rec.Name, RunLabel: label, RunID: in.RunID, Profile: in.Profile,
		Network: sdkBoxNetwork(info.Extra["network"], in.Network), Isolation: info.Extra["isolation"], Endpoint: conn.endpoint,
		Created: now, Expires: record.Deadline, Minutes: minutes,
	}
	s.mu.Lock()
	s.boxes[info.ID] = b
	s.mu.Unlock()
	return boxView(b), nil
}

// sdkBoxTier is the network tier a box is created at. With no profile it
// is the app's choice (none unless it asks internet). A named profile's
// own network decides (owner, 2026-12-02: a profile's derived network is
// its hosts plus the hosts of its bound secrets), the same as a terminal
// launched from that profile: the internet tier sends no network of its
// own with a profile, so the node applies the profile's, and the hosted
// core deletes a box whose network or allow list leaves the profile's
// (CheckProfileGot, CheckDerivedGot). A person allowed the profile for the
// app on the first run, so its network is the person's choice.
func sdkBoxTier(in sdksandbox.Created) vocab.Tier {
	if in.Profile != "" {
		return vocab.TierInternet
	}
	return sdksandbox.Tier(in.Network)
}

// sdkBoxNetwork is the network word the app sees: none when the node says
// the box got none, internet when it got a limited or open network, and the
// app's ask when the node did not say.
func sdkBoxNetwork(got, asked string) string {
	switch got {
	case "":
		return asked
	case "none": // the node's word, as sandhold.NetworkNone
		return sdksandbox.NetworkNone
	}
	return sdksandbox.NetworkInternet
}

// createRefusal maps a create error onto a refusal, redacted.
func createRefusal(err error, conn sdkConn) *sdksandbox.Refusal {
	msg := sentence(conn.redact(err.Error()))
	switch {
	case errors.Is(err, sandboxremote.ErrRefused):
		return &sdksandbox.Refusal{Status: 409, Code: sdksandbox.CodeIsolationRefused, Message: msg}
	case errors.Is(err, sandboxremote.ErrTemplateUnavailable):
		return &sdksandbox.Refusal{Status: 404, Code: sdksandbox.CodeNotFound, Message: "The backend has no such profile. " + msg}
	case errors.Is(err, sandboxremote.ErrFull), errors.Is(err, sandboxremote.ErrRateLimited):
		return &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: msg}
	}
	return &sdksandbox.Refusal{Status: 502, Code: sdksandbox.CodeBackendError, Message: msg}
}

// boxView is what the app sees of a box.
func boxView(b *sdkBox) sdksandbox.Box {
	v := sdksandbox.Box{ID: b.ID, Profile: b.Profile, Isolation: b.Isolation, Network: b.Network, RunID: b.RunID, Backend: sdkSandboxBackend}
	if !b.Expires.IsZero() {
		v.ExpiresAt = b.Expires.UTC().Format(time.RFC3339)
	}
	return v
}

// noteAsk remembers a pending ask for the dashboard.
func (s *sdkSandbox) noteAsk(appID, profile string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.asks[appID] == nil {
		s.asks[appID] = map[string]time.Time{}
	}
	s.asks[appID][sdksandbox.ProfileKey(profile)] = s.now().UTC()
}

// bookMinutes adds an app's box-minutes for today.
func (s *sdkSandbox) bookMinutes(appID string, now time.Time, minutes int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(func(f *sdkAppsFile) error {
		a := f.find(appID)
		if a == nil {
			return errors.New("no such app")
		}
		if a.BoxMinutes == nil {
			a.BoxMinutes = map[string]int{}
		}
		day := sandboxremote.DayOf(now)
		a.BoxMinutes[day] += minutes
		for d := range a.BoxMinutes {
			if d < sandboxremote.DayOf(now.AddDate(0, 0, -7)) {
				delete(a.BoxMinutes, d)
			}
		}
		return nil
	})
}

// settleLabel settles a reservation in the hosted spend ledger.
func (s *sdkSandbox) settleLabel(label string, ran time.Duration) {
	_ = hostedUpdateLedger(s.observerDir, s.now(), func(l *sandboxremote.Ledger) error {
		l.Settle(label, ran)
		return nil
	})
}

// settle ends a box's bookkeeping: the ledger settles at the minutes it ran
// and its record goes.
func (s *sdkSandbox) settle(b *sdkBox, now time.Time) {
	ran := now.Sub(b.Created)
	if !b.Expires.IsZero() && now.After(b.Expires) {
		ran = b.Expires.Sub(b.Created)
	}
	s.settleLabel(b.RunLabel, ran)
	if rec, err := hostedFindRecord(s.observerDir, b.RunLabel); err == nil {
		rec.State = sandboxremote.StateGone
		_ = hostedRemoveRecord(s.observerDir, rec)
	}
}

// box returns an app's open box (nil when the app has no such box).
func (s *sdkSandbox) box(appID, id string) *sdkBox {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reapLocked()
	b := s.boxes[id]
	if b == nil || b.App != appID {
		return nil
	}
	return b
}

// errNoBox is the refusal of a box the app does not have.
var errNoBox = &sdksandbox.Refusal{Status: 404, Code: sdksandbox.CodeNotFound, Message: "This app has no open box with that id."}

// deleteBox deletes an app's box and settles it.
func (s *sdkSandbox) deleteBox(ctx context.Context, appID, id string) *sdksandbox.Refusal {
	b := s.box(appID, id)
	if b == nil {
		return errNoBox
	}
	conn, err := s.connect(ctx)
	if err != nil {
		return &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
	}
	if err := hostedDeleteConfirmed(ctx, conn.client, id); err != nil {
		return &sdksandbox.Refusal{Status: 502, Code: sdksandbox.CodeBackendError, Message: sentence(conn.redact(err.Error()))}
	}
	s.mu.Lock()
	delete(s.boxes, id)
	s.mu.Unlock()
	s.settle(b, s.now())
	return nil
}

// deleteAppBoxes deletes every open box of an app (a revoke).
func (s *sdkSandbox) deleteAppBoxes(ctx context.Context, appID string) {
	s.mu.Lock()
	var ids []string
	for id, b := range s.boxes {
		if b.App == appID {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		_ = s.deleteBox(cctx, appID, id)
		cancel()
	}
}

// sweepLeftovers deletes the boxes of SDK records a previous daemon left
// (their helper is not this process): the leftover list shows them, and the
// start sweeps them. It returns how many it deleted.
func (s *sdkSandbox) sweepLeftovers(ctx context.Context) int {
	recs := hostedLoadRecords(s.observerDir)
	n := 0
	var conn *sdkConn
	for _, rec := range recs {
		if !sdksandbox.IsSDKRun(rec.RunID) || rec.Extra[hostedHelperPIDKey] == strconv.Itoa(s.pid) || rec.State == sandboxremote.StateGone {
			continue
		}
		if conn == nil {
			c, err := s.connect(ctx)
			if err != nil {
				return n
			}
			conn = &c
		}
		ids := []string{rec.VendorID}
		if rec.VendorID == "" {
			list, err := conn.client.ListByLabel(ctx, sandboxremote.LabelKey, rec.RunID)
			if err != nil {
				continue
			}
			ids = ids[:0]
			for _, b := range list {
				ids = append(ids, b.ID)
			}
		}
		ok := true
		for _, id := range ids {
			if err := hostedDeleteConfirmed(ctx, conn.client, id); err != nil {
				ok = false
			}
		}
		if !ok {
			continue
		}
		hostedSettleLeftover(s.observerDir, rec, s.now())
		rec.State = sandboxremote.StateGone
		if hostedRemoveRecord(s.observerDir, rec) == nil {
			n++
		}
	}
	return n
}

// ---- files -------------------------------------------------------------------

// writeFiles writes files into an app's box.
func (s *sdkSandbox) writeFiles(ctx context.Context, appID, id string, files []sdksandbox.File) *sdksandbox.Refusal {
	if s.box(appID, id) == nil {
		return errNoBox
	}
	conn, err := s.connect(ctx)
	if err != nil {
		return &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
	}
	up := make([]sandboxremote.UploadFile, 0, len(files))
	for _, f := range files {
		data := f.Data
		up = append(up, sandboxremote.UploadFile{Path: f.BoxPath, Mode: f.Mode, Size: int64(len(data)), Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(data)), nil
		}})
	}
	if err := conn.client.WriteFiles(ctx, id, up); err != nil {
		return &sdksandbox.Refusal{Status: 502, Code: sdksandbox.CodeBackendError, Message: sentence(conn.redact(err.Error()))}
	}
	return nil
}

// readFile reads a file out of an app's box.
func (s *sdkSandbox) readFile(ctx context.Context, appID, id, boxPath string, max int64) ([]byte, *sdksandbox.Refusal) {
	if s.box(appID, id) == nil {
		return nil, errNoBox
	}
	conn, err := s.connect(ctx)
	if err != nil {
		return nil, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
	}
	b, err := conn.client.ReadFile(ctx, id, boxPath, max)
	if err != nil {
		if errors.Is(err, sandboxremote.ErrNotFound) {
			return nil, &sdksandbox.Refusal{Status: 404, Code: sdksandbox.CodeNotFound, Message: "There is no such file in the box."}
		}
		return nil, &sdksandbox.Refusal{Status: 502, Code: sdksandbox.CodeBackendError, Message: sentence(conn.redact(err.Error()))}
	}
	return b, nil
}

// ---- runs --------------------------------------------------------------------

// sdkSandboxCaps are the caps of an SDK run (the app lowers wall_ms and
// output_bytes; the rest are the backend's own).
func sdkSandboxCaps() map[string]int64 {
	return map[string]int64{sandboxexec.LimitWallMS: sdksandbox.MaxWallMS, sandboxexec.LimitOutputBytes: sdksandbox.MaxOutputBytes}
}

// run runs a command or code in an app's box through the sandboxexec
// Service, whose executor table holds the sandhold row (the box executor
// below) and whose Recorder books the run.
func (s *sdkSandbox) run(ctx context.Context, rec sdkAppRecord, id string, ex sdksandbox.Exec, stream func(string, []byte)) (sdksandbox.ExecResult, *sdksandbox.Refusal) {
	b := s.box(rec.ID, id)
	if b == nil {
		return sdksandbox.ExecResult{}, errNoBox
	}
	s.mu.Lock()
	ref := rec.Quota.CheckRun(rec.Name, s.usageLocked(rec))
	if ref == nil {
		s.runs[rec.ID] = append(s.runs[rec.ID], s.now())
	}
	s.mu.Unlock()
	if ref != nil {
		return sdksandbox.ExecResult{}, ref
	}
	conn, err := s.connect(ctx)
	if err != nil {
		return sdksandbox.ExecResult{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
	}
	facts, ref := s.d14(rec, conn)
	if ref != nil {
		return sdksandbox.ExecResult{}, ref
	}
	settings := sandboxexec.Settings{
		Enabled: true, Backend: sdkSandboxBackend, Caps: sdkSandboxCaps(), MaxCodeBytes: sdksandbox.MaxCodeBytes,
		Runtimes: map[string]string{},
	}
	for _, r := range sdksandbox.Runtimes() {
		settings.Runtimes[r] = r
	}
	svc := sandboxexec.New(settings, []sandboxexec.BackendFacts{facts},
		map[string]sandboxexec.Executor{sdkSandboxBackend: &sdkBoxExecutor{client: conn.client, redact: conn.redact}}, s.recorder)
	if ok, why := svc.Available(sdkSandboxOrg); !ok {
		return sdksandbox.ExecResult{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(why)}
	}
	execID := s.execID()
	req := sandboxexec.Request{
		Org: sdkSandboxOrg, ExecID: execID, Runtime: ex.Runtime, Code: ex.Code, Limits: ex.Limits,
		Box: id, Argv: ex.Argv, Stream: stream,
	}
	exec, err := svc.Execute(ctx, req, nil)
	switch {
	case errors.Is(err, sandboxexec.ErrInvalidRequest):
		return sdksandbox.ExecResult{}, sdksandbox.BadRequest("%s", sentence(strings.TrimPrefix(err.Error(), sandboxexec.ErrInvalidRequest.Error()+": ")))
	case errors.Is(err, sandboxexec.ErrRecorder), errors.Is(err, sandboxexec.ErrUnavailable):
		return sdksandbox.ExecResult{}, &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeExecRefused, Message: "The execution ledger could not record the run, so nothing ran."}
	}
	if exec.Refusal != "" {
		return sdksandbox.ExecResult{}, &sdksandbox.Refusal{Status: 429, Code: sdksandbox.CodeExecRefused, Message: fmt.Sprintf("The execution ledger refused the run (%s), so nothing ran.", exec.Refusal)}
	}
	r := exec.Result
	// The app sees the limits the run was held to (the backend holds no
	// other).
	granted := map[string]int64{}
	for _, k := range []string{sandboxexec.LimitWallMS, sandboxexec.LimitOutputBytes} {
		if v, ok := exec.Granted[k]; ok {
			granted[k] = v
		}
	}
	out := sdksandbox.ExecResult{
		ExitCode: r.ExitCode, Outcome: exec.Outcome, Stdout: string(r.Stdout), Stderr: string(r.Stderr),
		StdoutTruncated: r.StdoutTruncated, StderrTruncated: r.StderrTruncated, Granted: granted, Used: r.Used,
		ExecID: execID, Detail: conn.redact(r.Detail),
	}
	if err != nil {
		out.Outcome, out.Detail = sandboxexec.OutcomeError, sentence(conn.redact(err.Error()))
	}
	return out, nil
}

// execID is a fresh execution id.
func (s *sdkSandbox) execID() string {
	b := make([]byte, 12)
	_, _ = io.ReadFull(s.random, b)
	return "sdkx_" + hex.EncodeToString(b)
}

// runCode is the one-shot run: a box, the files, the code, the delete.
func (s *sdkSandbox) runCode(ctx context.Context, rec sdkAppRecord, in sdksandbox.Created, files []sdksandbox.File, ex sdksandbox.Exec) (sdksandbox.ExecResult, *sdksandbox.Refusal) {
	box, ref := s.createBox(ctx, rec, in)
	if ref != nil {
		return sdksandbox.ExecResult{}, ref
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		_ = s.deleteBox(dctx, rec.ID, box.ID)
	}()
	if len(files) > 0 {
		if ref := s.writeFiles(ctx, rec.ID, box.ID, files); ref != nil {
			return sdksandbox.ExecResult{}, ref
		}
	}
	return s.run(ctx, rec, box.ID, ex, nil)
}

// ---- the sandhold row of the executor table ------------------------------

// sdkBoxExecutor is the sandhold row of the sandboxexec executor table: it
// runs a job in a box on any sandboxremote Client (backend-neutral; SandHold
// is the row composed here). Code is written to the runtime's file in the
// workspace and run with its interpreter; output is capped at the granted
// output_bytes and the run is stopped at the granted wall_ms.
type sdkBoxExecutor struct {
	client sandboxremote.Client
	redact func(string) string
}

// cappedOut collects one stream up to a cap and forwards each chunk.
type cappedOut struct {
	mu        *sync.Mutex
	name      string
	buf       bytes.Buffer
	cap       int64
	total     *int64
	truncated bool
	stream    func(string, []byte)
}

func (c *cappedOut) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	keep := p
	if left := c.cap - *c.total; int64(len(keep)) > left {
		if left < 0 {
			left = 0
		}
		keep, c.truncated = keep[:left], true
	}
	*c.total += int64(len(keep))
	c.buf.Write(keep)
	if c.stream != nil && len(keep) > 0 {
		c.stream(c.name, append([]byte(nil), keep...))
	}
	return len(p), nil
}

// Run implements sandboxexec.Executor.
func (e *sdkBoxExecutor) Run(ctx context.Context, job sandboxexec.Job, _ sandboxexec.Tools) (sandboxexec.Result, error) {
	if job.Box == "" {
		return sandboxexec.Result{}, errors.New("an SDK run needs a box")
	}
	argv := job.Argv
	if len(argv) == 0 {
		rt, ref := sdksandbox.RuntimeFor(job.Runtime)
		if ref != nil {
			return sandboxexec.Result{Outcome: sandboxexec.OutcomeError, Detail: ref.Message}, nil
		}
		p := sdksandbox.Workspace + "/" + rt.File
		code := job.Code
		if err := e.client.WriteFiles(ctx, job.Box, []sandboxremote.UploadFile{{Path: p, Mode: 0o644, Size: int64(len(code)), Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(code)), nil
		}}}); err != nil {
			return sandboxexec.Result{}, errors.New(e.redact(err.Error()))
		}
		argv = append(append([]string(nil), rt.Argv...), p)
	}
	wall := job.Granted[sandboxexec.LimitWallMS]
	if wall <= 0 {
		wall = sdksandbox.DefaultWallMS
	}
	capOut := job.Granted[sandboxexec.LimitOutputBytes]
	if capOut <= 0 {
		capOut = sdksandbox.DefaultOutput
	}
	rctx, cancel := context.WithTimeout(ctx, time.Duration(wall)*time.Millisecond)
	defer cancel()
	var mu sync.Mutex
	var total int64
	stdout := &cappedOut{mu: &mu, name: sdksandbox.EventStdout, cap: capOut, total: &total, stream: job.Stream}
	stderr := &cappedOut{mu: &mu, name: sdksandbox.EventStderr, cap: capOut, total: &total, stream: job.Stream}
	start := time.Now()
	proc, err := e.client.Exec(rctx, job.Box, sandboxremote.ExecSpec{Argv: argv, Cwd: sdksandbox.Workspace, Stderr: stderr})
	if err != nil {
		if rctx.Err() != nil && ctx.Err() == nil {
			return sandboxexec.Result{
				Outcome: sandboxexec.OutcomeTimeout, Detail: fmt.Sprintf("The run was stopped at its %d ms wall-time limit.", wall),
				Used: map[string]int64{sandboxexec.UsageWallMS: time.Since(start).Milliseconds()},
			}, nil
		}
		return sandboxexec.Result{}, errors.New(e.redact(err.Error()))
	}
	defer func() { _ = proc.Close() }()
	_, copyErr := io.Copy(stdout, proc)
	code, waitErr := proc.Wait(rctx)
	res := sandboxexec.Result{
		ExitCode: code, Stdout: stdout.buf.Bytes(), Stderr: stderr.buf.Bytes(),
		StdoutTruncated: stdout.truncated, StderrTruncated: stderr.truncated,
		Used: map[string]int64{sandboxexec.UsageWallMS: time.Since(start).Milliseconds(), sandboxexec.UsageOutputBytes: total},
	}
	switch {
	case rctx.Err() != nil && ctx.Err() == nil:
		_ = proc.Kill(context.WithoutCancel(ctx))
		res.Outcome, res.Detail = sandboxexec.OutcomeTimeout, fmt.Sprintf("The run was stopped at its %d ms wall-time limit.", wall)
	case ctx.Err() != nil:
		_ = proc.Kill(context.WithoutCancel(ctx))
		res.Outcome, res.Detail = sandboxexec.OutcomeKilled, "The caller went away, so the run was stopped."
	case waitErr != nil:
		res.Outcome, res.Detail = sandboxexec.OutcomeError, sentence(e.redact(waitErr.Error()))
	case copyErr != nil:
		res.Outcome, res.Detail = sandboxexec.OutcomeError, sentence(e.redact(copyErr.Error()))
	case code != 0:
		res.Outcome = sandboxexec.OutcomeError
	default:
		res.Outcome = sandboxexec.OutcomeOK
	}
	return res, nil
}

// ---- helpers -------------------------------------------------------------------

// sentence makes a message one plain sentence: trimmed, first letter
// upper-cased, ending with a full stop.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "Something went wrong."
	}
	s = strings.ToUpper(s[:1]) + s[1:]
	if !strings.HasSuffix(s, ".") && !strings.HasSuffix(s, "?") && !strings.HasSuffix(s, "!") {
		s += "."
	}
	return s
}

// asRefusal turns an error from a store change into a refusal.
func asRefusal(err error) *sdksandbox.Refusal {
	var ref *sdksandbox.Refusal
	if errors.As(err, &ref) {
		return ref
	}
	return &sdksandbox.Refusal{Status: 503, Code: sdksandbox.CodeUnavailable, Message: sentence(err.Error())}
}

func sdkContains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
