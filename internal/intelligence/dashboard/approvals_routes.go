package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/approvals"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// approvals_routes.go is the Approvals page's daemon half (approvals plan
// docs/plans/approvals-inbox-plan-2026-12-15.md 4 and 6.4, as built for the
// 2026-12-15 demo): one read of what waits for the person (every held
// action: the launches an agent asked for and the person-only requests
// person_hold.go holds), the exceptions the person made, and History; and
// the decisions Approve (once, or for a while, or always), Reject, Dismiss
// and Remove an exception. `observer approvals` calls exactly these routes
// (web/CLI parity, plan 8).
//
// Every decision passes the person check (decision_gate.go): the confirm
// pair, then a caller the daemon attributes to an AI agent is refused 403
// agent_initiated. The read tells the page whether its caller may decide
// (viewer.can_decide), so a browser an agent started shows the requests, says
// why it cannot decide, and offers "Open in my browser".

// approvalsStores is one register per file, shared by every Server of the
// process (a daemon may serve the dashboard on more than one bind).
var approvalsStores sync.Map // path -> *approvals.Store

// approvalsStore is this dashboard's register: approvals.json beside the
// store, or an in-memory one for a dashboard without a database path. A
// register that cannot be read is replaced by an in-memory one (logged by
// its first save), never a refusal of the page.
func (s *Server) approvalsStore() *approvals.Store {
	path := ""
	if s.opts.DBPath != "" && s.opts.DBPath != ":memory:" {
		path = filepath.Join(filepath.Dir(s.opts.DBPath), approvals.FileName)
	}
	key := path
	if key == "" {
		key = "mem:" + s.memKey()
	}
	if v, ok := approvalsStores.Load(key); ok {
		return v.(*approvals.Store)
	}
	st, err := approvals.Open(path, time.Now)
	if err != nil {
		st, _ = approvals.Open("", time.Now)
	}
	v, _ := approvalsStores.LoadOrStore(key, st)
	return v.(*approvals.Store)
}

// memKey names an in-memory register per Server.
func (s *Server) memKey() string { return fmt.Sprintf("%p", s) }

// registerApprovalsRoutes registers the Approvals page's routes. They are
// owner-local (a paired device's rights are phase 7 of the plan) and belong
// to the Approvals page, which is on the floor (plan 4.1): never hidden.
func (s *Server) registerApprovalsRoutes(reg routeRegFunc) {
	reg("/api/approvals", CapabilityLocal, SectionApprovals, s.handleApprovals)
	reg("/api/approvals/", CapabilityLocal, SectionApprovals, s.handleApprovalsItem)
}

// approvalViewer is who reads the page and whether they may decide.
type approvalViewer struct {
	CanDecide bool `json:"can_decide"`
	// OpenedByAgent: the daemon attributes this browser (or process) to an
	// AI agent. It may look, not decide.
	OpenedByAgent bool `json:"opened_by_agent"`
	// Unverified: the daemon could not identify the caller (plan 3.2, P1:
	// it keeps today's rights).
	Unverified bool   `json:"unverified"`
	Reason     string `json:"reason,omitempty"`
	// CanOpenBrowser: the daemon can open the person's default browser.
	CanOpenBrowser bool `json:"can_open_browser"`
}

// approvalSpan is one span a request may take.
type approvalSpan struct {
	ID    approvals.Span `json:"id"`
	Label string         `json:"label"`
}

// approvalItem is one request in Waiting.
type approvalItem struct {
	ID              string                        `json:"id"`
	Short           string                        `json:"short"`
	Kind            string                        `json:"kind"` // "held" (plan 2: Held action)
	KindID          string                        `json:"kind_id,omitempty"`
	KindLabel       string                        `json:"kind_label"`
	What            string                        `json:"what"`
	Subject         string                        `json:"subject,omitempty"`
	Project         string                        `json:"project,omitempty"`
	Details         []dashapi.PendingLaunchDetail `json:"details"`
	Front           string                        `json:"front"`
	Initiator       string                        `json:"initiator"`
	ParentSessionID string                        `json:"parent_session_id,omitempty"`
	CreatedAt       time.Time                     `json:"created_at"`
	ExpiresAt       time.Time                     `json:"expires_at"`
	State           string                        `json:"state"`
	StateLabel      string                        `json:"state_label"`
	Spans           []approvalSpan                `json:"spans"`
	SpansNote       string                        `json:"spans_note,omitempty"`
	Commands        map[string]string             `json:"commands"`
}

