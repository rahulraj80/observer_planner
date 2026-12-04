//go:build !sbo_omit_security

package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/costtext"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/intelligence/cost"
	"github.com/marmutapp/superbased-observer/internal/policy"
	"github.com/marmutapp/superbased-observer/internal/scrub"
	"github.com/marmutapp/superbased-observer/internal/secassess"
	"github.com/marmutapp/superbased-observer/internal/secassesssvc"
	"github.com/marmutapp/superbased-observer/internal/store"
)

// security_assess_box.go is the box assessment's part of the Security
// assessments routes (W2 of the sandbox build). The kind is Observer-run, like the
// LLM red team: no agent, no terminal, no model key. It adds one route (the
// people-only offer of the two profiles) and dispatches the rest at one line in
// each existing handler:
//
//	GET  .../plan      the plan block "box" (steps, engines, profiles, the upload's
//	                   size, the memory and minute limits, the rules B1 to B13)
//	POST .../launch    the launch body's "box" member starts the job (held and
//	                   asked for an agent: R-168)
//	POST .../stop      cancels the job (the registry's Stop)
//	POST .../delete-data  removes the result files and the side data
//	POST .../box-profiles  creates the scan, run and fetch profiles that are missing;
//	                   with {"review": "<provider>"} it creates that provider's review
//	                   profile (it links the model key, bound to the provider's host)
//	                   (a person's action only: R-165)
//
// Everything that touches a box or an engine is behind the dashapi.Box seam; this
// file does no network I/O and imports nothing that dials.

// The refusal codes this file adds (the rules' codes come from secassess.BoxEligible).
const (
	codeBoxUnavailable = "box_unavailable"
	codeBoxBadRequest  = "box_bad_request"
)

// boxSeam returns the seam, nil when this dashboard has none.
func (s *Server) boxSeam() *dashapi.Box {
	b := s.opts.Box
	if b == nil || b.Facts == nil || b.Run == nil {
		return nil
	}
	return b
}

const boxUnavailableWords = "This dashboard cannot run a box assessment: the box runner is not part of this process (a build without the SandHold driver, or a dashboard started without the daemon). Start the daemon with observer start and open the dashboard it serves."

// ---- facts ----

// boxFactsOf turns the seam's plain facts into the pure core's.
func boxFactsOf(root string, req secassess.BoxRequest, f dashapi.BoxFacts, running bool) secassess.BoxFacts {
	out := secassess.BoxFacts{
		Connected: f.Connected, Node: f.Node, ProjectOnDisk: securityFixOnDisk(root), RunInProgress: running,
		Engines:       map[secassess.BoxStep]secassess.BoxEngineFact{},
		Review:        map[string]secassess.BoxReviewFact{},
		Scan:          secassess.BoxProfileFact{Exists: f.Scan.Exists, MemoryMiB: f.Scan.MemoryMiB, Network: f.Scan.Network, Hosts: f.Scan.Hosts, Secrets: f.Scan.Secrets},
		Run:           secassess.BoxProfileFact{Exists: f.Run.Exists, MemoryMiB: f.Run.MemoryMiB, Network: f.Run.Network, Hosts: f.Run.Hosts, Secrets: f.Run.Secrets},
		Fetch:         secassess.BoxProfileFact{Exists: f.Fetch.Exists, MemoryMiB: f.Fetch.MemoryMiB, Network: f.Fetch.Network, Hosts: f.Fetch.Hosts, Secrets: f.Fetch.Secrets},
		SealedOffered: f.SealedOffered, PlanMemoryMiB: f.PlanMemoryMiB, MaxRunMinutes: f.MaxRunMinutes, DailyMinutes: f.DailyMinutes,
		UsedMinutes: f.UsedMinutes, ManifestCount: f.ManifestCount, ManifestBytes: f.ManifestBytes, ManifestExcl: f.ManifestExcluded,
		ManifestRefused: f.ManifestRefused, ScopeKey: f.ScopeKey, RemoteCloneAllowed: f.RemoteCloneAllowed, RepoHostListed: f.RepoHostListed,
		GoModules: f.GoModules,
	}
	for id, e := range f.Engines {
		out.Engines[secassess.BoxStep(id)] = secassess.BoxEngineFact{Available: e.Available, Code: e.Code, Reason: e.Reason}
	}
	for id, rf := range f.Review {
		out.Review[id] = secassess.BoxReviewFact{
			SecretExists: rf.SecretExists, SecretBound: rf.SecretBound, SecretHosts: rf.SecretHosts, Linked: rf.Profile.Linked,
			Profile: secassess.BoxProfileFact{Exists: rf.Profile.Exists, MemoryMiB: rf.Profile.MemoryMiB, Network: rf.Profile.Network, Hosts: rf.Profile.Hosts, Secrets: rf.Profile.Secrets},
		}
	}
	return out
}

// boxFacts reads the machine's facts through the seam with whether a job is going.
func (s *Server) boxFacts(ctx context.Context, root string, req secassess.BoxRequest) (secassess.BoxFacts, dashapi.BoxFacts, bool) {
	seam := s.boxSeam()
	if seam == nil {
		return secassess.BoxFacts{}, dashapi.BoxFacts{}, false
	}
	raw := seam.Facts(ctx, dashapi.BoxQuery{Root: root, RepoURL: req.RepoURL, Subdir: req.Subdir})
	_, running := s.llmrtLiveDeps().LiveRun()
	f := boxFactsOf(root, req, raw, running)
	// The setting is read as it is on disk now, so a change in Settings holds for the
	// next plan without a restart.
	f.ExtraHostsOff = !s.securityAssessConfig().Security.Assessments.BoxExtraHosts
	return f, raw, true
}

// ---- the plan ----

type securityAssessBoxStepJS struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Engine   string `json:"engine,omitempty"`
	Where    string `json:"where"`
	Trust    string `json:"trust"`
	Words    string `json:"words"`
	Selected bool   `json:"selected"`
	// Runs says the step will run as planned; Skip and SkipWhy say why a selected
	// step will not (it is reported as not run, never as clean).
	Runs      bool   `json:"runs"`
	Skip      string `json:"skip,omitempty"`
	SkipWhy   string `json:"skip_why,omitempty"`
	Available bool   `json:"available"`
	Phase     int    `json:"phase"`
}

type securityAssessBoxProfileJS struct {
	Name      string `json:"name"`
	Exists    bool   `json:"exists"`
	Network   string `json:"network,omitempty"`
	MemoryMiB int    `json:"memory_mib,omitempty"`
	// Hosts are the hosts a box from the profile reaches (its derived network).
	Hosts []string `json:"hosts,omitempty"`
	Words string   `json:"words"`
}

