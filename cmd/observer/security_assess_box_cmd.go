//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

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
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/git"
	"github.com/marmutapp/superbased-observer/internal/secassess"
	"github.com/marmutapp/superbased-observer/internal/secengine"
	"github.com/marmutapp/superbased-observer/internal/secposture"
)

// security_assess_box_cmd.go is `observer security assess box` (W2): the CLI of
// the box assessment. It hands the work to the running daemon over the same routes
// the Code security page uses (plan, then launch with the plan's own scope key as
// the confirmation), because the daemon is the process that holds the SandHold
// connection, the box-minute ledger and the single runner slot. It runs nothing
// itself. A launch from an agent's shell is held for a person by the guard (R-168)
// like every launch.

const (
	boxCLIKind        = "box_assessment"
	boxCLIPollEvery   = 3 * time.Second
	boxCLIHTTPTimeout = 60 * time.Second
)

// boxCLIFlags are the verb's flags.
type boxCLIFlags struct {
	configPath, project, repo, commit                   string
	steps                                               []string
	sealed, runCode, dastAccept, planOnly, wait, asJSON bool
	testCommand, appStart, appPath                      string
	appPort                                             int
	timeout                                             time.Duration
	// reviewModel names the model of the review step ("provider:model"); reviewConfirm
	// is the tick that the selected files go to that provider.
	reviewModel   string
	reviewConfirm bool
	// noExtraHosts switches the extra hosts off for this run.
	noExtraHosts bool
}

func newSecurityAssessBoxCmd() *cobra.Command {
	var f boxCLIFlags
	cmd := &cobra.Command{
		Use:   "box",
		Short: "Assess a project inside SandHold sandbox boxes: scan it there, and with your ticks run its tests and app",
		Long: "Copies the project's files (the upload rules: no .git folder, no credential-shaped file) into a SandHold\n" +
			"sandbox box with no network, scans them there with the pinned scanners (Opengrep, osv-scanner, Trivy) and Observer's own detectors, reads the\n" +
			"results back, and deletes the box. It starts no agent and uses no model key unless you ask for the model review (below). A static scan counts only when the\n" +
			"scanner's own self-test AND Observer's per-run sample both come back flagged; otherwise the step reads unknown or\n" +
			"not run, never clean. Steps that run the project's own code (tests, app scan) use a second box that reaches only\n" +
			"the package hosts, and their output is evidence from code that could have lied, not a result.\n\n" +
			"Dependencies (--step sca) send the pinned osv-scanner and, from this machine's own verified store, the vulnerability data of only the\n" +
			"ecosystems the project's files need; the box fetches nothing. Infrastructure code (--step iac) sends the pinned Trivy, whose checks are built in.\n" +
			"Both need their program installed on this machine and, for sca, the data (observer security scan db refresh); neither is a default step.\n\n" +
			"Extra hosts: beyond those strict lists, a box may reach proxy.golang.org and sum.golang.org (Go modules for a Go\n" +
			"project's tests) and gitlab.com or bitbucket.org (to fetch a repository from there), each only where it applies;\n" +
			"the plan names the ones a run allows. --no-extra-hosts leaves them all out for this run, and the setting\n" +
			"security.assessments.box_extra_hosts = false (Settings, Code security) leaves them out for every run. Off, a step\n" +
			"that needs one says the host is not allowed and does not run.\n\n" +
			"With --review-model PROVIDER:MODEL a model reads a bounded selection of the files and writes a review, in a separate Vault box\n" +
			"from a profile that links the provider's key as a SandHold secret bound to the provider's host: the box sees only a placeholder\n" +
			"and the node puts the real key in for requests to that host. The selected files go to that provider, which needs --review-confirm.\n" +
			"The review is labelled as the model's opinion, kept apart from the scanners' findings, and the cost is counted as it is\n" +
			"(a keyed model is paid, a free model is free). Make the review profile first with `profiles --review PROVIDER --create`.\n\n" +
			"The daemon must be running (observer start) and this machine connected to a SandHold node. The command prints\n" +
			"the plan, then launches it with the plan's upload scope key as the confirmation. Use --plan to stop at the plan.",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: false,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSecurityAssessBox(cmd.Context(), cmd.OutOrStdout(), f)
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&f.configPath, "config", "", "config file path (default: the usual lookup)")
	fl.StringVar(&f.project, "project", ".", "the project folder (a project Observer knows)")
	fl.StringSliceVar(&f.steps, "step", nil, "steps to run: sast, sca, iac, secrets, tests, dast (default: sast, secrets)")
	fl.BoolVar(&f.sealed, "sealed", false, "ask for the Sealed isolation class (default: Vault)")
	fl.StringVar(&f.testCommand, "test-command", "", "the command that runs the project's tests (step tests)")
	fl.StringVar(&f.appStart, "app-start", "", "the command that starts the app inside the run box (step dast)")
	fl.IntVar(&f.appPort, "app-port", 0, "the port the app listens on (step dast)")
	fl.StringVar(&f.appPath, "app-path", "", "the path the app scan starts from (default /)")
	fl.BoolVar(&f.runCode, "run-code", false, "confirm that the project's own code will run in a box (needed for tests and dast)")
	fl.BoolVar(&f.dastAccept, "accept-dast", false, "accept an active scan of the app inside the box (needed for dast)")
	fl.StringVar(&f.reviewModel, "review-model", "", "add the model review step with this model, as provider:model (providers: nvidia, mistral, openai, openrouter, zen)")
	fl.BoolVar(&f.reviewConfirm, "review-confirm", false, "confirm that the selected files go to the review model's provider (needed for the review)")
	fl.BoolVar(&f.noExtraHosts, "no-extra-hosts", false, "leave the extra hosts (Go modules, GitLab, Bitbucket) out of every box of this run")
	fl.StringVar(&f.repo, "repo", "", "assess a repository (https address) at a pinned commit instead of the folder")
	fl.StringVar(&f.commit, "commit", "", "the full 40-character commit of --repo")
	fl.BoolVar(&f.planOnly, "plan", false, "print the plan and stop")
	fl.BoolVar(&f.wait, "wait", false, "wait for the run to end and print its results")
	fl.DurationVar(&f.timeout, "timeout", 60*time.Minute, "with --wait: how long to wait")
	fl.BoolVar(&f.asJSON, "json", false, "print the answer as JSON")
	cmd.AddCommand(newSecurityAssessBoxProfilesCmd(), newSecurityAssessBoxInstallNucleiCmd())
	return cmd
}

