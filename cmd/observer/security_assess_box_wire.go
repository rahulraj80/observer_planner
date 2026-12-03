//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
	"github.com/marmutapp/superbased-observer/internal/secassess"
	"github.com/marmutapp/superbased-observer/internal/store"
	"github.com/marmutapp/superbased-observer/internal/workspace"
)

// security_assess_box_wire.go is the cmd wiring of the box assessment (W2): it
// builds the dashapi.Box seam the dashboard's routes use. The seam holds the
// daemon's lifetime context, reads the machine's plain facts for a plan (the
// connection, the two profiles, the plan's memory, the box-minute ledger, the
// upload's size and scope key, each engine's availability), offers the two
// profiles, runs one assessment and deletes what a run left. Nothing here
// dials by itself: the node is reached through the SandHold clients the
// terminals use, with the connection this machine has. With sbo_omit_security
// (or without the SandHold driver) security_assess_box_wire_omit.go stands in.

// boxFactsTTL is how long a plan's facts are reused: a plan is re-read as the
// person types, and the node calls are not free.
const boxFactsTTL = 4 * time.Second

// boxNodeTimeout bounds each read of the node a plan makes.
const boxNodeTimeout = 15 * time.Second

// dashboardBox builds the seam. ctx is the daemon's root context; database
// reads whether the node is managed (an org's rule pack and pins hold then).
func dashboardBox(ctx context.Context, cfg config.Config, configPath string, database *sql.DB) *dashapi.Box {
	w := &boxWire{ctx: ctx, cfg: cfg, configPath: configPath, cache: map[string]boxFactsEntry{}}
	if database != nil {
		w.managed = managedTenancyLookup(store.New(database))
	}
	return &dashapi.Box{
		Ctx: ctx, Facts: w.facts, Run: w.runBoxAssessment, Cleanup: w.cleanup, OfferProfiles: w.offerProfiles, StartToken: llmrtStartToken,
	}
}

type boxFactsEntry struct {
	at    time.Time
	facts dashapi.BoxFacts
}

type boxWire struct {
	ctx        context.Context
	cfg        config.Config
	configPath string
	managed    func() bool

	mu    sync.Mutex
	cache map[string]boxFactsEntry
}

// boxLimitsOf reads the box-minute limits from [terminal.sandbox.hosted].
func (w *boxWire) limits() boxLimits {
	h := w.cfg.Terminal.Sandbox.Hosted
	return boxLimits{Provider: sandboxremote.VendorSandHold, DailyMinutes: h.DailyBoxMinutes, MaxRunMinutes: h.MaxRunMinutes}
}

// facts reads the machine's facts for a plan.
func (w *boxWire) facts(ctx context.Context, q dashapi.BoxQuery) dashapi.BoxFacts {
	key := q.Root + "\x00" + q.RepoURL
	w.mu.Lock()
	if e, ok := w.cache[key]; ok && time.Since(e.at) < boxFactsTTL {
		w.mu.Unlock()
		return e.facts
	}
	w.mu.Unlock()
	f := w.readFacts(ctx, q)
	w.mu.Lock()
	w.cache[key] = boxFactsEntry{at: time.Now(), facts: f}
	if len(w.cache) > 32 {
		for k, e := range w.cache {
			if time.Since(e.at) > time.Minute {
				delete(w.cache, k)
			}
		}
	}
	w.mu.Unlock()
	return f
}

func (w *boxWire) readFacts(ctx context.Context, q dashapi.BoxQuery) dashapi.BoxFacts {
	f := dashapi.BoxFacts{Engines: map[string]dashapi.BoxEngine{}}
	lim := w.limits()
	f.MaxRunMinutes, f.DailyMinutes = lim.MaxRunMinutes, lim.DailyMinutes
	for step, spec := range boxScanEngines {
		f.Engines[step] = spec.avail(w)
	}
	f.Engines[string(secassess.BoxDAST)] = w.nucleiAvail()
	obs, err := hostedObserverDir()
	if err != nil {
		return f
	}
	f.UsedMinutes = hostedLedgerUsed(obs, sandboxremote.VendorSandHold, time.Now(), lim.DailyMinutes)
	c, _, err := sandholdConnectedClient(obs)
	if err != nil {
		return f
	}
	f.Connected, f.Node = true, c.URL
	conn, _ := sandholdLoadConnection(obs)
	if conn != nil {
		for _, o := range conn.Offers {
			if o.Class == vocab.ClassUserspaceKernel {
				f.SealedOffered = true
			}
		}
	}
	nctx, cancel := context.WithTimeout(ctx, boxNodeTimeout)
	defer cancel()
	if profs, perr := c.ListProfiles(nctx); perr == nil {
		for _, p := range profs {
			switch p.Name {
			case secassess.BoxProfileScan:
				f.Scan = boxProfileOf(p)
			case secassess.BoxProfileRun:
				f.Run = boxProfileOf(p)
			case secassess.BoxProfileFetch:
				f.Fetch = boxProfileOf(p)
			}
		}
	}
	plan := (*sandhold.Plan)(nil)
	if conn != nil {
		plan = conn.Plan
	}
	if plan == nil {
		plan, _ = c.Offer(nctx)
	}
	if plan != nil && plan.FreeLimits != nil {
		f.PlanMemoryMiB = boxMemoryMiB(plan.FreeLimits.Memory)
	}
	if q.Root != "" && q.RepoURL == "" {
		m, merr := boxPlanManifest(ctx, q.Root, w.cfg)
		switch {
		case merr != nil:
			f.ManifestRefused = boxManifestRefusal(merr)
		default:
			f.ManifestCount, f.ManifestBytes, f.ManifestExcluded, f.ScopeKey = m.Count, m.Bytes, len(m.Excluded), m.ScopeKey
		}
	}
	f.RemoteCloneAllowed = boxRemoteCloneAllowed(w.cfg)
	if q.RepoURL != "" {
		f.RepoHostListed = boxRepoHostListed(w.cfg, q.RepoURL)
	}
	return f
}

