package sdksandbox

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"

	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
)

// APIVersion is the wire version every answer carries.
const APIVersion = 1

// The network words a box may ask for. None is the default: a box with no
// profile reaches nothing unless the app asks for the internet; a box from a
// profile gets the profile's network (its hosts plus its linked secrets').
const (
	NetworkNone     = "none"
	NetworkInternet = "internet"
)

// Workspace is where a box's relative paths live on a backend that names no
// other (SandHold: /workspace, the box user's home).
const Workspace = "/workspace"

// Bounds of one request.
const (
	DefaultTTL     = 10 * time.Minute
	MinTTL         = time.Minute
	MaxTTL         = time.Hour
	MaxFiles       = 64
	MaxFileBytes   = 4 << 20
	MaxTotalBytes  = 16 << 20
	MaxReadBytes   = 4 << 20
	MaxPathBytes   = 256
	MaxArgv        = 256
	MaxCodeBytes   = 256 << 10
	DefaultWallMS  = 60_000
	MaxWallMS      = 10 * 60_000
	DefaultOutput  = 1 << 20
	MaxOutputBytes = 4 << 20
)

// The refusal codes (the error member of the envelope).
const (
	CodeBadRequest       = "bad_request"
	CodeBrowserRefused   = "browser_refused"
	CodeQuotaExceeded    = "quota_exceeded"
	CodeApprovalRequired = "approval_required"
	CodeConsentRequired  = "consent_required"
	CodeIsolationRefused = "isolation_refused"
	CodeExecRefused      = "exec_refused"
	CodeNotFound         = "not_found"
	CodeUnavailable      = "sandbox_unavailable"
	CodeBackendError     = "backend_error"
)

// Refusal is a refused call: an HTTP status, a closed code and one plain
// sentence (never a key, a token, code or output).
type Refusal struct {
	Status  int    `json:"-"`
	Code    string `json:"error"`
	Message string `json:"message"`
}

// Error makes a Refusal an error.
func (r *Refusal) Error() string { return r.Code + ": " + r.Message }

func refuse(status int, code, format string, a ...any) *Refusal {
	return &Refusal{Status: status, Code: code, Message: fmt.Sprintf(format, a...)}
}

// BadRequest is a 400 with a plain sentence.
func BadRequest(format string, a ...any) *Refusal {
	return refuse(400, CodeBadRequest, format, a...)
}

// CreateRequest is POST /boxes.
type CreateRequest struct {
	// Profile names a profile kept on the backend ("" = its default).
	Profile string `json:"profile,omitempty"`
	// MinIsolation is the weakest isolation class the app accepts
	// (process, container, userspace_kernel, hw_vm; "" = no floor of its
	// own).
	MinIsolation string `json:"min_isolation,omitempty"`
	// Network is none (the default) or internet.
	Network string `json:"network,omitempty"`
	// TTLSeconds is how long the box may live (default 600, 60..3600).
	TTLSeconds int `json:"ttl_seconds,omitempty"`
	// RunID names the app's run (labels and the ledger), optional.
	RunID string `json:"run_id,omitempty"`
}