// securityAssessBoxPlanJS is the plan's "box" block.
type securityAssessBoxPlanJS struct {
	// Available says this dashboard has the seam a run needs; Connected says this
	// machine is connected to a SandHold node.
	Available bool   `json:"available"`
	Connected bool   `json:"connected"`
	Node      string `json:"node,omitempty"`
	// Request echoes the plan's query (the confirmation is the scope key below).
	Request secassess.BoxRequest       `json:"request"`
	Steps   []securityAssessBoxStepJS  `json:"steps"`
	Scan    securityAssessBoxProfileJS `json:"scan"`
	Run     securityAssessBoxProfileJS `json:"run"`
	Fetch   securityAssessBoxProfileJS `json:"fetch"`
	// CanOfferProfiles says a profile is missing and this machine could create it
	// (the offer is a person's action).
	CanOfferProfiles bool `json:"can_offer_profiles"`
	SealedOffered    bool `json:"sealed_offered"`
	// Upload is the folder's size as the upload rules read it; ScopeKey names it.
	Upload   securityAssessBoxUploadJS `json:"upload"`
	ScopeKey string                    `json:"scope_key,omitempty"`
	// PlanMemoryMiB is the memory the account's plan allows a sandbox; Minutes the
	// box minutes the run may use, with today's cap and use.
	PlanMemoryMiB int `json:"plan_memory_mib,omitempty"`
	Minutes       int `json:"minutes"`
	DailyMinutes  int `json:"daily_minutes"`
	UsedMinutes   int `json:"used_minutes"`
	// ScanBox, RunBox and FetchBox say which boxes the run creates.
	ScanBox  bool `json:"scan_box"`
	RunBox   bool `json:"run_box"`
	FetchBox bool `json:"fetch_box"`
	// Tier names the isolation the boxes ask for ("Vault" or "Sealed").
	Tier string `json:"tier"`
	// ReviewBox says the run creates the review box; Review is the model review's
	// block (always present, so the dialog can offer the choice).
	ReviewBox bool                      `json:"review_box"`
	Review    securityAssessBoxReviewJS `json:"review"`
	// Measures are the plain sentences about what the run measures and does not.
	Measures []string `json:"measures"`
	// ExtraHosts are the hosts beyond the strict lists this run's boxes may reach and
	// why, or that they are off (secassess/box_hosts.go).
	ExtraHosts secassess.BoxHostsGate `json:"extra_hosts"`
	// RemoteCloneAllowed says the node's row lets a box clone a repository.
	RemoteCloneAllowed bool `json:"remote_clone_allowed"`
}

// securityAssessBoxProviderJS is one review provider as the picker shows it: where
// its key stands on the node and what to do about it, never a key.
type securityAssessBoxProviderJS struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Host   string `json:"host"`
	Secret string `json:"secret,omitempty"`
	// Free marks a provider whose models need no key and that a box cannot call.
	Free   bool                       `json:"free,omitempty"`
	Models []securityAssessBoxModelJS `json:"models"`
	// Key is "ready" (the secret exists, bound to the host), "missing", "plain",
	// "wrong_host" or "unsupported"; KeyWords says it in a sentence.
	Key      string `json:"key"`
	KeyWords string `json:"key_words"`
	// Profile is the provider's review profile on the node; CanOfferProfile says the
	// key is ready and the profile is missing, so the person can have it made.
	Profile         securityAssessBoxProfileJS `json:"profile"`
	CanOfferProfile bool                       `json:"can_offer_profile"`
}

type securityAssessBoxModelJS struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// securityAssessBoxReviewJS is the plan's review block: the choice as read, what
// the review would cost and send, and the providers the person may pick.
type securityAssessBoxReviewJS struct {
	// Model echoes the request's choice ("provider:model"); Provider, Host and
	// ModelID are its parts when it names a known provider.
	Model    string `json:"model,omitempty"`
	Provider string `json:"provider,omitempty"`
	Host     string `json:"host,omitempty"`
	ModelID  string `json:"model_id,omitempty"`
	// Words says what the review sends and where; CostWords what it costs, as it is:
	// paid for a keyed model (with a figure only when the price table knows the model),
	// free for a model the provider answers at no charge.
	Words     string `json:"words"`
	CostWords string `json:"cost_words,omitempty"`
	Paid      bool   `json:"paid,omitempty"`
	Free      bool   `json:"free,omitempty"`
	// Priced says the price table knows the model; MaxUSD is then the most the plan
	// expects it to cost.
	Priced    bool                          `json:"priced,omitempty"`
	MaxUSD    float64                       `json:"max_usd,omitempty"`
	Providers []securityAssessBoxProviderJS `json:"providers"`
	Limits    []string                      `json:"limits"`
}

type securityAssessBoxUploadJS struct {
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
	Excluded int    `json:"excluded"`
	Refused  string `json:"refused,omitempty"`
}

// securityAssessBoxRequestFromQuery reads the plan's query.
func securityAssessBoxRequestFromQuery(q url.Values) secassess.BoxRequest {
	flag := func(k string) bool {
		switch strings.ToLower(strings.TrimSpace(q.Get(k))) {
		case "1", "true", "on", "yes":
			return true
		}
		return false
	}
	port, _ := strconv.Atoi(strings.TrimSpace(q.Get("app_port")))
	var steps []string
	for _, p := range strings.Split(q.Get("steps"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			steps = append(steps, p)
		}
	}
	return secassess.BoxRequest{
		Steps: steps, Sealed: flag("sealed"), TestCommand: strings.TrimSpace(q.Get("test_command")), AppStart: strings.TrimSpace(q.Get("app_start")),
		AppPort: port, AppPath: strings.TrimSpace(q.Get("app_path")), RunConfirm: flag("run_confirm"), DASTAccept: flag("dast_accept"),
		RepoURL: strings.TrimSpace(q.Get("repo_url")), Commit: strings.TrimSpace(q.Get("commit")),
		ReviewModel: strings.TrimSpace(q.Get("review_model")), ReviewConfirm: flag("review_confirm"), Subdir: strings.TrimSpace(q.Get("subdir")),
		NoExtraHosts: flag("no_extra_hosts"),
	}
}

func boxTierWords(sealed bool) string {
	if sealed {
		return "Sealed"
	}
	return "Vault"
}

func boxProfileView(name string, p secassess.BoxProfileFact) securityAssessBoxProfileJS {
	words := "Not on the node yet."
	if p.Exists {
		words = "On the node"
		if p.Network != "" {
			words += ", network " + p.Network
		}
		if p.MemoryMiB > 0 {
			words += ", " + strconv.Itoa(p.MemoryMiB/1024) + " GiB memory"
		}
		words += "."
	}
	return securityAssessBoxProfileJS{Name: name, Exists: p.Exists, Network: p.Network, MemoryMiB: p.MemoryMiB, Hosts: p.Hosts, Words: words}
}