// boxCLIClient is the daemon connection of one invocation.
type boxCLIClient struct {
	t     daemonTarget
	http  *http.Client
	token string
}

func newBoxCLIClient(ctx context.Context, configPath string) (*boxCLIClient, error) {
	t := resolveDaemonHandoff(ctx, configPath)
	if !t.Use {
		return nil, errors.New("no daemon is running for this machine's database: start it with `observer start`, then run this again (the box assessment runs inside the daemon)")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return &boxCLIClient{t: t, http: &http.Client{Timeout: boxCLIHTTPTimeout}, token: hex.EncodeToString(b)}, nil
}

// do sends one request to the daemon and returns the body and status.
func (c *boxCLIClient) do(ctx context.Context, method, p string, q url.Values, body any) ([]byte, int, error) {
	u := c.t.Base + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd) //nolint:gosec // G704: this node's own dashboard address from its config
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set(setupApplyConfirmHeader, c.token)
	req.AddCookie(&http.Cookie{Name: setupApplyConfirmCookie, Value: c.token}) //nolint:gosec // G124: a request cookie (the double-submit half)
	c.t.setDBIdentity(req)
	resp, err := c.http.Do(req) //nolint:gosec // G704: the request built above
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if isDBIdentityRefusal(resp, c.t.DBIdentity) {
		return nil, resp.StatusCode, errors.New("the daemon at this address serves another database")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return raw, resp.StatusCode, err
}

// boxRootHash resolves the project folder to the root the daemon knows the project by (the git
// root) and its hash, and the folder inside that root the person named: sub is "" when the
// folder is the project's root, else the slash-separated path of the folder below it. The
// assessment uses that folder as its root (Q6d); results are kept under the project's root.
func boxRootHash(dir string) (root, sub, hash string, err error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", "", "", err
	}
	root, ok := git.FindRoot(abs)
	if !ok {
		root = abs
	}
	if rel, rerr := filepath.Rel(root, abs); rerr == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		sub = filepath.ToSlash(rel)
	}
	return root, sub, secposture.ProjectRootHash(root), nil
}