// approvalException is one exception as the page shows it.
type approvalException struct {
	approvals.Exception
	Short     string `json:"short"`
	Active    bool   `json:"active"`
	SpanLabel string `json:"span_label"`
	Command   string `json:"command"`
}

// approvalRecord is one History row.
type approvalRecord struct {
	approvals.Record
	Short      string `json:"short"`
	StateLabel string `json:"state_label"`
}

// approvalsView is GET /api/approvals.
type approvalsView struct {
	Viewer       approvalViewer      `json:"viewer"`
	Waiting      []approvalItem      `json:"waiting"`
	Exceptions   []approvalException `json:"exceptions"`
	History      []approvalRecord    `json:"history"`
	Spans        []approvalSpan      `json:"spans"`
	HoldsEnabled bool                `json:"holds_enabled"`
	ConfirmToken string              `json:"confirm_token,omitempty"`
}

// allSpans is every span, narrowest first.
func allSpans() []approvalSpan {
	out := make([]approvalSpan, 0, len(approvals.Spans))
	for _, sp := range approvals.Spans {
		out = append(out, approvalSpan{ID: sp, Label: sp.Label()})
	}
	return out
}

// spansFor is the spans a held request may take, and why only once when so.
func spansFor(p dashapi.PendingLaunch) ([]approvalSpan, string) {
	once := []approvalSpan{{ID: approvals.SpanOnce, Label: approvals.SpanOnce.Label()}}
	switch {
	case p.Kind == "":
		return once, "This kind of request is approved one at a time."
	case approvals.AnyWarn(toApprovalDetails(p.Details)):
		return once, "It carries a field marked to look at twice, so it is approved one at a time."
	}
	if p.Project == "" {
		out := make([]approvalSpan, 0, len(approvals.Spans))
		for _, sp := range allSpans() {
			if sp.ID != approvals.SpanProject {
				out = append(out, sp)
			}
		}
		return out, ""
	}
	return allSpans(), ""
}

// viewerOf judges the caller of a request.
func (s *Server) viewerOf(r *http.Request) approvalViewer {
	v := approvalViewer{CanDecide: true, CanOpenBrowser: s.opts.OpenBrowser != nil}
	initiator, _ := s.launchOrigin(r)
	switch initiator {
	case dashapi.InitiatorAgent:
		v.CanDecide, v.OpenedByAgent = false, true
		v.Reason = "This browser was opened by an AI agent, so it can look but not decide."
	case dashapi.InitiatorUnknown, "":
		v.Unverified = true
	}
	return v
}

// heldItem is a live hold as a Waiting row.
func heldItem(p dashapi.PendingLaunch) approvalItem {
	spans, note := spansFor(p)
	short := approvals.Short(p.ID)
	label := p.KindLabel
	if label == "" {
		label = "Launch an agent"
	}
	details := p.Details
	if details == nil {
		details = []dashapi.PendingLaunchDetail{}
	}
	return approvalItem{
		ID: p.ID, Short: short, Kind: "held", KindID: p.Kind, KindLabel: label, What: p.What, Subject: p.Subject, Project: p.Project,
		Details: details, Front: p.Front, Initiator: p.Initiator, ParentSessionID: p.ParentSessionID,
		CreatedAt: p.CreatedAt, ExpiresAt: p.ExpiresAt,
		State: approvals.StateWaiting, StateLabel: approvals.StateLabel(approvals.StateWaiting),
		Spans: spans, SpansNote: note,
		Commands: map[string]string{
			"approve": "observer approvals approve " + short,
			"reject":  "observer approvals reject " + short,
			"show":    "observer approvals show " + short,
		},
	}
}