// securityAssessBoxPlan answers the plan of the box kind: the verdict of the rules
// B1 to B13 with its sentence, and everything the dialog shows. It writes the
// response itself.
func (s *Server) securityAssessBoxPlan(w http.ResponseWriter, r *http.Request, out *securityAssessPlanJS, root string) {
	req := securityAssessBoxRequestFromQuery(r.URL.Query())
	block := &securityAssessBoxPlanJS{Steps: []securityAssessBoxStepJS{}, Request: req, Tier: boxTierWords(req.Sealed), Measures: boxMeasures()}
	out.Box = block
	facts, _, ok := s.boxFacts(r.Context(), root, req)
	if !ok {
		out.OK, out.Code, out.Reason = false, codeBoxUnavailable, boxUnavailableWords
		block.Review = securityAssessBoxReviewJS{Providers: []securityAssessBoxProviderJS{}, Limits: append([]string(nil), secassess.BoxReviewLimits...)}
		for _, row := range secassess.BoxSteps() {
			block.Steps = append(block.Steps, securityAssessBoxStepJS{ID: string(row.ID), Title: row.Title, Engine: row.Engine, Where: string(row.Where), Trust: string(row.Trust), Words: row.Words, Phase: row.Phase})
		}
		writeJSON(w, out)
		return
	}
	block.Available, block.Connected, block.Node = true, facts.Connected, facts.Node
	block.Scan, block.Run = boxProfileView(secassess.BoxProfileScan, facts.Scan), boxProfileView(secassess.BoxProfileRun, facts.Run)
	block.Fetch = boxProfileView(secassess.BoxProfileFetch, facts.Fetch)
	block.Review = s.boxReviewBlock(req, facts, s.boxShowUSD(r.Context()))
	block.CanOfferProfiles = facts.Connected && s.opts.Box.OfferProfiles != nil && (!facts.Scan.Exists || !facts.Run.Exists || !facts.Fetch.Exists || (!facts.ExtraHostsOff && boxProfilesLackExtraHosts(facts)))
	block.SealedOffered, block.PlanMemoryMiB, block.DailyMinutes, block.UsedMinutes = facts.SealedOffered, facts.PlanMemoryMiB, facts.DailyMinutes, facts.UsedMinutes
	block.Upload = securityAssessBoxUploadJS{Files: facts.ManifestCount, Bytes: facts.ManifestBytes, Excluded: facts.ManifestExcl, Refused: facts.ManifestRefused}
	block.ScopeKey, block.RemoteCloneAllowed = facts.ScopeKey, facts.RemoteCloneAllowed
	// The plan is judged as a launch would be except for the ticks and the scope
	// key, which the dialog shows beside the button: a plan that is otherwise
	// good reads OK, and the launch adds B12 and B13.
	gate := secassess.BoxEligible(facts, req, false)
	out.OK, out.Rule, out.Code, out.Reason = gate.OK, gate.Rule, gate.Code, gate.Reason
	chosen := map[string]bool{}
	for _, id := range gate.Request.Steps {
		chosen[id] = true
	}
	skipped := map[secassess.BoxStep]secassess.BoxSkip{}
	for _, sk := range gate.Skipped {
		skipped[sk.Step] = sk
	}
	will := map[secassess.BoxStep]bool{}
	for _, st := range gate.Run {
		will[st] = true
	}
	for _, row := range secassess.BoxSteps() {
		e, has := facts.Engines[row.ID]
		sj := securityAssessBoxStepJS{
			ID: string(row.ID), Title: row.Title, Engine: row.Engine, Where: string(row.Where), Trust: string(row.Trust), Words: row.Words,
			Selected: chosen[string(row.ID)], Runs: gate.OK && will[row.ID], Available: row.Engine == "" || (has && e.Available), Phase: row.Phase,
		}
		if sk, ok := skipped[row.ID]; ok {
			sj.Skip, sj.SkipWhy = sk.Code, sk.Reason
		} else if row.Engine != "" && !sj.Available && e.Reason != "" {
			sj.SkipWhy = e.Reason
		}
		block.Steps = append(block.Steps, sj)
	}
	block.ExtraHosts = gate.Hosts
	if block.ExtraHosts.Allowed == nil {
		// A refused plan has not judged its boxes: it says whether the hosts are on.
		block.ExtraHosts = secassess.BoxHostsGate{On: !req.NoExtraHosts && !facts.ExtraHostsOff, OffBySetting: facts.ExtraHostsOff, Allowed: []secassess.BoxExtraHost{}}
	}
	if gate.OK {
		block.ScanBox, block.RunBox, block.FetchBox, block.ReviewBox, block.Minutes = gate.ScanBox, gate.RunBox, gate.FetchBox, gate.ReviewBox, gate.Minutes
		block.Request = gate.Request
	}
	writeJSON(w, out)
}

// boxProfilesLackExtraHosts says an assessment profile on the node lacks an extra
// host its offer names (made before the organization's network list allowed it):
// Create profiles then adds it.
func boxProfilesLackExtraHosts(f secassess.BoxFacts) bool {
	for _, spec := range secassess.BoxProfileOffers() {
		var p secassess.BoxProfileFact
		switch spec.Name {
		case secassess.BoxProfileRun:
			p = f.Run
		case secassess.BoxProfileFetch:
			p = f.Fetch
		default:
			continue
		}
		if !p.Exists || p.Network != "limited" {
			continue
		}
		for _, h := range spec.Allow {
			if _, extra := secassess.BoxExtraHostOf(h); extra && !boxHostListed(p.Hosts, h) {
				return true
			}
		}
	}
	return false
}

// boxMeasures is the kind's honest limits, in words.
func boxMeasures() []string {
	out := append([]string(nil), secassess.BoxScanLimits...)
	out = append(out, secassess.BoxObservedLimits...)
	return append(out, secassess.BoxReviewLimits...)
}

// boxShowUSD says whether the developer's cost display shows dollars (T-204): the
// review's cost sentences and its dollar ceiling carry a dollar figure only then. A
// display this node cannot establish is token usage, never dollars.
func (s *Server) boxShowUSD(ctx context.Context) bool {
	return !costtext.Tokens(s.statuslineCostDisplay(ctx))
}