type boxPlanAnswer struct {
	ConfirmToken string `json:"confirm_token"`
	RunID        string `json:"run_id"`
	OK           bool   `json:"ok"`
	Rule         string `json:"rule"`
	Code         string `json:"code"`
	Reason       string `json:"reason"`
	Box          struct {
		Available        bool   `json:"available"`
		Connected        bool   `json:"connected"`
		Node             string `json:"node"`
		ScopeKey         string `json:"scope_key"`
		Minutes          int    `json:"minutes"`
		DailyMinutes     int    `json:"daily_minutes"`
		UsedMinutes      int    `json:"used_minutes"`
		ScanBox          bool   `json:"scan_box"`
		RunBox           bool   `json:"run_box"`
		Tier             string `json:"tier"`
		CanOfferProfiles bool   `json:"can_offer_profiles"`
		ReviewBox        bool   `json:"review_box"`
		Review           struct {
			Model     string `json:"model"`
			Host      string `json:"host"`
			Words     string `json:"words"`
			CostWords string `json:"cost_words"`
		} `json:"review"`
		Upload struct {
			Files    int    `json:"files"`
			Bytes    int64  `json:"bytes"`
			Excluded int    `json:"excluded"`
			Refused  string `json:"refused"`
		} `json:"upload"`
		ExtraHosts struct {
			On    bool   `json:"on"`
			Words string `json:"words"`
		} `json:"extra_hosts"`
		Steps []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Runs    bool   `json:"runs"`
			Skip    string `json:"skip"`
			SkipWhy string `json:"skip_why"`
		} `json:"steps"`
	} `json:"box"`
}

func runSecurityAssessBox(ctx context.Context, out io.Writer, f boxCLIFlags) error {
	root, sub, hash, err := boxRootHash(f.project)
	if err != nil {
		return err
	}
	c, err := newBoxCLIClient(ctx, f.configPath)
	if err != nil {
		return err
	}
	f.steps = boxCLISteps(f)
	q := url.Values{"kind": {boxCLIKind}, "project": {hash}}
	if len(f.steps) > 0 {
		q.Set("steps", strings.Join(f.steps, ","))
	}
	setReview := func() {
		if f.reviewModel != "" {
			q.Set("review_model", f.reviewModel)
		}
	}
	setReview()
	setIf := func(k, v string) {
		if v != "" {
			q.Set(k, v)
		}
	}
	setIf("test_command", f.testCommand)
	setIf("app_start", f.appStart)
	setIf("app_path", f.appPath)
	setIf("repo_url", f.repo)
	if f.repo == "" {
		setIf("subdir", sub)
	}
	setIf("commit", f.commit)
	if f.appPort > 0 {
		q.Set("app_port", strconv.Itoa(f.appPort))
	}
	for k, v := range map[string]bool{"sealed": f.sealed, "run_confirm": f.runCode, "dast_accept": f.dastAccept, "review_confirm": f.reviewConfirm, "no_extra_hosts": f.noExtraHosts} {
		if v {
			q.Set(k, "1")
		}
	}
	raw, status, err := c.do(ctx, http.MethodGet, "/api/security/assessments/plan", q, nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("the daemon refused the plan (%d): %s", status, strings.TrimSpace(string(raw)))
	}
	var plan boxPlanAnswer
	if err := json.Unmarshal(raw, &plan); err != nil {
		return fmt.Errorf("the daemon's plan is not what was expected: %w", err)
	}
	if !f.asJSON {
		printBoxPlan(out, root, boxSubdirOf(f.repo, sub), plan)
	}
	if !plan.OK {
		if f.asJSON {
			_, _ = out.Write(append(raw, '\n'))
		}
		return fmt.Errorf("not started (%s): %s", plan.Code, plan.Reason)
	}
	if f.planOnly {
		if f.asJSON {
			_, _ = out.Write(append(raw, '\n'))
		}
		return nil
	}
	body := map[string]any{
		"assessment": boxCLIKind, "project_root_hash": hash, "run_id": plan.RunID,
		"box": secassess.BoxRequest{
			Steps: f.steps, Sealed: f.sealed, TestCommand: f.testCommand, AppStart: f.appStart, AppPort: f.appPort, AppPath: f.appPath,
			RunConfirm: f.runCode, DASTAccept: f.dastAccept, RepoURL: f.repo, Commit: f.commit, Confirm: plan.Box.ScopeKey,
			ReviewModel: f.reviewModel, ReviewConfirm: f.reviewConfirm, Subdir: boxSubdirOf(f.repo, sub), NoExtraHosts: f.noExtraHosts,
		},
	}
	lraw, status, err := c.do(ctx, http.MethodPost, "/api/security/assessments/launch", nil, body)
	if err != nil {
		return err
	}
	if status == http.StatusAccepted {
		return errors.New(boxHeldWords(lraw))
	}
	if status != http.StatusOK {
		return fmt.Errorf("the launch was refused (%d): %s", status, boxRefusedWords(lraw))
	}
	if !f.asJSON {
		fmt.Fprintf(out, "Started run %s. It copies the files into a box and deletes the box when it is done.\n", plan.RunID)
	}
	if !f.wait {
		if f.asJSON {
			_, _ = out.Write(append(lraw, '\n'))
		}
		return nil
	}
	return waitBoxRun(ctx, out, c, plan.RunID, f)
}