// liveHolds lists the live holds and marks the register's waiting records
// whose hold is gone as expired.
func (s *Server) liveHolds() []dashapi.PendingLaunch {
	if s.opts.PendingLaunches == nil {
		return nil
	}
	list := s.opts.PendingLaunches.List()
	live := make(map[string]bool, len(list))
	for _, p := range list {
		live[p.ID] = true
	}
	s.approvalsStore().Expire(live)
	return list
}

// handleApprovals serves GET /api/approvals.
func (s *Server) handleApprovals(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	store := s.approvalsStore()
	v := approvalsView{
		Viewer: s.viewerOf(r), Waiting: []approvalItem{}, Exceptions: []approvalException{}, History: []approvalRecord{},
		Spans: allSpans(), HoldsEnabled: s.opts.PendingLaunches != nil, ConfirmToken: setConfirmCookie(w, r),
	}
	for _, p := range s.liveHolds() {
		v.Waiting = append(v.Waiting, heldItem(p))
	}
	now := time.Now()
	for _, e := range store.Exceptions() {
		v.Exceptions = append(v.Exceptions, exceptionView(e, now))
	}
	for i, rec := range store.History() {
		if i >= 200 {
			break
		}
		v.History = append(v.History, approvalRecord{Record: rec, Short: approvals.Short(rec.ID), StateLabel: approvals.StateLabel(rec.State)})
	}
	writeJSON(w, v)
}

// exceptionView is an exception as the page shows it.
func exceptionView(e approvals.Exception, now time.Time) approvalException {
	short := approvals.Short(e.ID)
	return approvalException{Exception: e, Short: short, Active: e.Active(now), SpanLabel: e.Span.Label(), Command: "observer approvals exceptions remove " + short}
}

// handleApprovalsItem serves /api/approvals/<id>[/<verb>],
// /api/approvals/exceptions/<id>/remove and /api/approvals/open-in-browser.
func (s *Server) handleApprovalsItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/approvals/"), "/")
	parts := strings.Split(rest, "/")
	switch {
	case rest == "open-in-browser":
		s.handleApprovalsOpen(w, r)
		return
	case parts[0] == "exceptions":
		if len(parts) == 3 && parts[2] == "remove" {
			s.handleExceptionRemove(w, r, parts[1])
			return
		}
		if len(parts) == 1 && r.Method == http.MethodGet {
			now := time.Now()
			out := []approvalException{}
			for _, e := range s.approvalsStore().Exceptions() {
				out = append(out, exceptionView(e, now))
			}
			writeJSON(w, map[string]any{"exceptions": out})
			return
		}
	case parts[0] == "history" && len(parts) == 1 && r.Method == http.MethodGet:
		out := []approvalRecord{}
		for _, rec := range s.approvalsStore().History() {
			out = append(out, approvalRecord{Record: rec, Short: approvals.Short(rec.ID), StateLabel: approvals.StateLabel(rec.State)})
		}
		writeJSON(w, map[string]any{"history": out})
		return
	case len(parts) == 1 && r.Method == http.MethodGet:
		s.handleApprovalShow(w, r, parts[0], false)
		return
	case len(parts) == 2 && parts[1] == "status" && r.Method == http.MethodGet:
		s.handleApprovalShow(w, r, parts[0], true)
		return
	case len(parts) == 2 && r.Method == http.MethodPost:
		switch parts[1] {
		case "approve":
			s.handleApprovalApprove(w, r, parts[0])
			return
		case "reject", "dismiss":
			s.handleApprovalReject(w, r, parts[0], parts[1])
			return
		}
	}
	writeJSONStatus(w, http.StatusNotFound, map[string]string{"error": "not_found"})
}

// resolveApproval finds a request id among the live holds and the register.
func (s *Server) resolveApproval(typed string, holds []dashapi.PendingLaunch) (string, error) {
	ids := s.approvalsStore().IDs()
	for _, p := range holds {
		ids = append(ids, p.ID)
	}
	return approvals.Resolve(typed, ids)
}

// writeApprovalLookupError answers a failed id lookup.
func writeApprovalLookupError(w http.ResponseWriter, err error) {
	status := http.StatusNotFound
	if errors.Is(err, approvals.ErrAmbiguous) || errors.Is(err, approvals.ErrTooShort) {
		status = http.StatusBadRequest
	}
	writeJSONStatus(w, status, map[string]string{"error": err.Error(), "code": "approval_not_found"})
}