// boxReviewBlock builds the plan's review block from the request and the node's
// facts; usd says dollars may be shown.
func (s *Server) boxReviewBlock(req secassess.BoxRequest, facts secassess.BoxFacts, usd bool) securityAssessBoxReviewJS {
	js := securityAssessBoxReviewJS{Model: req.ReviewModel, Providers: []securityAssessBoxProviderJS{}, Limits: append([]string(nil), secassess.BoxReviewLimits...)}
	for _, p := range secassess.BoxReviewProviders() {
		pj := securityAssessBoxProviderJS{ID: p.ID, Title: p.Title, Host: p.Host, Secret: p.Secret, Free: p.Free, Models: []securityAssessBoxModelJS{}, Key: "ready"}
		for _, m := range p.Models {
			pj.Models = append(pj.Models, securityAssessBoxModelJS{ID: m.ID, Label: m.Label})
		}
		rf := facts.Review[p.ID]
		switch {
		case p.Free:
			pj.Key, pj.KeyWords = "unsupported", "These models answer only the client the provider ships, and a request made from a box is refused, so a review box cannot call them."
		case !rf.SecretExists:
			pj.Key, pj.KeyWords = "missing", "The node has no secret named "+p.Secret+". Add it in the SandHold portal (Secrets) with your key, bound to "+p.Host+"."
		case !rf.SecretBound:
			pj.Key, pj.KeyWords = "plain", "The secret "+p.Secret+" is a plain secret: a box would hold the real key. Set it again bound to "+p.Host+"."
		case !boxHostListed(rf.SecretHosts, p.Host):
			pj.Key, pj.KeyWords = "wrong_host", "The secret "+p.Secret+" is bound to "+strings.Join(rf.SecretHosts, ", ")+", not to "+p.Host+"."
		default:
			pj.KeyWords = "The key " + p.Secret + " is bound to " + p.Host + ": the box sees a placeholder and the node puts the real key in for requests to that host only."
		}
		if !p.Free {
			pj.Profile = boxProfileView(secassess.BoxReviewProfileName(p.ID), rf.Profile)
			pj.CanOfferProfile = pj.Key == "ready" && !rf.Profile.Exists
		}
		js.Providers = append(js.Providers, pj)
	}
	choice, code := secassess.BoxParseReviewModel(req.ReviewModel)
	if code != "" {
		return js
	}
	js.Provider, js.Host, js.ModelID = choice.Provider.ID, choice.Provider.Host, choice.Model
	js.Free, js.Paid = choice.Free(), !choice.Free()
	in, out, priced := s.boxModelPrice(choice.Model)
	js.Priced = priced
	bytes := min(facts.ManifestBytes, int64(secassess.BoxReviewMaxBytes))
	js.CostWords = secassess.BoxReviewPlanCost(choice, bytes, priced, in, out, usd)
	if usd && priced && !choice.Free() {
		js.MaxUSD = float64(bytes/3+800)/1e6*in + float64(secassess.BoxReviewMaxReplyTokens)/1e6*out
	}
	js.Words = "Up to " + strconv.Itoa(secassess.BoxReviewMaxFiles) + " files, at most " + strconv.Itoa(secassess.BoxReviewMaxBytes>>10) + " KiB of text, go to " + choice.Provider.Host +
		" from a separate review box, after files the secrets detectors flag are held back and secret-shaped values are replaced."
	return js
}