// boxSubdirOf is the folder inside the project a run uses as its root: none for a repository run.
func boxSubdirOf(repo, sub string) string {
	if repo != "" {
		return ""
	}
	return sub
}

func printBoxPlan(out io.Writer, root, sub string, p boxPlanAnswer) {
	if sub != "" {
		fmt.Fprintf(out, "Box assessment of the folder %s inside the project %s\n", filepath.Join(root, filepath.FromSlash(sub)), root)
		fmt.Fprintf(out, "  only that folder is scanned, copied and reviewed; paths in the report are relative to it; the results are kept under %s\n", filepath.Join(root, ".observer", "assessments"))
	} else {
		fmt.Fprintf(out, "Box assessment of %s\n", root)
	}
	if p.Box.Node != "" {
		fmt.Fprintf(out, "  node: %s, isolation %s\n", p.Box.Node, p.Box.Tier)
	}
	if p.Box.ScanBox || p.Box.RunBox || !p.OK {
		fmt.Fprintf(out, "  upload: %d files, %d bytes, %d kept out\n", p.Box.Upload.Files, p.Box.Upload.Bytes, p.Box.Upload.Excluded)
	} else {
		// No step of this plan puts the project's files in a box (the secrets step reads them on this
		// machine, and the model review sends its own bounded selection): the folder's size is only
		// what the steps will look at.
		fmt.Fprintf(out, "  files in scope: %d files, %d bytes, %d kept out; no file is copied into a scan or run box by these steps\n", p.Box.Upload.Files, p.Box.Upload.Bytes, p.Box.Upload.Excluded)
	}
	for _, s := range p.Box.Steps {
		switch {
		case s.Runs:
			fmt.Fprintf(out, "  [x] %s\n", s.Title)
		case s.Skip != "":
			fmt.Fprintf(out, "  [ ] %s: %s\n", s.Title, s.SkipWhy)
		}
	}
	if p.Box.ReviewBox || p.Box.Review.Model != "" {
		fmt.Fprintf(out, "  model review (the model's opinion, kept apart from the scanners' findings): %s\n", p.Box.Review.Model)
		if p.Box.Review.Words != "" {
			fmt.Fprintf(out, "    %s\n", p.Box.Review.Words)
		}
		if p.Box.Review.CostWords != "" {
			fmt.Fprintf(out, "    %s\n", p.Box.Review.CostWords)
		}
	}
	if w := p.Box.ExtraHosts.Words; w != "" {
		fmt.Fprintf(out, "  extra hosts: %s\n", w)
		if p.Box.ExtraHosts.On {
			fmt.Fprintln(out, "    (--no-extra-hosts leaves them out of this run; security.assessments.box_extra_hosts = false leaves them out of every run)")
		}
	}
	fmt.Fprintf(out, "  box minutes at most: %d (today %d of %d used)\n", p.Box.Minutes, p.Box.UsedMinutes, p.Box.DailyMinutes)
}

// boxCLISteps is the steps the flags ask for: the review step is added when a
// review model is named and left out when none is.
func boxCLISteps(f boxCLIFlags) []string {
	steps := append([]string(nil), f.steps...)
	if f.reviewModel == "" {
		return steps
	}
	for _, s := range steps {
		if s == string(secassess.BoxReview) {
			return steps
		}
	}
	if len(steps) == 0 {
		// The default steps, with the review after them.
		for _, row := range secassess.BoxSteps() {
			if row.Default {
				steps = append(steps, string(row.ID))
			}
		}
	}
	return append(steps, string(secassess.BoxReview))
}