// handleApprovalShow serves GET /api/approvals/<id> (the whole request) and
// GET .../<id>/status (its state alone: an agent may read it, and it carries
// no command, field or result; plan 5.4).
func (s *Server) handleApprovalShow(w http.ResponseWriter, r *http.Request, typed string, statusOnly bool) {
	holds := s.liveHolds()
	id, err := s.resolveApproval(typed, holds)
	if err != nil {
		writeApprovalLookupError(w, err)
		return
	}
	for _, p := range holds {
		if p.ID != id {
			continue
		}
		if statusOnly {
			writeJSON(w, map[string]any{"id": p.ID, "short": approvals.Short(p.ID), "state": approvals.StateWaiting, "state_label": approvals.StateLabel(approvals.StateWaiting), "kind_label": p.KindLabel,
				"next": "Wait: the developer decides it in Observer. Do not retry until it says approved."})
			return
		}
		writeJSON(w, map[string]any{"request": heldItem(p), "viewer": s.viewerOf(r)})
		return
	}
	rec, ok := s.approvalsStore().Get(id)
	if !ok {
		// An exception id.
		for _, e := range s.approvalsStore().Exceptions() {
			if e.ID == id {
				writeJSON(w, map[string]any{"exception": exceptionView(e, time.Now())})
				return
			}
		}
		writeApprovalLookupError(w, approvals.ErrNotFound)
		return
	}
	if statusOnly {
		writeJSON(w, map[string]any{"id": rec.ID, "short": approvals.Short(rec.ID), "state": rec.State, "state_label": approvals.StateLabel(rec.State), "kind_label": rec.KindLabel,
			"next": statusNext(rec.State)})
		return
	}
	writeJSON(w, map[string]any{"record": approvalRecord{Record: rec, Short: approvals.Short(rec.ID), StateLabel: approvals.StateLabel(rec.State)}})
}

// statusNext is what an agent should do in a state (plan 5.4).
func statusNext(state string) string {
	switch state {
	case approvals.StateApproved, approvals.StateCovered:
		return "Done: the developer approved it and Observer ran it. Do not run it again."
	case approvals.StateRejected, approvals.StateDismissed:
		return "Do not retry: the developer said no. Tell the developer."
	case approvals.StateFailed:
		return "The developer approved it but it failed when it ran. Tell the developer; do not retry on your own."
	default:
		return "It is no longer waiting. Ask the developer before trying again."
	}
}

// approvalDecision is a decision's body.
type approvalDecision struct {
	// Span is once (the default), 1h, 8h, 7d, project or always.
	Span string `json:"span"`
	// Via is where the person decided: web (the default) or terminal.
	Via string `json:"via"`
}

// readApprovalDecision reads a decision's body ({} is once, from the web).
func readApprovalDecision(w http.ResponseWriter, r *http.Request) (approvalDecision, bool) {
	var d approvalDecision
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil && !errors.Is(err, io.EOF) {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "the body is not {\"span\": \"once|1h|8h|7d|project|always\"}"})
		return d, false
	}
	switch d.Via {
	case "":
		d.Via = "web"
	case "web", "terminal":
	default:
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "via is web or terminal"})
		return d, false
	}
	return d, true
}

// decidedBy names who decided: you, or an unverified browser (plan 2).
func (s *Server) decidedBy(r *http.Request) string {
	if initiator, _ := s.launchOrigin(r); initiator == dashapi.InitiatorUnknown || initiator == "" {
		return "Unverified browser"
	}
	return "You"
}