// boxModelPrice reads a model's list price (dollars per million input and output
// tokens) from the machine's price table; priced is false for a model it does not
// know, and no price is then made up.
func (s *Server) boxModelPrice(model string) (in, out float64, priced bool) {
	if s.opts.CostEngine == nil {
		return 0, 0, false
	}
	p, ok := s.opts.CostEngine.Lookup(model)
	if !ok {
		return 0, 0, false
	}
	return p.Input, p.Output, true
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

// ---- the launch ----

// boxLaunchCheck is what a launch has worked out before anything starts.
type boxLaunchCheck struct {
	ref   store.SecProjectRef
	facts secassess.BoxFacts
	raw   dashapi.BoxFacts
	gate  secassess.BoxGate
}

// securityAssessBoxCheck runs the launch's checks, in order: the run id, the box
// member, a run already recorded, the project, the machine's facts, the rules B1
// to B13, and last whether the run history can take a new run. It writes nothing.
// A refusal comes back as the function that answers it, so the launch and the
// hold of an agent's launch answer a refused launch the same way.
func (s *Server) securityAssessBoxCheck(ctx context.Context, body securityAssessLaunchRequest) (boxLaunchCheck, func(w http.ResponseWriter)) {
	refused := func(f func(w http.ResponseWriter)) (boxLaunchCheck, func(w http.ResponseWriter)) {
		return boxLaunchCheck{}, f
	}
	if !secassess.ValidRunID(body.RunID) {
		return refused(func(w http.ResponseWriter) { http.Error(w, "bad run id: read the plan again", http.StatusBadRequest) })
	}
	if body.Box == nil {
		return refused(func(w http.ResponseWriter) {
			writeSecurityAssessRefusal(w, http.StatusBadRequest, "", codeBoxBadRequest, "The launch names no steps: fill in the plan and read it again.")
		})
	}
	runs := secassesssvc.Shared(secassesssvc.Path(s.opts.DBPath))
	if _, recorded := runs.Get(body.RunID); recorded {
		return refused(func(w http.ResponseWriter) {
			http.Error(w, "that run was already started: read the plan again", http.StatusConflict)
		})
	}
	index, err := securityProjectIndex(ctx, store.New(s.db()))
	if err != nil {
		return refused(func(w http.ResponseWriter) { writeErrStatus(w, err, http.StatusInternalServerError) })
	}
	ref, known := index[body.ProjectRootHash]
	if !known {
		return refused(func(w http.ResponseWriter) { http.Error(w, "unknown project", http.StatusNotFound) })
	}
	facts, raw, ok := s.boxFacts(ctx, ref.Root, *body.Box)
	if !ok {
		return refused(func(w http.ResponseWriter) {
			writeSecurityAssessRefusal(w, http.StatusServiceUnavailable, "", codeBoxUnavailable, boxUnavailableWords)
		})
	}
	gate := secassess.BoxEligible(facts, *body.Box, true)
	if !gate.OK {
		return refused(func(w http.ResponseWriter) {
			writeSecurityAssessRefusal(w, http.StatusConflict, gate.Rule, gate.Code, gate.Reason)
		})
	}
	if err := runs.CanRecord(); err != nil {
		if _, _, known := securityAssessRecordErrWords(err); known {
			return refused(func(w http.ResponseWriter) { s.writeSecurityAssessRecordErr(w, err) })
		}
	}
	return boxLaunchCheck{ref: ref, facts: facts, raw: raw, gate: gate}, nil
}

// securityAssessBoxLaunch starts one run: the rules, a record, the run folder,
// then the job on its own goroutine. No terminal is opened, no approval is created.
func (s *Server) securityAssessBoxLaunch(w http.ResponseWriter, r *http.Request, k secassess.Kind, body securityAssessLaunchRequest) {
	ctx := r.Context()
	chk, refuse := s.securityAssessBoxCheck(ctx, body)
	if refuse != nil {
		refuse(w)
		return
	}
	ref, gate := chk.ref, chk.gate
	relax := s.securityAssessRelaxFacts(ctx, k.ID, ref.Root, SandboxAvailability{})
	reported, _ := secassess.ReportRoute(secassess.ReportInput{Tenancy: relax.Tenancy, ReportToOrg: relax.Policy.ReportToOrg})
	cfg := s.securityAssessConfig()
	scanProfile, runProfile, reviewProfile := "", "", ""
	if gate.ReviewBox {
		reviewProfile = gate.Review.Profile
	}
	if gate.ScanBox {
		scanProfile = secassess.BoxProfileScan
	}
	if gate.RunBox {
		runProfile = secassess.BoxProfileRun
	}
	run, err := secassesssvc.StartBox(s.llmrtJobContext(), secassesssvc.BoxLaunch{
		RunID: body.RunID, ProjectRoot: ref.Root, ProjectRootHash: body.ProjectRootHash, ProjectName: securityProjectName(ref),
		Request: gate.Request, Steps: gate.Run, Skipped: gate.Skipped, ScanProfile: scanProfile, RunProfile: runProfile, ReviewProfile: reviewProfile, ShowUSD: s.boxShowUSD(r.Context()),
		Reported: reported, Tenancy: string(relax.Tenancy), Now: time.Now(),
	}, s.boxDeps(cfg, reported))
	switch {
	case err == nil:
	case isRunnerBusy(err):
		writeSecurityAssessRefusal(w, http.StatusConflict, "B5", secassess.BoxRefusalRunInProgress, "An Observer-run assessment is already going on this node. Wait for it to end, or stop it, then start another.")
		return
	default:
		if s.writeSecurityAssessRecordErr(w, err) {
			return
		}
		writeErrStatus(w, err, http.StatusInternalServerError)
		return
	}
	s.securityAssessAudit(ctx, reported, "launch", body.ProjectRootHash, "", securityAssessBoxLaunchDetail(run))
	writeJSON(w, map[string]any{"run_id": run.ID, "run": s.securityAssessRunViewFull(ctx, run, ref.Root)})
}

// securityAssessBoxLaunchDetail is the launch audit row: closed words and counts
// only. It carries no path, no URL, no command and no text. The tier and profile
// names are added by the private build (boxAuditTail).
func securityAssessBoxLaunchDetail(run secassesssvc.Run) string {
	var b strings.Builder
	b.WriteString("run " + run.ID + " kind " + run.Kind + " box")
	if bx := run.Box; bx != nil {
		b.WriteString("; steps=" + strings.Join(bx.Planned, ",") + " source=" + securityAssessAuditWord(bx.Source))
	}
	b.WriteString(boxAuditTail(run))
	return b.String()
}

// securityAssessBoxEndDetail is the end audit row: the stop word and counts.
func securityAssessBoxEndDetail(run secassesssvc.Run) string {
	bx := run.Box
	if bx == nil {
		return "run " + run.ID + " kind " + run.Kind
	}
	why := bx.StopWhy
	if why == "" {
		why = "none"
	}
	var res []string
	for _, x := range bx.Results {
		res = append(res, x.Step+"="+x.Status)
	}
	return "run " + run.ID + " kind " + run.Kind + " ended; stop_why=" + securityAssessAuditWord(why) + " phase=" + securityAssessAuditWord(bx.Phase) +
		" results=" + strings.Join(res, ",") + " boxes_deleted=" + securityAssessOnOff(bx.BoxesGone) + boxAuditTail(run)
}

// boxAuditTail adds to the box rows of the org audit. The shared build adds
// nothing; the private build (security_assess_box_org.go) adds the isolation tier
// and the profile names, which are content-free words.
var boxAuditTail = func(secassesssvc.Run) string { return "" }

// securityAssessBoxHeld is the hold's card for a launch of the box kind: its words
// are built from the same checks the launch makes, so what a person confirms is
// what would start. A launch the launch would refuse is refused here, in the launch
// route's own words, and held for nothing.
func (s *Server) securityAssessBoxHeld(r *http.Request, b securityAssessLaunchRequest) heldExtra {
	chk, refuse := s.securityAssessBoxCheck(r.Context(), b)
	if refuse != nil {
		return heldExtra{Refuse: refuse}
	}
	g := chk.gate
	var steps []string
	for _, st := range g.Run {
		row, _ := secassess.BoxStepByID(string(st))
		steps = append(steps, row.Title)
	}
	yn := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	source := "this project's folder (" + strconv.Itoa(chk.facts.ManifestCount) + " files)"
	if g.Request.RepoURL != "" {
		source = "a repository at one commit"
	}
	rows := []dashapi.PendingLaunchDetail{
		{Label: "Project", Value: securityProjectName(chk.ref)},
		{Label: "Source", Value: source},
		{Label: "Steps", Value: strings.Join(steps, ", ")},
		{Label: "Isolation", Value: boxTierWords(g.Request.Sealed)},
		{Label: "Runs the project's code", Value: yn(g.RunBox), Warn: g.RunBox},
	}
	if g.Request.RepoURL != "" {
		rows = append(rows, dashapi.PendingLaunchDetail{Label: "Repository", Value: heldWords(g.Request.RepoURL, 120) + " at " + heldWords(g.Request.Commit, 40)})
	}
	if containsBoxStep(g.Run, secassess.BoxTests) {
		rows = append(rows, dashapi.PendingLaunchDetail{Label: "Test command", Value: heldWords(g.Request.TestCommand, 160), Warn: true})
	}
	if containsBoxStep(g.Run, secassess.BoxDAST) {
		rows = append(rows,
			dashapi.PendingLaunchDetail{Label: "App command", Value: heldWords(g.Request.AppStart, 160) + " on port " + strconv.Itoa(g.Request.AppPort), Warn: true},
			dashapi.PendingLaunchDetail{Label: "Active app scan inside the box", Value: yn(g.Request.DASTAccept), Warn: true})
	}
	if g.ReviewBox {
		in, out, priced := s.boxModelPrice(g.Review.Choice.Model)
		rows = append(rows,
			dashapi.PendingLaunchDetail{Label: "Model review", Value: heldWords(g.Review.Choice.Provider.Title+": "+g.Review.Choice.Model, 160), Warn: true},
			dashapi.PendingLaunchDetail{Label: "Files go to", Value: g.Review.Choice.Provider.Host, Warn: true},
			dashapi.PendingLaunchDetail{Label: "Model cost", Value: secassess.BoxReviewPlanCost(g.Review.Choice, min(chk.facts.ManifestBytes, int64(secassess.BoxReviewMaxBytes)), priced, in, out, s.boxShowUSD(r.Context()))})
	}
	extra := g.Hosts.Words
	if extra == "" {
		extra = "No extra hosts: every box reaches only its strict list."
	}
	rows = append(rows, dashapi.PendingLaunchDetail{Label: "Extra hosts", Value: heldWords(extra, 400), Warn: len(g.Hosts.Allowed) > 0},
		dashapi.PendingLaunchDetail{Label: "Box minutes at most", Value: strconv.Itoa(g.Minutes)})
	what := "Observer would copy the project's files into a SandHold sandbox box and scan them there. It starts no agent and uses no model key."
	if g.Request.RepoURL != "" {
		what = "Observer would fetch that repository at that commit in a SandHold sandbox box that reaches only the git hosts, copy it into another box and scan it there. It starts no agent and uses no model key."
	}
	if g.RunBox {
		what += " The project's own code would run in a second box, and what it prints is evidence, never a result."
	}
	if g.ReviewBox {
		what = strings.Replace(what, " It starts no agent and uses no model key.", " It starts no agent.", 1)
		what += " A model review would run in a separate Vault box that holds only a placeholder for the model key (the node puts the real key in for requests to " + g.Review.Choice.Provider.Host +
			" only); a bounded selection of the files would be sent to that host, and the review is the model's opinion, kept apart from the scanners' findings."
	}
	return heldExtra{Card: &heldCard{What: what, Details: rows}}
}

func containsBoxStep(steps []secassess.BoxStep, s secassess.BoxStep) bool {
	for _, x := range steps {
		if x == s {
			return true
		}
	}
	return false
}

// heldWords is a launch's own text as the held card shows it: one line, bounded.
func heldWords(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > max {
		s = s[:max] + "..."
	}
	return s
}

// boxDeps is the job's ports: the run record, the registry, the seam's runner and
// cleanup, the redactor, and the content-free audit row at the end.
func (s *Server) boxDeps(cfg config.Config, reported bool) secassesssvc.BoxDeps {
	seam := s.boxSeam()
	d := secassesssvc.BoxDeps{
		Runs: secassesssvc.Shared(secassesssvc.Path(s.opts.DBPath)), Runners: s.llmrtRunners(), StartToken: seam.StartToken,
		Execute: s.boxExecute(seam), Cleanup: seam.Cleanup,
		OnEnd: func(ctx context.Context, run secassesssvc.Run) {
			s.securityAssessAudit(ctx, reported, "end", run.ProjectRootHash, "", securityAssessBoxEndDetail(run))
		},
	}
	d.Redact = scrub.NewWithExtra(cfg.Observer.Secrets.ExtraPatterns).String
	if s.opts.Logger != nil {
		d.Logf = func(msg string, kv ...any) { s.opts.Logger.Warn(msg, kv...) }
	}
	return d
}

// boxExecute adapts the seam's runner to the job's executor port.
func (s *Server) boxExecute(seam *dashapi.Box) func(ctx context.Context, in secassesssvc.BoxExecIn, h secassesssvc.BoxHooks) secassesssvc.BoxExecOut {
	return func(ctx context.Context, in secassesssvc.BoxExecIn, h secassesssvc.BoxHooks) secassesssvc.BoxExecOut {
		steps := make([]string, 0, len(in.Steps))
		for _, st := range in.Steps {
			steps = append(steps, string(st))
		}
		out := seam.Run(ctx, dashapi.BoxRunIn{
			RunID: in.RunID, Root: in.ProjectRoot, Subdir: in.Request.Subdir, Steps: steps, Sealed: in.Request.Sealed, TestCommand: in.Request.TestCommand,
			AppStart: in.Request.AppStart, AppPort: in.Request.AppPort, AppPath: in.Request.AppPath, RepoURL: in.Request.RepoURL,
			Commit: in.Request.Commit, ReviewModel: in.Request.ReviewModel, Nonce: in.Nonce, NoExtraHosts: in.Request.NoExtraHosts,
		}, dashapi.BoxRunHooks{
			Start: func(step string) {
				if h.Start != nil {
					h.Start(secassess.BoxStep(step))
				}
			},
			Done: func(raw dashapi.BoxStepRaw) {
				if h.Done != nil {
					h.Done(boxRawOf(raw, s.boxReviewCost))
				}
			},
			Upload: h.Upload, Boxes: h.Boxes,
		})
		res := secassesssvc.BoxExecOut{StopWhy: out.StopWhy, BoxesGone: out.BoxesGone, RefRoot: out.RefRoot, WitnessJSON: map[string]json.RawMessage{}}
		for _, h := range out.ExtraHosts {
			if e, ok := secassess.BoxExtraHostOf(h); ok {
				res.ExtraHosts = append(res.ExtraHosts, e)
			}
		}
		for _, wt := range out.Witness {
			res.Witness = append(res.Witness, secassess.BoxWitness{Box: wt.Box, Isolation: wt.Isolation, Network: wt.Network, Refused: wt.Refused, Swapped: wt.Swapped, OOM: wt.OOM, Read: wt.Read, Described: wt.Described})
		}
		for k, v := range out.WitnessJSON {
			res.WitnessJSON[k] = json.RawMessage(v)
		}
		return res
	}
}

// boxReviewCost prices a review's tokens by the machine's price table.
func (s *Server) boxReviewCost(model string, promptTokens, completionTokens int64) (usd float64, priced bool) {
	if s.opts.CostEngine == nil {
		return 0, false
	}
	return s.opts.CostEngine.Compute(model, cost.TokenBundle{Input: promptTokens, Output: completionTokens})
}

// boxRawOf converts the seam's step to the pure core's. price prices a review's
// tokens (nil: no figure).
func boxRawOf(r dashapi.BoxStepRaw, price func(model string, promptTokens, completionTokens int64) (float64, bool)) secassess.BoxStepRaw {
	out := secassess.BoxStepRaw{
		Step: secassess.BoxStep(r.Step), Ran: r.Ran, NotRunReason: r.NotRunReason, EngineOutcome: r.EngineOutcome, EngineReason: r.EngineReason,
		EngineCanary: r.EngineCanary, Engine: r.Engine, Version: r.Version, Digest: r.Digest, Files: r.Files, Seconds: r.Seconds, Notes: r.Notes,
		Exit: r.Exit, HasExit: r.HasExit, Evidence: r.Evidence,
	}
	for _, f := range r.Findings {
		out.Findings = append(out.Findings, secassess.BoxFinding{Step: secassess.BoxStep(f.Step), Engine: f.Engine, RuleID: f.RuleID, Level: f.Level, Message: f.Message, Path: f.Path, Line: f.Line, EndLine: f.EndLine, CWE: f.CWE})
	}
	if rv := r.Review; rv != nil {
		rr := &secassess.BoxReviewRaw{
			Provider: rv.Provider, Host: rv.Host, Model: rv.Model, Served: rv.Served, Summary: rv.Summary, Unstructured: rv.Unstructured,
			Skipped: rv.Skipped, Bytes: rv.Bytes, Redacted: rv.Redacted, Truncated: rv.Truncated, HTTP: rv.HTTP, KeyIsPlaceholder: rv.KeyIsPlaceholder, HostMessage: rv.HostMessage,
			Cost: secassess.BoxReviewCost{Paid: rv.Paid, Free: rv.Free, PromptTokens: rv.PromptTokens, CompletionTokens: rv.CompletionTokens},
		}
		// A figure is shown only for a keyed model the table knows; a free model has none.
		if price != nil && rv.Paid && !rv.Free && (rv.PromptTokens > 0 || rv.CompletionTokens > 0) {
			if usd, ok := price(rv.Model, rv.PromptTokens, rv.CompletionTokens); ok {
				rr.Cost.Priced, rr.Cost.USD = true, usd
			}
		}
		for _, c := range rv.Comments {
			rr.Comments = append(rr.Comments, secassess.BoxReviewComment{Path: c.Path, Line: c.Line, Severity: c.Severity, Text: c.Text})
		}
		for _, f := range rv.Seen {
			rr.Seen = append(rr.Seen, secassess.BoxReviewSeen{Path: f.Path, Lines: f.Lines})
		}
		out.Review = rr
	}
	return out
}

// ---- the dispatch lines ----

// securityAssessBodyRunner reads a held launch body for the assessment it names
// and says whether it is an Observer-run kind (the LLM red team or the box
// assessment): such a launch has a card of its own (securityAssessLaunchHeld).
func securityAssessBodyRunner(body []byte) bool {
	var b struct {
		Assessment string `json:"assessment"`
	}
	if json.Unmarshal(body, &b) != nil {
		return false
	}
	k, ok := secassess.KindByID(b.Assessment)
	return ok && k.DaemonRun()
}

// securityAssessLLMRTLaunchRoute is the dispatch line of the launch route: it
// reads the body, and when it names an Observer-run kind it handles the launch
// and reports true; any other body is put back for the terminal route. It never
// needs the embedded-terminal launcher.
func (s *Server) securityAssessLLMRTLaunchRoute(w http.ResponseWriter, r *http.Request) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, securityAssessBodyMax))
	if err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var peek struct {
		Assessment string `json:"assessment"`
	}
	if json.Unmarshal(raw, &peek) != nil {
		return false
	}
	k, known := secassess.KindByID(peek.Assessment)
	if !known || !k.DaemonRun() {
		return false
	}
	var body securityAssessLaunchRequest
	if err := json.Unmarshal(raw, &body); err != nil {
		http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
		return true
	}
	if k.Box() {
		s.securityAssessBoxLaunch(w, r, k, body)
		return true
	}
	s.securityAssessLLMRTLaunch(w, r, k, body)
	return true
}