// boxProfileOf is a profile as a plan reads it. The network is the one a box from
// the profile gets, as the node derives it (the profile's own hosts plus its bound
// secrets' hosts); an older node that does not say reads the profile's own list.
func boxProfileOf(p sandhold.Profile) dashapi.BoxProfile {
	out := dashapi.BoxProfile{Exists: true, Network: "none", Secrets: len(p.SecretLinks)}
	if n := len(p.Setup.Secrets); n > out.Secrets {
		out.Secrets = n
	}
	if z := p.Setup.Size; z != nil {
		out.MemoryMiB = boxMemoryMiB(z.Memory)
	}
	var open bool
	var allow []string
	switch {
	case p.Network != nil:
		open, allow = p.Network.Open, p.Network.Allow
	case p.Setup.Network != nil:
		open, allow = p.Setup.Network.Open, p.Setup.Network.Allow
	}
	switch {
	case open:
		out.Network = "open"
	case len(allow) > 0:
		out.Network = "limited"
		out.Hosts = append([]string(nil), allow...)
	}
	return out
}

// boxMemoryMiB reads a Kubernetes-style quantity ("2Gi", "2048Mi", "2G") as MiB;
// 0 when it is empty or not understood.
func boxMemoryMiB(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	mult := map[string]float64{"Ki": 1.0 / 1024, "Mi": 1, "Gi": 1024, "Ti": 1 << 20, "K": 1000.0 / (1 << 20), "M": 1e6 / (1 << 20), "G": 1e9 / (1 << 20)}
	for _, suf := range []string{"Ki", "Mi", "Gi", "Ti", "K", "M", "G"} {
		if strings.HasSuffix(s, suf) {
			n, err := strconv.ParseFloat(strings.TrimSuffix(s, suf), 64)
			if err != nil || n < 0 {
				return 0
			}
			return int(n * mult[suf])
		}
	}
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n < 0 {
		return 0
	}
	return int(n / (1 << 20))
}

// boxManifestRefusal is a sentence for an upload the rules refused.
func boxManifestRefusal(err error) string {
	msg := strings.TrimPrefix(err.Error(), "terminal_sandbox: ")
	msg = sandhold.PlainLine(msg)
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return "The upload rules refused this folder: " + msg
}

// boxPlanManifest plans the upload of a project's folder the way a hosted run
// does (a git repository's own listing, a plain folder's listing), the home and
// root rules and the credential-shaped, link and size exclusions included.
func boxPlanManifest(ctx context.Context, root string, cfg config.Config) (sandboxremote.Manifest, error) {
	home, _ := os.UserHomeDir()
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	home = filepath.ToSlash(home)
	l := hostedUploadListing{NonGit: true, Ignore: append([]string(nil), cfg.Terminal.Sandbox.Hosted.UploadIgnore...)}
	return hostedPlanUpload(ctx, root, home, l)
}

// cleanup deletes any box a run's records name.
func (w *boxWire) cleanup(ctx context.Context, runID string) error {
	obs, err := hostedObserverDir()
	if err != nil {
		return err
	}
	return boxCleanup(ctx, obs, runID)
}