// Box is a created box as the app sees it: its id and what it got, never a
// credential.
type Box struct {
	ID        string `json:"id"`
	Profile   string `json:"profile,omitempty"`
	Isolation string `json:"isolation,omitempty"`
	Network   string `json:"network"`
	ExpiresAt string `json:"expires_at,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Backend   string `json:"backend"`
}

// FileIn is one file to write: a path relative to the box's workspace and
// its content (text, or base64 in ContentB64).
type FileIn struct {
	Path       string `json:"path"`
	Content    string `json:"content,omitempty"`
	ContentB64 string `json:"content_b64,omitempty"`
	Mode       uint32 `json:"mode,omitempty"`
}

// WriteFilesRequest is PUT /boxes/{id}/files.
type WriteFilesRequest struct {
	Files []FileIn `json:"files"`
}

// ExecRequest is POST /boxes/{id}/exec: argv, or code in a runtime.
type ExecRequest struct {
	Argv    []string         `json:"argv,omitempty"`
	Code    string           `json:"code,omitempty"`
	Runtime string           `json:"runtime,omitempty"`
	Stream  bool             `json:"stream,omitempty"`
	Limits  map[string]int64 `json:"limits,omitempty"`
	// Env is extra environment for the command (names only checked here).
	Env map[string]string `json:"env,omitempty"`
}

// RunCodeRequest is POST /run: a one-shot box for one piece of code.
type RunCodeRequest struct {
	CreateRequest
	Code    string           `json:"code"`
	Runtime string           `json:"runtime,omitempty"`
	Files   []FileIn         `json:"files,omitempty"`
	Limits  map[string]int64 `json:"limits,omitempty"`
}

// ExecResult is what a run answers (the last event of a stream, or the
// whole body of a non-streamed run).
type ExecResult struct {
	ExitCode        int              `json:"exit_code"`
	Outcome         string           `json:"outcome"`
	Stdout          string           `json:"stdout,omitempty"`
	Stderr          string           `json:"stderr,omitempty"`
	StdoutTruncated bool             `json:"stdout_truncated,omitempty"`
	StderrTruncated bool             `json:"stderr_truncated,omitempty"`
	Granted         map[string]int64 `json:"granted,omitempty"`
	Used            map[string]int64 `json:"used,omitempty"`
	ExecID          string           `json:"exec_id,omitempty"`
	Detail          string           `json:"detail,omitempty"`
}

// The stream event types (one JSON object per line, NDJSON).
const (
	EventStdout = "stdout"
	EventStderr = "stderr"
	EventExit   = "exit"
	EventError  = "error"
)

// Event is one line of a streamed run.
type Event struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	// Result is set on the exit event.
	Result *ExecResult `json:"result,omitempty"`
	// Error and Message are set on an error event.
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
}

var (
	profileRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	runIDRE   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	envRE     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// Created is a checked CreateRequest.
type Created struct {
	Profile      string
	MinIsolation vocab.IsoClass
	Network      string
	TTL          time.Duration
	RunID        string
}

// CheckCreate checks and fills a create.
func CheckCreate(r CreateRequest) (Created, *Refusal) {
	out := Created{Profile: strings.TrimSpace(r.Profile), RunID: strings.TrimSpace(r.RunID)}
	if out.Profile != "" && !profileRE.MatchString(out.Profile) {
		return Created{}, BadRequest("The profile name %q is not 1 to 64 letters, digits or . _ - (starting with a letter or digit).", out.Profile)
	}
	if out.RunID != "" && !runIDRE.MatchString(out.RunID) {
		return Created{}, BadRequest("The run id is not 1 to 128 letters, digits or . _ : -.")
	}
	switch n := strings.ToLower(strings.TrimSpace(r.Network)); n {
	case "", NetworkNone:
		out.Network = NetworkNone
	case NetworkInternet:
		out.Network = NetworkInternet
	default:
		return Created{}, BadRequest("The network %q is not none or internet.", r.Network)
	}
	if m := strings.TrimSpace(r.MinIsolation); m != "" {
		c := vocab.IsoClass(m)
		if !c.Valid() || c == vocab.ClassNone {
			return Created{}, BadRequest("The isolation %q is not one of process, container, userspace_kernel or hw_vm.", m)
		}
		out.MinIsolation = c
	}
	switch {
	case r.TTLSeconds == 0:
		out.TTL = DefaultTTL
	case r.TTLSeconds < 0:
		return Created{}, BadRequest("The box lifetime cannot be negative.")
	default:
		out.TTL = time.Duration(r.TTLSeconds) * time.Second
		if out.TTL < MinTTL {
			out.TTL = MinTTL
		}
		if out.TTL > MaxTTL {
			out.TTL = MaxTTL
		}
	}
	return out, nil
}

// Floor is the isolation a box must get: the strongest of what the app
// asks, this machine's floor ([terminal.sandbox] min_isolation) and the
// organization's floor. "" means no floor.
func Floor(classes ...vocab.IsoClass) vocab.IsoClass {
	var best vocab.IsoClass
	for _, c := range classes {
		if c == "" || !c.Valid() || c == vocab.ClassNone {
			continue
		}
		if best == "" || c.Rank() > best.Rank() {
			best = c
		}
	}
	return best
}

// File is a checked file: the path in the box and its bytes.
type File struct {
	BoxPath string
	Mode    uint32
	Data    []byte
}

// BoxPath maps a path relative to the workspace onto the box. An absolute
// path, a path with .., an empty path or a path with a control character
// is refused.
func BoxPath(rel string) (string, *Refusal) {
	p := strings.TrimSpace(rel)
	switch {
	case p == "":
		return "", BadRequest("A file needs a path.")
	case len(p) > MaxPathBytes:
		return "", BadRequest("The path is longer than %d bytes.", MaxPathBytes)
	case strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\"):
		return "", BadRequest("The path %q is absolute; paths are relative to the box's workspace.", p)
	case strings.ContainsAny(p, "\\\x00") || strings.IndexFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0:
		return "", BadRequest("The path %q has a character a path in the box cannot hold.", p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return "", BadRequest("The path %q leaves the box's workspace.", p)
		}
	}
	clean := path.Clean(p)
	if clean == "." {
		return "", BadRequest("The path %q names the workspace itself, not a file.", p)
	}
	return Workspace + "/" + clean, nil
}

// CheckFiles checks a write: paths, counts and sizes. decode turns
// ContentB64 into bytes (the caller's base64 decoder).
func CheckFiles(in []FileIn, decode func(string) ([]byte, error)) ([]File, *Refusal) {
	if len(in) == 0 {
		return nil, BadRequest("Name at least one file to write.")
	}
	if len(in) > MaxFiles {
		return nil, BadRequest("%d files is more than the %d one call writes.", len(in), MaxFiles)
	}
	total := 0
	seen := map[string]bool{}
	out := make([]File, 0, len(in))
	for _, f := range in {
		bp, ref := BoxPath(f.Path)
		if ref != nil {
			return nil, ref
		}
		if seen[bp] {
			return nil, BadRequest("The path %q is named twice.", f.Path)
		}
		seen[bp] = true
		var data []byte
		switch {
		case f.ContentB64 != "" && f.Content != "":
			return nil, BadRequest("The file %q has both content and content_b64; send one.", f.Path)
		case f.ContentB64 != "":
			b, err := decode(f.ContentB64)
			if err != nil {
				return nil, BadRequest("The content_b64 of %q is not base64.", f.Path)
			}
			data = b
		default:
			data = []byte(f.Content)
		}
		if len(data) > MaxFileBytes {
			return nil, BadRequest("The file %q is %d bytes, over the %d bytes one file may hold.", f.Path, len(data), MaxFileBytes)
		}
		total += len(data)
		if total > MaxTotalBytes {
			return nil, BadRequest("The files are over the %d bytes one call writes.", MaxTotalBytes)
		}
		mode := f.Mode & 0o777
		if mode == 0 {
			mode = 0o644
		}
		out = append(out, File{BoxPath: bp, Mode: mode, Data: data})
	}
	return out, nil
}

// Runtime is how a runtime runs a code file.
type Runtime struct {
	File string
	Argv []string
}

// runtimes is the runtime table: the code is written to File in the
// workspace and run with Argv plus the file's path.
var runtimes = map[string]Runtime{
	"python": {File: ".sbo-run/main.py", Argv: []string{"python3"}},
	"node":   {File: ".sbo-run/main.js", Argv: []string{"node"}},
	"bash":   {File: ".sbo-run/main.sh", Argv: []string{"bash"}},
	"sh":     {File: ".sbo-run/main.sh", Argv: []string{"sh"}},
}

// DefaultRuntime is the runtime a code run without one uses.
const DefaultRuntime = "python"

// Runtimes returns the runtime names, sorted.
func Runtimes() []string { return []string{"bash", "node", "python", "sh"} }

// RuntimeFor returns a runtime's row.
func RuntimeFor(name string) (Runtime, *Refusal) {
	if name == "" {
		name = DefaultRuntime
	}
	r, ok := runtimes[name]
	if !ok {
		return Runtime{}, BadRequest("The runtime %q is not one of %s.", name, strings.Join(Runtimes(), ", "))
	}
	return r, nil
}

// Exec is a checked run.
type Exec struct {
	Argv    []string
	Code    []byte
	Runtime string
	Limits  map[string]int64
	Env     map[string]string
	Stream  bool
}

// The run limits an app may lower (the rest are the backend's).
const (
	LimitWallMS      = "wall_ms"
	LimitOutputBytes = "output_bytes"
)

// CheckExec checks a run: argv or code (not both), the runtime, the
// environment names and the limits (wall_ms and output_bytes, positive;
// lowered to the bounds; others refused).
func CheckExec(r ExecRequest) (Exec, *Refusal) {
	out := Exec{Stream: r.Stream, Runtime: r.Runtime}
	switch {
	case len(r.Argv) > 0 && r.Code != "":
		return Exec{}, BadRequest("A run takes argv or code, not both.")
	case len(r.Argv) == 0 && r.Code == "":
		return Exec{}, BadRequest("A run needs argv or code.")
	case len(r.Argv) > MaxArgv:
		return Exec{}, BadRequest("argv has %d words, over %d.", len(r.Argv), MaxArgv)
	case len(r.Code) > MaxCodeBytes:
		return Exec{}, BadRequest("The code is %d bytes, over %d.", len(r.Code), MaxCodeBytes)
	}
	if len(r.Argv) > 0 {
		n := 0
		for _, a := range r.Argv {
			n += len(a)
			if strings.ContainsRune(a, 0) {
				return Exec{}, BadRequest("An argv word holds a NUL byte.")
			}
		}
		if n > MaxCodeBytes {
			return Exec{}, BadRequest("argv is %d bytes, over %d.", n, MaxCodeBytes)
		}
		out.Argv = append([]string(nil), r.Argv...)
		out.Runtime = ""
	} else {
		if _, ref := RuntimeFor(r.Runtime); ref != nil {
			return Exec{}, ref
		}
		if out.Runtime == "" {
			out.Runtime = DefaultRuntime
		}
		out.Code = []byte(r.Code)
	}
	for k := range r.Env {
		if !envRE.MatchString(k) {
			return Exec{}, BadRequest("%q is not an environment variable name.", k)
		}
	}
	if len(r.Env) > 0 {
		out.Env = map[string]string{}
		for k, v := range r.Env {
			out.Env[k] = v
		}
	}
	lim, ref := CheckLimits(r.Limits)
	if ref != nil {
		return Exec{}, ref
	}
	out.Limits = lim
	return out, nil
}

// CheckLimits fills the two limits an app may set: each defaulted, lowered
// to its bound, and refused when not positive or unknown.
func CheckLimits(in map[string]int64) (map[string]int64, *Refusal) {
	out := map[string]int64{LimitWallMS: DefaultWallMS, LimitOutputBytes: DefaultOutput}
	bounds := map[string]int64{LimitWallMS: MaxWallMS, LimitOutputBytes: MaxOutputBytes}
	for k, v := range in {
		b, ok := bounds[k]
		if !ok {
			return nil, BadRequest("%q is not a limit an app sets (wall_ms or output_bytes).", k)
		}
		if v <= 0 {
			return nil, BadRequest("The limit %s must be a positive number.", k)
		}
		out[k] = min(v, b)
	}
	return out, nil
}

// Quota is one app's sandbox quota.
type Quota struct {
	BoxesAtOnce      int `json:"boxes_at_once"`
	RunsPerMinute    int `json:"runs_per_minute"`
	BoxMinutesPerDay int `json:"box_minutes_per_day"`
}

// DefaultQuota is what a newly approved app gets (the shared sb node has two
// CPUs: a couple of boxes, a run every two seconds, an hour a day).
var DefaultQuota = Quota{BoxesAtOnce: 2, RunsPerMinute: 30, BoxMinutesPerDay: 60}

// Fill puts the defaults into unset fields.
func (q Quota) Fill() Quota {
	if q.BoxesAtOnce <= 0 {
		q.BoxesAtOnce = DefaultQuota.BoxesAtOnce
	}
	if q.RunsPerMinute <= 0 {
		q.RunsPerMinute = DefaultQuota.RunsPerMinute
	}
	if q.BoxMinutesPerDay <= 0 {
		q.BoxMinutesPerDay = DefaultQuota.BoxMinutesPerDay
	}
	return q
}

// Usage is what an app is using now.
type Usage struct {
	OpenBoxes int
	// RunsLastMinute counts the runs started in the last 60 seconds.
	RunsLastMinute int
	// BoxMinutesToday counts the box-minutes reserved today (UTC).
	BoxMinutesToday int
}

// PlanBox decides a create against the quota: the box's lifetime, lowered
// to what is left of the day's box-minutes, or a refusal.
func (q Quota) PlanBox(app string, u Usage, ttl time.Duration) (time.Duration, *Refusal) {
	q = q.Fill()
	if u.OpenBoxes >= q.BoxesAtOnce {
		return 0, refuse(429, CodeQuotaExceeded, "The app %q already has %d boxes open, its limit. Delete one before you create another.", app, u.OpenBoxes)
	}
	left := q.BoxMinutesPerDay - u.BoxMinutesToday
	if left < int(MinTTL/time.Minute) {
		return 0, refuse(429, CodeQuotaExceeded, "The app %q has used %d of its %d box-minutes today. It can create boxes again tomorrow (UTC).", app, u.BoxMinutesToday, q.BoxMinutesPerDay)
	}
	if ttl > time.Duration(left)*time.Minute {
		ttl = time.Duration(left) * time.Minute
	}
	return ttl, nil
}

// CheckRun decides a run against the quota.
func (q Quota) CheckRun(app string, u Usage) *Refusal {
	q = q.Fill()
	if u.RunsLastMinute >= q.RunsPerMinute {
		return refuse(429, CodeQuotaExceeded, "The app %q started %d runs in the last minute, its limit. Wait a moment and try again.", app, u.RunsLastMinute)
	}
	return nil
}

// RunsInLastMinute counts the times within a minute before now and returns
// them, dropping older ones.
func RunsInLastMinute(times []time.Time, now time.Time) (int, []time.Time) {
	keep := times[:0]
	for _, t := range times {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	return len(keep), keep
}

// DefaultProfileKey names the backend's default profile in the ask rule.
const DefaultProfileKey = "(default)"

// ProfileKey is the ask rule's key of a profile.
func ProfileKey(profile string) string {
	if profile == "" {
		return DefaultProfileKey
	}
	return profile
}

// AskFirstRun is the ask rule (guard rule SDKSBX-ASK): an app's first run
// on a profile waits for a person to allow it on the dashboard. allowed are
// the profiles a person already allowed for the app.
func AskFirstRun(app, profile string, allowed []string) *Refusal {
	key := ProfileKey(profile)
	for _, p := range allowed {
		if p == key {
			return nil
		}
	}
	what, net := "the profile "+key, " Its boxes get the profile's network, with the hosts of the secrets it links."
	if key == DefaultProfileKey {
		what, net = "the default profile", ""
	}
	return refuse(409, CodeApprovalRequired, "The app %q has not run code in a sandbox on %s before. A person allows it once on the Observer dashboard (Terminals > Sandboxes > Apps).%s", app, what, net)
}

// The label keys every box carries, beside the backend's run label.
const (
	LabelApp    = "observer-app"
	LabelSDKRun = "observer-sdk-run"
	// RunPrefix starts the run label of every SDK box, so the node's
	// leftover sweep tells an app's box from a terminal's.
	RunPrefix = "sdk-"
)

// RunLabel is a box's run label: the SDK prefix, the app and a sequence.
func RunLabel(appID string, seq uint64) string {
	return fmt.Sprintf("%s%s-%d", RunPrefix, strings.TrimPrefix(appID, "app_"), seq)
}

// IsSDKRun reports whether a run label is an SDK box's.
func IsSDKRun(label string) bool { return strings.HasPrefix(label, RunPrefix) }

// Labels are the labels of a box (runKey is the backend's run label key).
func Labels(runKey, runLabel, appID, runID string) map[string]string {
	l := map[string]string{runKey: runLabel, LabelApp: appID}
	if runID != "" {
		l[LabelSDKRun] = runID
	}
	return l
}

// Tier is the network tier a network word asks for.
func Tier(network string) vocab.Tier {
	if network == NetworkInternet {
		return vocab.TierInternet
	}
	return vocab.TierNone
}