type boxRunsAnswer struct {
	Runs []struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Box   *struct {
			Live      bool           `json:"live"`
			StopWhy   string         `json:"stop_why"`
			StopWords string         `json:"stop_words"`
			BoxesGone bool           `json:"boxes_gone"`
			Files     int            `json:"files"`
			Scanned   int            `json:"scanned"`
			Results   []boxResultRow `json:"results"`
			EndedAt   *time.Time     `json:"ended_at"`
		} `json:"box"`
	} `json:"runs"`
}

// waitBoxRun polls the run until it ends and prints what it found.
func waitBoxRun(ctx context.Context, out io.Writer, c *boxCLIClient, runID string, f boxCLIFlags) error {
	deadline := time.Now().Add(f.timeout)
	for {
		raw, status, err := c.do(ctx, http.MethodGet, "/api/security/assessments", nil, nil)
		if err == nil && status == http.StatusOK {
			var l boxRunsAnswer
			if json.Unmarshal(raw, &l) == nil {
				for _, r := range l.Runs {
					if r.ID != runID || r.Box == nil || r.Box.Live || r.Box.EndedAt == nil {
						continue
					}
					return printBoxResult(ctx, out, c, runID, r.Box.Results, r.Box.StopWords, r.Box.BoxesGone, boxFileCounts{Copied: r.Box.Files, Scanned: r.Box.Scanned}, f.asJSON, raw)
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("run %s is still going after %s; it keeps running in the daemon (see the Code security page)", runID, f.timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(boxCLIPollEvery):
		}
	}
}

// boxResultRow is one step's row of the run list.
type boxResultRow struct {
	Step      string `json:"step"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
	Words     string `json:"words"`
	Findings  int    `json:"findings"`
	Model     string `json:"model"`
	Comments  int    `json:"comments"`
	CostWords string `json:"cost_words"`
	// HostWords is what the model's host said when it refused (status and a short excerpt);
	// Files is how many files the step read, or for the review how many went to the model.
	HostWords string `json:"host_words"`
	Files     int    `json:"files"`
}

// boxFileCounts are the two true counts of a run's files: how many were copied into a box
// and how many the steps read (a step that runs on this machine copies nothing).
type boxFileCounts struct {
	Copied, Scanned int
}

// boxEndLine is the first line printed when a run has ended. It says what happened to the
// files as it was: a run whose steps all ran on this machine copied none into a box and
// still read the project's files, and "0 files were copied" alone would read as "nothing
// was looked at".
func boxEndLine(runID string, n boxFileCounts, gone bool) string {
	var files string
	switch {
	case n.Copied > 0 && n.Scanned > 0 && n.Scanned != n.Copied:
		files = fmt.Sprintf("%d files were copied into a box (the steps read up to %d)", n.Copied, n.Scanned)
	case n.Copied > 0:
		files = fmt.Sprintf("%d files were copied into a box and scanned", n.Copied)
	case n.Scanned > 0:
		files = fmt.Sprintf("%d files were scanned on this machine and none was copied into a box", n.Scanned)
	default:
		files = "no file was copied into a box and no step read the files"
	}
	return fmt.Sprintf("Run %s ended; %s; boxes deleted: %v.", runID, files, gone)
}

func printBoxResult(ctx context.Context, out io.Writer, c *boxCLIClient, runID string, results []boxResultRow, stopWords string, gone bool, files boxFileCounts, asJSON bool, rawList []byte,
) error {
	if asJSON {
		_, _ = out.Write(append(rawList, '\n'))
		return nil
	}
	fmt.Fprintln(out, boxEndLine(runID, files, gone))
	if stopWords != "" {
		fmt.Fprintf(out, "  stopped: %s\n", stopWords)
	}
	printBoxRows(out, results)
	q := url.Values{"run": {runID}}
	if rep, st, err := c.do(ctx, http.MethodGet, "/api/security/assessments/report", q, nil); err == nil && st == http.StatusOK {
		fmt.Fprintf(out, "\nThe report (%d bytes) is on the Code security page, and `observer security assess box --json` has the run's row.\n", len(rep))
	}
	if !gone {
		return errors.New("a box is not confirmed deleted: see `observer sandbox hosted leftovers`")
	}
	return nil
}

// printBoxRows prints one line per step: its words, what it found, how many files it read (for the
// review, how many went to the model), what the model's host said when it refused, and the cost.
func printBoxRows(out io.Writer, results []boxResultRow) {
	for _, r := range results {
		fmt.Fprintf(out, "  %-8s %s", r.Step, r.Words)
		if r.Findings > 0 {
			fmt.Fprintf(out, " (%d findings)", r.Findings)
		}
		switch {
		case r.Files > 0 && r.Step == "review":
			fmt.Fprintf(out, " (%d files went to the model)", r.Files)
		case r.Files > 0:
			fmt.Fprintf(out, " (%d files read)", r.Files)
		}
		fmt.Fprintln(out)
		if r.HostWords != "" {
			fmt.Fprintf(out, "           %s\n", r.HostWords)
		}
		if r.CostWords != "" {
			fmt.Fprintf(out, "           %s\n", r.CostWords)
		}
	}
}

// boxHeldWords says a held launch in a sentence: it started from an agent's shell,
// nothing started, and a person confirms it. The daemon's own answer is read for the
// hold's id and its time; an answer that cannot be read is shown as it came.
func boxHeldWords(raw []byte) string {
	var h struct {
		Pending struct {
			ID        string `json:"id"`
			ExpiresAt string `json:"expires_at"`
		} `json:"pending"`
	}
	if json.Unmarshal(raw, &h) != nil || h.Pending.ID == "" {
		return "the launch was held for a person to confirm (it was started from an agent's shell): " + strings.TrimSpace(string(raw))
	}
	w := "The launch was held for a person to confirm, because it was started from an agent's shell. Nothing started and no box was made. A person confirms it on the Terminals page, or runs: observer terminals confirm " + h.Pending.ID
	if h.Pending.ExpiresAt != "" {
		w += " (it waits until " + h.Pending.ExpiresAt + ")"
	}
	return w + "."
}

// boxRefusedWords reads a refusal's own sentence out of the daemon's answer.
func boxRefusedWords(raw []byte) string {
	var r struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &r) == nil {
		if r.Error != "" {
			return r.Error
		}
		if r.Message != "" {
			return r.Message
		}
	}
	return strings.TrimSpace(string(raw))
}

// boxProfileLines is what creating the profiles did, one plain line each.
func boxProfileLines(res []dashapi.BoxProfileResult) []string {
	out := make([]string, 0, len(res))
	for _, r := range res {
		switch {
		case r.Problem != "":
			out = append(out, r.Name+": could not be made. "+r.Problem)
		case r.Created && len(r.Left) > 0:
			out = append(out, r.Name+": created without "+strings.Join(r.Left, ", ")+", which your organization's network list does not allow. A box from it reaches only the other hosts; the plan shows them.")
		case r.Created:
			out = append(out, r.Name+": created.")
		case r.Updated && len(r.Left) > 0:
			out = append(out, r.Name+": was already there; added "+boxAddedWhy(r.Added)+". Left out "+strings.Join(r.Left, ", ")+", which your organization's network list does not allow.")
		case r.Updated:
			out = append(out, r.Name+": was already there; added "+boxAddedWhy(r.Added)+". A run uses each only where it applies, and you can switch them off.")
		case len(r.Left) > 0:
			out = append(out, r.Name+": was already there; it does not reach "+strings.Join(r.Left, ", ")+", which your organization's network list does not allow.")
		default:
			out = append(out, r.Name+": was already there.")
		}
	}
	return out
}

// boxAddedWhy names extra hosts added to a profile with why: "proxy.golang.org,
// sum.golang.org (Go modules for your tests)".
func boxAddedWhy(hosts []string) string {
	var es []secassess.BoxExtraHost
	for _, h := range hosts {
		if e, ok := secassess.BoxExtraHostOf(h); ok {
			es = append(es, e)
		}
	}
	return strings.TrimPrefix(secassess.BoxExtraHostsWords(es), "Allowed: ")
}

func newSecurityAssessBoxProfilesCmd() *cobra.Command {
	var configPath, review string
	var create bool
	cmd := &cobra.Command{
		Use:   "profiles",
		Short: "Show, or with --create make, the sandbox profiles the box assessment uses",
		Long: "The box assessment uses three profiles on your SandHold node: \"" + secassess.BoxProfileScan + "\" (Vault, no network, no packages),\n" +
			"\"" + secassess.BoxProfileRun + "\" (Vault, reaches only the package hosts, with git, make, python, node and go) and\n" +
			"\"" + secassess.BoxProfileFetch + "\" (Vault, reaches only the git hosts; it fetches one repository commit). A box made from a profile\n" +
			"gets the network the node derives for it (the profile's hosts plus any bound secret's hosts), and the plan refuses a scan, run or\n" +
			"fetch profile that links a secret, because those boxes carry none. Creating them is a person's action: this asks the daemon to make the\n" +
			"ones that are missing. While the extra hosts are on (Settings, Code security), it also adds to a profile that is already there the\n" +
			"extra hosts it lacks (proxy.golang.org and sum.golang.org to the run profile, gitlab.com and bitbucket.org to the fetch profile), where\n" +
			"your organization's network list allows them, and changes nothing else.\n\n" +
			"With --review PROVIDER it makes that provider's review profile instead (\"" + secassess.BoxReviewProfilePrefix + "PROVIDER\": Vault, reaches only the\n" +
			"provider's host, links the provider's key, such as NVIDIA_API_KEY). The key must already be a SandHold secret bound to the\n" +
			"provider's host, so a box sees only a placeholder. Linking a key is a person's action.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := newBoxCLIClient(cmd.Context(), configPath)
			if err != nil {
				return err
			}
			if !create {
				for _, s := range secassess.BoxProfileOffers() {
					fmt.Fprintf(cmd.OutOrStdout(), "%s: %s (network %s, %s memory)\n", s.Name, s.About, s.Network, s.Memory)
				}
				for _, p := range secassess.BoxReviewProviders() {
					if spec, ok := secassess.BoxReviewProfileSpec(p); ok {
						fmt.Fprintf(cmd.OutOrStdout(), "%s: %s (--review %s)\n", spec.Name, spec.About, p.ID)
					}
				}
				fmt.Fprintln(cmd.OutOrStdout(), "Run with --create to make the ones missing on your node.")
				return nil
			}
			offer := map[string]any{}
			if review != "" {
				offer["review"] = review
			}
			raw, status, err := c.do(cmd.Context(), http.MethodPost, "/api/security/assessments/box-profiles", nil, offer)
			if err != nil {
				return err
			}
			if status != http.StatusOK {
				return fmt.Errorf("the daemon refused (%d): %s", status, strings.TrimSpace(string(raw)))
			}
			var res struct {
				Profiles []dashapi.BoxProfileResult `json:"profiles"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				return fmt.Errorf("the daemon's answer could not be read: %w", err)
			}
			for _, l := range boxProfileLines(res.Profiles) {
				fmt.Fprintln(cmd.OutOrStdout(), l)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "config file path (default: the usual lookup)")
	cmd.Flags().BoolVar(&create, "create", false, "create the missing profiles on the node")
	cmd.Flags().StringVar(&review, "review", "", "with --create: make this provider's review profile (nvidia, mistral, openai, openrouter, zen)")
	return cmd
}

func newSecurityAssessBoxInstallNucleiCmd() *cobra.Command {
	var zipPath string
	cmd := &cobra.Command{
		Use:   "install-nuclei",
		Short: "Put the pinned nuclei release on this machine (from a zip you downloaded), for the app scan step",
		Long: "The app scan step uses nuclei " + secengine.NucleiVersion + ", pinned to one release. Observer never downloads it: download\n" +
			secengine.NucleiURL() + "\nyourself, then run this with --zip. The zip is checked against the pinned size and sha256 and only then unpacked\n" +
			"(the one program). The program is checked again, and again inside the box, before every scan.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if zipPath == "" {
				return errors.New("--zip FILE is required")
			}
			dst, err := installNuclei(zipPath)
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "nuclei %s installed at %s\n", secengine.NucleiVersion, dst)
			return nil
		},
	}
	cmd.Flags().StringVar(&zipPath, "zip", "", "the downloaded "+secengine.NucleiAsset)
	return cmd
}

// securityAssessBoxCommands is the box verb of `observer security assess`.
func securityAssessBoxCommands() []*cobra.Command { return []*cobra.Command{newSecurityAssessBoxCmd()} }