// offerProfiles creates the scan and run profiles that do not exist on the node.
func (w *boxWire) offerProfiles(ctx context.Context) ([]dashapi.BoxProfileResult, error) {
	obs, err := hostedObserverDir()
	if err != nil {
		return nil, err
	}
	c, _, err := sandholdConnectedClient(obs)
	if err != nil {
		return nil, err
	}
	nctx, cancel := context.WithTimeout(ctx, 2*boxNodeTimeout)
	defer cancel()
	have, err := c.ListProfiles(nctx)
	if err != nil {
		return nil, fmt.Errorf("read the node's profiles: %w", err)
	}
	exists := map[string]bool{}
	for _, p := range have {
		exists[p.Name] = true
	}
	iso, _ := sandhold.TierForClass(vocab.ClassHWVM)
	var out []dashapi.BoxProfileResult
	for _, spec := range secassess.BoxProfileOffers() {
		r := dashapi.BoxProfileResult{Name: spec.Name}
		if exists[spec.Name] {
			r.Existed = true
			out = append(out, r)
			continue
		}
		save := func(allow []string) error {
			setup := sandhold.ProfileSetup{
				Isolation: iso, TimeoutSeconds: spec.TimeoutSeconds, Packages: spec.Packages,
				Size: &sandhold.ProfileSize{CPU: spec.CPU, Memory: spec.Memory},
			}
			if len(allow) > 0 {
				setup.Network = &sandhold.CreateNetwork{Allow: allow}
			}
			_, err := c.SaveProfile(nctx, spec.Name, sandhold.ProfileSave{Setup: setup, About: spec.About}, "")
			return err
		}
		serr := save(spec.Allow)
		// An organization's network list is the node operator's: a host it does not
		// allow is left out of the profile (once, with the hosts named), so the box
		// reaches what the organization allows and the plan shows exactly that.
		if left := orgRefusedHosts(serr); len(left) > 0 && len(spec.Allow) > 0 {
			if kept := boxWithoutHosts(spec.Allow, left); len(kept) > 0 {
				if serr = save(kept); serr == nil {
					r.Left = left
				}
			}
		}
		switch {
		case serr == nil:
			r.Created = true
		case isProfileExists(serr):
			r.Existed = true
		default:
			r.Problem = boxProfileProblem(serr)
		}
		out = append(out, r)
	}
	return out, nil
}

// orgRefusedHosts reads the hosts a node refused for the organization's network
// list ("network targets not allowed for this organisation: a, b"); nil for any
// other refusal, including the platform's own floor, which nobody can allow.
func orgRefusedHosts(err error) []string {
	var ae *sandhold.APIError
	if err == nil || !errors.As(err, &ae) || ae.Status < 400 || ae.Status >= 500 {
		return nil
	}
	const marker = "network targets not allowed for this organisation:"
	i := strings.Index(ae.Msg, marker)
	if i < 0 {
		return nil
	}
	rest := ae.Msg[i+len(marker):]
	if j := strings.Index(rest, " ("); j >= 0 {
		rest = rest[:j]
	}
	var out []string
	for _, h := range strings.Split(rest, ",") {
		if h = strings.TrimSpace(h); h != "" && len(h) <= 253 && strings.Trim(h, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-*") == "" {
			out = append(out, h)
		}
	}
	return out
}

// boxWithoutHosts is the list without the named hosts.
func boxWithoutHosts(list, drop []string) []string {
	skip := map[string]bool{}
	for _, h := range drop {
		skip[strings.ToLower(h)] = true
	}
	var out []string
	for _, h := range list {
		if !skip[strings.ToLower(h)] {
			out = append(out, h)
		}
	}
	return out
}

func isProfileExists(err error) bool { return errors.Is(err, sandhold.ErrProfileExists) }

// boxProfileProblem says in a sentence why a profile could not be made. The node's
// own words stand; a plan refusal is named as one, since only the person can fix
// it in the node's portal.
func boxProfileProblem(err error) string {
	if ae, ok := sandhold.PlanRefusal(err); ok {
		return "The node refused: your SandHold account needs attention (" + sandhold.PlainLine(ae.Error()) + ")."
	}
	msg := sandhold.PlainLine(err.Error())
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// boxRemoteCloneAllowed says a repository may be the source of a run: the SandHold
// row offers remote_clone and this machine's sandbox settings allow a clone into a
// box ([terminal.sandbox].allow_remote_clone, the same switch a terminal's
// clone-remote source takes).
func boxRemoteCloneAllowed(cfg config.Config) bool {
	v, err := hostedVendorArg(sandboxremote.VendorSandHold)
	if err != nil {
		return false
	}
	offers := false
	for _, m := range hostedRowModes(v) {
		if m == workspace.DeliveryRemoteClone {
			offers = true
		}
	}
	return offers && cfg.Terminal.Sandbox.AllowRemoteClone
}

// boxRepoHostListed says the plan's repository is on a git host the settings list
// ([terminal.sandbox].remote_allowed_hosts; the empty list allows none: a box on
// a provider's machines clones only from hosts a person named) and the address is
// a public https one with no credential in it.
func boxRepoHostListed(cfg config.Config, url string) bool {
	v, err := hostedVendorArg(sandboxremote.VendorSandHold)
	if err != nil {
		return false
	}
	return workspace.ValidateBoxCloneURL(url, cfg.Terminal.Sandbox.RemoteAllowedHosts, hostedBoxCloneHTTPSOnly(v)) == nil
}

// boxCleanupFor is the restart pass's cleanup: it deletes the boxes a run's
// records name.
func boxCleanupFor() func(ctx context.Context, runID string) error {
	return func(ctx context.Context, runID string) error {
		obs, err := hostedObserverDir()
		if err != nil {
			return err
		}
		return boxCleanup(ctx, obs, runID)
	}
}