// handleApprovalApprove serves POST /api/approvals/<id>/approve: the person
// approves a held request; it runs once, as asked, and its answer comes back
// to this caller alone. A span other than once also makes an exception.
func (s *Server) handleApprovalApprove(w http.ResponseWriter, r *http.Request, typed string) {
	if !s.requirePersonDecision(w, r, "approve a request Observer holds for a person") {
		return
	}
	d, ok := readApprovalDecision(w, r)
	if !ok {
		return
	}
	span, err := approvals.ParseSpan(d.Span)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	holds := s.liveHolds()
	id, err := s.resolveApproval(typed, holds)
	if err != nil {
		writeApprovalLookupError(w, err)
		return
	}
	var held dashapi.PendingLaunch
	for _, p := range holds {
		if p.ID == id {
			held = p
		}
	}
	if held.ID == "" {
		rec, _ := s.approvalsStore().Get(id)
		writeJSONStatus(w, http.StatusConflict, map[string]string{
			"error": "Request " + approvals.Short(id) + " is no longer waiting (" + approvals.StateLabel(rec.State) + ").",
			"code":  "approval_not_waiting",
		})
		return
	}
	if span.Lasting() {
		allowed, note := spansFor(held)
		offered := false
		for _, a := range allowed {
			offered = offered || a.ID == span
		}
		if !offered {
			if note == "" {
				note = "This request names no project, so it cannot be allowed for this project."
			}
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": note + " Choose another span, or approve it just this once.", "code": "span_not_offered"})
			return
		}
	}
	initiator, _ := s.launchOrigin(r)
	p, res, err := s.opts.PendingLaunches.Confirm(r.Context(), id, initiator)
	if err != nil {
		writePendingFailure(w, err)
		return
	}
	store := s.approvalsStore()
	rec := approvals.Record{
		ID: p.ID, Kind: p.Kind, KindLabel: p.KindLabel, Subject: p.Subject, Project: p.Project, What: p.What, Details: toApprovalDetails(p.Details),
		Agent: p.ParentSessionID, OpenedAt: p.CreatedAt, State: approvals.StateApproved, DecidedBy: s.decidedBy(r), Via: d.Via, Span: span,
		ResultStatus: res.Status,
	}
	if res.Status >= 400 {
		rec.State = approvals.StateFailed
	}
	var made *approvals.Exception
	// The span is the person's decision, made whatever this run answered
	// (History says when it failed).
	if span.Lasting() {
		e, err := store.AddException(approvals.Exception{
			Kind: p.Kind, KindLabel: p.KindLabel, Subject: p.Subject, Project: p.Project, Span: span, RequestID: p.ID, DecidedBy: rec.DecidedBy, Via: d.Via,
		})
		if err == nil {
			made = &e
			rec.ExceptionID = e.ID
		}
	}
	_ = store.Closed(rec)
	s.recordManageAudit(r, "approval_approve", "request="+p.ID+" what="+p.What+" span="+string(span)+" via="+d.Via)
	out := map[string]any{
		"state": rec.State, "state_label": approvals.StateLabel(rec.State), "request": heldItem(p),
		"result": approvalResult(res),
	}
	if made != nil {
		out["exception"] = exceptionView(*made, time.Now())
	}
	writeJSON(w, out)
}

// approvalResult is a replayed answer for the person: its status and body
// (JSON as JSON, anything else as text).
func approvalResult(res dashapi.PendingLaunchResult) map[string]any {
	status := res.Status
	if status == 0 {
		status = http.StatusOK
	}
	out := map[string]any{"status": status, "content_type": res.ContentType}
	if json.Valid(res.Body) {
		out["body"] = json.RawMessage(res.Body)
	} else {
		out["text"] = string(res.Body)
	}
	return out
}

// handleApprovalReject serves POST .../<id>/reject and .../<id>/dismiss: the
// held request is dropped, nothing runs. Reject says no; Dismiss takes it off
// Waiting. Both are the person's (an agent may not dispose of a request
// either way, plan D6).
func (s *Server) handleApprovalReject(w http.ResponseWriter, r *http.Request, typed, verb string) {
	if !s.requirePersonDecision(w, r, verb+" a request Observer holds for a person") {
		return
	}
	d, ok := readApprovalDecision(w, r)
	if !ok {
		return
	}
	holds := s.liveHolds()
	id, err := s.resolveApproval(typed, holds)
	if err != nil {
		writeApprovalLookupError(w, err)
		return
	}
	p, err := s.opts.PendingLaunches.Reject(id)
	if err != nil {
		writePendingFailure(w, err)
		return
	}
	state := approvals.StateRejected
	if verb == "dismiss" {
		state = approvals.StateDismissed
	}
	_ = s.approvalsStore().Closed(approvals.Record{
		ID: p.ID, Kind: p.Kind, KindLabel: p.KindLabel, Subject: p.Subject, What: p.What, Details: toApprovalDetails(p.Details),
		Agent: p.ParentSessionID, OpenedAt: p.CreatedAt, State: state, DecidedBy: s.decidedBy(r), Via: d.Via,
	})
	s.recordManageAudit(r, "approval_"+verb, "request="+p.ID+" what="+p.What+" via="+d.Via)
	writeJSON(w, map[string]any{"state": state, "state_label": approvals.StateLabel(state), "request": heldItem(p)})
}