// ---- the run row ----

type securityAssessBoxStepRowJS struct {
	Step     string `json:"step"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Words    string `json:"words"`
	Findings int    `json:"findings"`
	Ignored  int    `json:"ignored,omitempty"`
	Engine   string `json:"engine,omitempty"`
	Version  string `json:"version,omitempty"`
	// Model, Comments and CostWords are the review step's: the model, how many
	// model comments were kept (never counted as findings) and what the call cost.
	Model     string `json:"model,omitempty"`
	Comments  int    `json:"comments,omitempty"`
	CostWords string `json:"cost_words,omitempty"`
	// HostWords is what the model's host said when it refused the request (its status and a
	// short, key-free excerpt of its error); Files is how many files the step read, or for
	// the review how many files were shown to the model.
	HostWords string `json:"host_words,omitempty"`
	Files     int    `json:"files,omitempty"`
}

// securityAssessBoxJS is a box run's part of the runs list: the plan's steps, the
// live step while the job is going, and the judged steps once it ended, in
// closed words and counts (never a path or a finding).
type securityAssessBoxJS struct {
	Phase     string   `json:"phase"`
	Planned   []string `json:"planned"`
	Done      int      `json:"done"`
	Current   string   `json:"current,omitempty"`
	Live      bool     `json:"live"`
	Source    string   `json:"source"`
	Repo      string   `json:"repo,omitempty"`
	Commit    string   `json:"commit,omitempty"`
	Tier      string   `json:"tier"`
	Isolation string   `json:"isolation,omitempty"`
	Files     int      `json:"files"`
	Bytes     int64    `json:"bytes"`
	Excluded  int      `json:"excluded"`
	// Scanned is the most files any scanning step read: the true count of a run whose steps
	// ran on this machine, where Files (the upload into a box) is 0.
	Scanned   int                          `json:"scanned,omitempty"`
	Results   []securityAssessBoxStepRowJS `json:"results"`
	StopWhy   string                       `json:"stop_why,omitempty"`
	StopWords string                       `json:"stop_words,omitempty"`
	// BoxesGone says every box the run made is confirmed deleted.
	BoxesGone bool       `json:"boxes_gone"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

// securityAssessBoxView is the box part of a run's row, nil for a run that is not
// a box job. reg supplies the live count while the job is going.
func securityAssessBoxView(r secassesssvc.Run, reg *secassesssvc.Runners, usd bool) *securityAssessBoxJS {
	bx := r.Box
	if bx == nil {
		return nil
	}
	js := &securityAssessBoxJS{
		Phase: bx.Phase, Planned: append([]string{}, bx.Planned...), Done: bx.Done, Current: bx.Current, Source: bx.Source, Repo: secassess.CleanText(bx.Repo, 200), Commit: bx.Commit,
		Tier: boxTierWords(bx.Sealed), Isolation: bx.Isolation, Files: bx.Files, Bytes: bx.Bytes, Excluded: bx.Excluded, Results: []securityAssessBoxStepRowJS{},
		StopWhy: bx.StopWhy, BoxesGone: bx.BoxesGone, StartedAt: bx.StartedAt,
	}
	if bx.StopWhy != "" {
		js.StopWords = secassess.BoxReasonWords(bx.StopWhy)
	}
	if !bx.EndedAt.IsZero() {
		t := bx.EndedAt
		js.EndedAt = &t
	}
	scanned := 0
	for _, x := range bx.Results {
		row := securityAssessBoxStepRowJS{
			Step: x.Step, Status: x.Status, Reason: x.Reason, Words: secassess.BoxStatusWordsCount(secassess.BoxStatus(x.Status), x.Reason, x.Findings),
			Findings: x.Findings, Ignored: x.Ignored, Engine: x.Engine, Version: x.Version, Files: x.Files,
		}
		if x.Step != string(secassess.BoxReview) {
			scanned = max(scanned, x.Files)
		}
		if x.Step == string(secassess.BoxReview) {
			row.Model, row.Comments = x.Model, x.Comments
			row.HostWords = secassess.BoxReviewHostWords(x.HostHTTP, x.HostMessage)
			row.Words = secassess.BoxStatusWordsCount(secassess.BoxStatus(x.Status), x.Reason, x.Comments)
			if x.Cost != nil {
				row.CostWords = secassess.BoxReviewCostWords(boxProviderTitle(bx.ReviewModel), *x.Cost, usd)
			}
		}
		js.Results = append(js.Results, row)
	}
	js.Scanned = scanned
	if done, planned, live := reg.Progress(r.ID); live {
		js.Done, js.Live = done, true
		_ = planned
	}
	return js
}

// boxProviderTitle is the title of the provider a "provider:model" names ("the
// provider" when it names none the table knows).
func boxProviderTitle(model string) string {
	if c, bad := secassess.BoxParseReviewModel(model); bad == "" {
		return c.Provider.Title
	}
	return "the provider"
}

// ---- stop, delete-data ----

// securityAssessBoxDeleteData removes the result files of a box run from its run
// folder. A run that is going is refused.
func (s *Server) securityAssessBoxDeleteData(w http.ResponseWriter, ctx context.Context, run secassesssvc.Run) bool {
	if s.llmrtLiveDeps().RunLive(run) {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "the run is still going: stop it first", "code": codeRunStillRunning})
		return false
	}
	if err := secassesssvc.DeleteBoxFiles(s.securityAssessProjectRoot(ctx, run.ProjectRootHash), run.ID); err != nil {
		writeErrStatus(w, err, http.StatusInternalServerError)
		return false
	}
	return true
}

