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
		Ctx: ctx, Facts: w.facts, Run: w.runBoxAssessment, Cleanup: w.cleanup, OfferProfiles: w.offerProfiles, OfferReviewProfile: w.offerReviewProfile,
		StartToken: llmrtStartToken,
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
	key := q.Root + "\x00" + q.RepoURL + "\x00" + q.Subdir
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
	profs, perr := c.ListProfiles(nctx)
	if perr == nil {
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
	// The model review's facts: each provider's key (its name, hosts and whether a
	// box sees a placeholder: the node never sends a value) and its review profile. A
	// node without secrets answers the list with a refusal: every key then reads as
	// absent.
	secrets, _ := c.ListSecrets(nctx)
	f.Review = boxReviewFacts(secrets, profs)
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
		m, merr := boxPlanManifestSub(ctx, q.Root, q.Subdir, w.cfg)
		switch {
		case merr != nil:
			f.ManifestRefused = boxManifestRefusal(merr)
		default:
			f.ManifestCount, f.ManifestBytes, f.ManifestExcluded, f.ScopeKey = m.Count, m.Bytes, len(m.Excluded), m.ScopeKey
		}
	}
	if q.Root != "" && q.RepoURL == "" {
		if dir, err := boxSubRoot(q.Root, q.Subdir); err == nil {
			f.GoModules = boxGoModulesAt(dir)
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
	// The secrets it links, by name: the node's own list of links, else the setup's.
	for _, l := range p.SecretLinks {
		out.Linked = append(out.Linked, l.Name)
	}
	if len(out.Linked) == 0 {
		out.Linked = append(out.Linked, p.Setup.Secrets...)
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

// errBoxSubdirNotFolder is a folder the request names that is not a folder inside the project.
var errBoxSubdirNotFolder = errors.New("terminal_sandbox: that is not a folder inside the project: it must exist and stay under the project's root")

// boxSubRoot resolves a folder inside a project to its real path. It must be an existing
// directory whose real path (symlinks followed) stays under the project's real root.
func boxSubRoot(root, sub string) (string, error) {
	if sub == "" {
		return root, nil
	}
	clean, ok := secassess.BoxCleanSubdir(sub)
	if !ok || clean == "" {
		return "", errBoxSubdirNotFolder
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", errBoxSubdirNotFolder
	}
	abs, err := filepath.EvalSymlinks(filepath.Join(realRoot, filepath.FromSlash(clean)))
	if err != nil {
		return "", errBoxSubdirNotFolder
	}
	if rel, err := filepath.Rel(realRoot, abs); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errBoxSubdirNotFolder
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return "", errBoxSubdirNotFolder
	}
	return abs, nil
}

// boxPlanManifestSub plans the upload of a folder inside a project (sub), as if that folder were
// the project's root: the project's own file listing (a git repository's tracked and
// untracked-not-ignored files, a plain folder's listing) cut to that folder, with the paths
// relative to it and the same exclusions (credential-shaped files, links, .git, size). With
// sub empty it is the whole project. The scope key names the folder, so a confirmation of
// the whole project does not cover a folder and the other way round.
func boxPlanManifestSub(ctx context.Context, root, sub string, cfg config.Config) (sandboxremote.Manifest, error) {
	if sub == "" {
		return boxPlanManifest(ctx, root, cfg)
	}
	real, err := boxSubRoot(root, sub)
	if err != nil {
		return sandboxremote.Manifest{}, err
	}
	home, _ := os.UserHomeDir()
	if h, err := filepath.EvalSymlinks(home); err == nil {
		home = h
	}
	home = filepath.ToSlash(home)
	realRoot, _ := filepath.EvalSymlinks(root)
	cands, repo, lerr := hostedListWorkspace(ctx, realRoot)
	if lerr != nil || !repo {
		// Not a git working tree at its top: the folder is planned as a project of its own.
		return boxPlanManifest(ctx, real, cfg)
	}
	prefix := strings.TrimSuffix(filepath.ToSlash(strings.TrimPrefix(real, realRoot)), "/")
	prefix = strings.TrimPrefix(prefix, "/") + "/"
	var inside []sandboxremote.Candidate
	for _, c := range cands {
		if rest, ok := strings.CutPrefix(c.Path, prefix); ok && rest != "" {
			c.Path = rest
			inside = append(inside, c)
		}
	}
	m, err := sandboxremote.PlanManifest(sandboxremote.ManifestInput{Root: filepath.ToSlash(real), Home: home, Repository: true, Candidates: inside})
	if err != nil {
		return m, fmt.Errorf("terminal_sandbox: %w", err)
	}
	return m, nil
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
	byName := map[string]sandhold.Profile{}
	for _, p := range have {
		exists[p.Name] = true
		byName[p.Name] = p
	}
	extrasOn := w.liveConfig().Security.Assessments.BoxExtraHosts
	iso, _ := sandhold.TierForClass(vocab.ClassHWVM)
	var out []dashapi.BoxProfileResult
	for _, spec := range secassess.BoxProfileOffers() {
		r := dashapi.BoxProfileResult{Name: spec.Name}
		if exists[spec.Name] {
			r.Existed = true
			if extrasOn {
				boxAddExtraHosts(nctx, c, byName[spec.Name], spec, &r)
			}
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

// liveConfig is the config as it is on disk now (a Settings change applies without a
// restart); the daemon's start-time config when it cannot be read.
func (w *boxWire) liveConfig() config.Config {
	if w.configPath == "" {
		return w.cfg
	}
	if _, err := os.Stat(w.configPath); err != nil {
		return w.cfg
	}
	c, err := config.Load(config.LoadOptions{GlobalPath: w.configPath})
	if err != nil {
		return w.cfg
	}
	return c
}

// boxAddExtraHosts adds to a profile that was already there the extra hosts its offer
// names and it lacks (a profile made before the organization's network list allowed
// them). Only the missing extra hosts are added; everything else the person set stays.
// A host the organization's list still refuses is left out and named.
func boxAddExtraHosts(ctx context.Context, c *sandhold.Client, p sandhold.Profile, spec secassess.BoxProfileSpec, r *dashapi.BoxProfileResult) {
	var have []string
	if p.Setup.Network != nil {
		if p.Setup.Network.Open {
			return
		}
		have = p.Setup.Network.Allow
	}
	if len(have) == 0 {
		return // a profile with no network: the person's choice, not widened here
	}
	var missing []string
	for _, h := range spec.Allow {
		if _, extra := secassess.BoxExtraHostOf(h); extra && !boxHostListed(have, h) {
			missing = append(missing, h)
		}
	}
	if len(missing) == 0 {
		return
	}
	save := func(add []string) error {
		setup := p.Setup
		n := *p.Setup.Network
		n.Allow = append(append([]string(nil), have...), add...)
		setup.Network = &n
		_, err := c.SaveProfile(ctx, p.Name, sandhold.ProfileSave{Setup: setup, About: p.About, Shared: p.Shared}, p.ETag)
		return err
	}
	err := save(missing)
	if left := orgRefusedHosts(err); len(left) > 0 {
		r.Left = left
		if kept := boxWithoutHosts(missing, left); len(kept) > 0 {
			if err = save(kept); err == nil {
				r.Added, r.Updated = kept, true
			}
		} else {
			err = nil
		}
	} else if err == nil {
		r.Added, r.Updated = missing, true
	}
	if err != nil {
		r.Problem = "The extra hosts could not be added: " + boxProfileProblem(err)
	}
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

// boxReviewFacts reads each review provider's key and profile from the node's lists.
func boxReviewFacts(secrets []sandhold.Secret, profs []sandhold.Profile) map[string]dashapi.BoxReviewFact {
	byName := map[string]sandhold.Secret{}
	for _, s := range secrets {
		byName[s.Name] = s
	}
	byProfile := map[string]sandhold.Profile{}
	for _, p := range profs {
		byProfile[p.Name] = p
	}
	out := map[string]dashapi.BoxReviewFact{}
	for _, p := range secassess.BoxReviewProviders() {
		if p.Free || p.Secret == "" {
			continue
		}
		var rf dashapi.BoxReviewFact
		if s, ok := byName[p.Secret]; ok {
			rf.SecretExists, rf.SecretBound = true, s.Bound
			rf.SecretHosts = append([]string(nil), s.Hosts...)
		}
		if pr, ok := byProfile[secassess.BoxReviewProfileName(p.ID)]; ok {
			rf.Profile = boxProfileOf(pr)
		}
		out[p.ID] = rf
	}
	return out
}

// offerReviewProfile creates one provider's review profile when it is missing: a
// Vault box profile that links the provider's model key and reaches the provider's
// host only. It links a secret, so it is a person's action (the route is under
// R-165). It makes the profile only when the node's secret of that name is bound to
// the provider's host: a plain secret would put the real key in the box.
func (w *boxWire) offerReviewProfile(ctx context.Context, providerID string) (dashapi.BoxProfileResult, error) {
	p, ok := secassess.BoxReviewProviderByID(providerID)
	spec, hasSpec := secassess.BoxReviewProfileSpec(p)
	if !ok || !hasSpec {
		return dashapi.BoxProfileResult{}, fmt.Errorf("%q is not a provider a review box can call", providerID)
	}
	res := dashapi.BoxProfileResult{Name: spec.Name}
	obs, err := hostedObserverDir()
	if err != nil {
		return res, err
	}
	c, _, err := sandholdConnectedClient(obs)
	if err != nil {
		return res, err
	}
	nctx, cancel := context.WithTimeout(ctx, 2*boxNodeTimeout)
	defer cancel()
	have, err := c.ListProfiles(nctx)
	if err != nil {
		return res, fmt.Errorf("read the node's profiles: %w", err)
	}
	for _, pr := range have {
		if pr.Name == spec.Name {
			res.Existed = true
			return res, nil
		}
	}
	secrets, err := c.ListSecrets(nctx)
	if err != nil {
		return res, fmt.Errorf("read the node's secrets: %w", err)
	}
	var key *sandhold.Secret
	for i := range secrets {
		if secrets[i].Name == p.Secret {
			key = &secrets[i]
		}
	}
	switch {
	case key == nil:
		res.Problem = "The node has no secret named " + p.Secret + ". Add it in the SandHold portal (Secrets) with your " + p.Title + " key, bound to " + p.Host + "."
		return res, nil
	case !key.Bound:
		res.Problem = "The secret " + p.Secret + " is a plain secret: a box that links it would hold the real key. Set it again bound to " + p.Host + "."
		return res, nil
	case !boxHostListed(key.Hosts, p.Host):
		res.Problem = "The secret " + p.Secret + " is bound to " + strings.Join(key.Hosts, ", ") + ", not to " + p.Host + ". Set it again bound to " + p.Host + "."
		return res, nil
	}
	iso, _ := sandhold.TierForClass(vocab.ClassHWVM)
	setup := sandhold.ProfileSetup{
		Isolation: iso, TimeoutSeconds: spec.TimeoutSeconds, Secrets: spec.Secrets,
		Size:    &sandhold.ProfileSize{CPU: spec.CPU, Memory: spec.Memory},
		Network: &sandhold.CreateNetwork{Allow: spec.Allow},
	}
	_, serr := c.SaveProfile(nctx, spec.Name, sandhold.ProfileSave{Setup: setup, About: spec.About}, "")
	switch {
	case serr == nil:
		res.Created = true
	case isProfileExists(serr):
		res.Existed = true
	default:
		res.Problem = boxProfileProblem(serr)
	}
	return res, nil
}

// boxHostListed says host is among hosts (a host name is not case-sensitive).
func boxHostListed(hosts []string, host string) bool {
	for _, h := range hosts {
		if strings.EqualFold(h, host) {
			return true
		}
	}
	return false
}