// handleExceptionRemove serves POST /api/approvals/exceptions/<id>/remove.
func (s *Server) handleExceptionRemove(w http.ResponseWriter, r *http.Request, typed string) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !s.requirePersonDecision(w, r, "remove an exception") {
		return
	}
	e, err := s.approvalsStore().RemoveException(typed)
	if err != nil {
		if errors.Is(err, approvals.ErrNotFound) || errors.Is(err, approvals.ErrAmbiguous) || errors.Is(err, approvals.ErrTooShort) {
			writeApprovalLookupError(w, err)
			return
		}
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.recordManageAudit(r, "approval_exception_remove", "exception="+e.ID+" kind="+e.Kind)
	writeJSON(w, map[string]any{"removed": exceptionView(e, time.Now())})
}

// openInBrowserEvery bounds "Open in my browser" (plan 3.4: one open per 10
// s across all requests), so a page or an agent cannot flood the desktop.
const openInBrowserEvery = 10 * time.Second

var openInBrowserLast struct {
	sync.Mutex
	at time.Time
}

// handleApprovalsOpen serves POST /api/approvals/open-in-browser {"id"}: the
// daemon opens the Approvals page in the person's default browser. It
// decides nothing and preselects nothing, so the browser an agent started may
// ask for it; the address is this dashboard's own loopback address.
func (s *Server) handleApprovalsOpen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	if !requireJSONConfirm(w, r) {
		return
	}
	var b struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&b)
	fix := "Open it yourself: run `observer approvals open` in your own terminal, or open this page in your own browser."
	if s.opts.OpenBrowser == nil {
		writeJSONStatus(w, http.StatusNotImplemented, map[string]string{"error": "This daemon cannot open a browser.", "fix": fix})
		return
	}
	base, ok := loopbackBase(r.Host)
	if !ok {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "The page was not reached on a loopback address, so the daemon does not open it.", "fix": fix})
		return
	}
	target := base + "/approvals"
	if id := strings.TrimSpace(b.ID); id != "" {
		if !approvalIDShape(id) {
			writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "That is not a request id."})
			return
		}
		target += "?item=" + url.QueryEscape(id)
	}
	openInBrowserLast.Lock()
	wait := openInBrowserEvery - time.Since(openInBrowserLast.at)
	if wait > 0 {
		openInBrowserLast.Unlock()
		writeJSONStatus(w, http.StatusTooManyRequests, map[string]string{"error": "Your browser was opened a moment ago; look for it, or wait a few seconds.", "fix": fix})
		return
	}
	openInBrowserLast.at = time.Now()
	openInBrowserLast.Unlock()
	s.opts.OpenBrowser(target)
	writeJSON(w, map[string]any{"opened": true, "url": target})
}

// loopbackBase is http://<host:port> for a loopback Host header (an IP
// literal on loopback, or localhost), false for any other.
func loopbackBase(host string) (string, bool) {
	h, port, err := net.SplitHostPort(host)
	if err != nil || port == "" {
		return "", false
	}
	if h != "localhost" {
		ip := net.ParseIP(h)
		if ip == nil || !ip.IsLoopback() {
			return "", false
		}
	}
	return "http://" + host, true
}

// approvalIDShape reports whether s looks like a request id (a prefix and
// hex digits).
func approvalIDShape(s string) bool {
	rest, ok := strings.CutPrefix(s, approvals.PrefixHeld)
	if !ok {
		return false
	}
	if rest == "" || len(rest) > 32 {
		return false
	}
	for _, c := range rest {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