// ---- the profile offer ----

type securityAssessBoxProfilesJS struct {
	Results []dashapi.BoxProfileResult `json:"profiles"`
}

// handleSecurityAssessBoxProfiles serves POST /api/security/assessments/box-profiles:
// it creates the scan and run profiles that do not exist on the node. It is a
// person's action: the route is under R-165 (an agent's request for it is denied
// in enforce mode), and the answer says what was made, what was there and what
// could not be made (a plan limit, for one) in a sentence.
func (s *Server) handleSecurityAssessBoxProfiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !requireJSONConfirm(w, r) {
		return
	}
	seam := s.boxSeam()
	if seam == nil || seam.OfferProfiles == nil {
		writeSecurityAssessRefusal(w, http.StatusServiceUnavailable, "", codeBoxUnavailable, boxUnavailableWords)
		return
	}
	var body struct {
		// Review names a provider whose review profile is to be made (it links the
		// model key, bound to the provider's host); empty makes the scan, run and fetch
		// profiles.
		Review string `json:"review"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			http.Error(w, "invalid JSON body: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if body.Review != "" {
		p, known := secassess.BoxReviewProviderByID(body.Review)
		if !known || p.Free || seam.OfferReviewProfile == nil {
			writeSecurityAssessRefusal(w, http.StatusBadRequest, "B14", secassess.BoxRefusalReviewBadModel, "That is not a provider a review box can call.")
			return
		}
		res, err := seam.OfferReviewProfile(r.Context(), p.ID)
		if err != nil {
			writeJSONStatus(w, http.StatusConflict, map[string]any{"error": secassess.CleanText(err.Error(), 300), "code": codeBoxUnavailable, "profiles": []dashapi.BoxProfileResult{res}})
			return
		}
		writeJSON(w, securityAssessBoxProfilesJS{Results: []dashapi.BoxProfileResult{res}})
		return
	}
	res, err := seam.OfferProfiles(r.Context())
	if err != nil {
		writeJSONStatus(w, http.StatusConflict, map[string]any{"error": secassess.CleanText(err.Error(), 300), "code": codeBoxUnavailable, "profiles": res})
		return
	}
	writeJSON(w, securityAssessBoxProfilesJS{Results: res})
}

// ---- the restart pass ----

// SecAssessBoxRestart is the daemon's restart pass for the box assessment: a run
// whose record says its job is running and whose owner process is gone has its
// boxes deleted (cleanup), is marked interrupted and gets its result from the
// checkpoint. A run another live process owns is left alone. It reports how many
// runs it finished.
func SecAssessBoxRestart(ctx context.Context, st *store.Store, runs *secassesssvc.Store, cfg config.Config, now time.Time, startToken func(pid int) (string, bool), cleanup func(ctx context.Context, runID string) error) int {
	if st == nil || runs == nil {
		return 0
	}
	index, err := securityProjectIndex(ctx, st)
	if err != nil {
		index = nil
	}
	d := secassesssvc.BoxDeps{
		Runs: runs, Runners: secassesssvc.SharedRunners(runs.RecordPath()), StartToken: startToken, Cleanup: cleanup,
		Redact: scrub.NewWithExtra(cfg.Observer.Secrets.ExtraPatterns).String,
	}
	return secassesssvc.RestartBox(ctx, d, func(r secassesssvc.Run) string { return index[r.ProjectRootHash].Root }, now)
}

// securityAssessKnownMax is the most findings of a project read to find the ones a local
// scan already holds (five pages of the store's largest page); a project with more leaves
// the rest out of the comparison, so at worst a finding is imported twice, never dropped.
const securityAssessKnownMax = 5000

// securityAssessKnown reads the dependency and infrastructure findings a scan on this
// machine already holds for a box run's project: those a developer decided on (suppressed,
// accepted or marked false positive) and those still open, so an import does not bring
// back what was dealt with. A fixed or no-longer-seen finding is not held: the box seeing
// it again is news. Findings a SARIF import made carry no dependency or infrastructure
// category, so an earlier import of the same run never counts. Other kinds get none.
func (s *Server) securityAssessKnown(ctx context.Context, run secassesssvc.Run) []secassess.BoxKnown {
	if secassess.ID(run.Kind) != secassess.BoxAssessment || run.ProjectRootHash == "" {
		return nil
	}
	st := store.New(s.db())
	var out []secassess.BoxKnown
	for off := 0; off < securityAssessKnownMax; off += 1000 {
		page, err := st.ListSecFindings(ctx, store.SecFindingFilter{
			ProjectRootHash: run.ProjectRootHash, Categories: []string{string(policy.FindingVulnerableDependency), string(policy.FindingIaC)},
			Limit: 1000, Offset: off,
		})
		if err != nil {
			// Without the comparison the import adds the findings; it never drops one.
			return nil
		}
		for _, f := range page {
			if f.Status == policy.FindingStatusFixedVerified || f.Status == policy.FindingStatusNotReproduced {
				continue
			}
			k := secassess.BoxKnown{RuleID: f.Rule.ID, Path: f.Location.RelPath, Line: f.Location.StartLine, Step: secassess.BoxIaC}
			if f.Category == policy.FindingVulnerableDependency {
				k.Step, k.Line = secassess.BoxSCA, 0
			}
			out = append(out, k)
		}
		if len(page) < 1000 {
			break
		}
	}
	return out
}
