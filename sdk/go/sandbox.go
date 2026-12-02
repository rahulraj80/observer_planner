package superbased

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// sandbox.go: sandboxes for your app (the SDK sandbox facility; the shared
// cases are sdk/contract/sandbox-cases.json).
//
// Run code your app or its model wrote in a sandbox, not on your machine:
//
//	sb := superbased.NewSandboxClient(superbased.SandboxOptions{})
//	box, err := sb.Create(ctx, superbased.CreateOptions{Profile: "py-data"})
//	_, err = box.WriteFiles(ctx, []superbased.SandboxFile{{Path: "main.py", Text: "print(6*7)"}})
//	r, err := box.Run(ctx, superbased.Argv("python3", "main.py"), superbased.RunOptions{})
//	err = box.RunStream(ctx, superbased.Code("print(1)", ""), superbased.RunOptions{}, func(ev superbased.RunEvent) {})
//	f, err := box.ReadFile(ctx, "out.txt", 0)
//	_, err = box.Stop(ctx)
//	one, err := sb.RunCode(ctx, "print(42)", superbased.RunCodeOptions{})
//
// Backend-neutral: a box is an id, a profile a name kept on the backend,
// isolation process, container, userspace_kernel or hw_vm, and the network
// none (the default) or internet. The machine's node runs it on the SandHold
// node it is connected to; the SandHold key never reaches the app.
//
// Auth: locally, a node-issued app token (sbat1_..., scope sdk:sandbox):
// ask for one with RequestAppToken, have a person approve it on the Observer
// dashboard (Terminals > Sandboxes > Apps), then pass it as AppToken or set
// SUPERBASED_APP_TOKEN. Online (Target "online"), the organization's
// /v1/sdk/sandbox with an SDK key holding sdk:sandbox.

// Sandbox wire constants.
const (
	SandboxAPIVersion   = 1
	AppTokenEnv         = "SUPERBASED_APP_TOKEN"
	SandboxLocalPrefix  = "/api/sdk/sandbox"
	SandboxOnlinePrefix = "/v1/sdk/sandbox"
	AppTokenPath        = "/api/sdk/app-token"
	SandboxScope        = "sdk:sandbox"
	defaultSandboxNode  = "http://127.0.0.1:8081"
)

// SandboxError is a refused or failed sandbox call. Status is 0 for a
// stream's error event or a transport failure.
type SandboxError struct {
	Code    string
	Status  int
	Message string
}

func (e *SandboxError) Error() string { return e.Message }

// SandboxOptions says where sandbox calls go. Empty fields come from the
// environment.
type SandboxOptions struct {
	Target   string // "local" (default) or "online"
	NodeURL  string // SUPERBASED_NODE_URL, else http://127.0.0.1:8081
	AppToken string // SUPERBASED_APP_TOKEN
	OrgURL   string // online: SUPERBASED_ORG_URL
	APIKey   string // online: SUPERBASED_API_KEY
	// Timeout bounds calls that are not runs (default 2 minutes).
	Timeout time.Duration
	HTTP    *http.Client
}

// CreateOptions is what a box is asked for; zero fields are not sent.
type CreateOptions struct {
	Profile      string
	MinIsolation string
	Network      string // "none" (default) or "internet"
	TTLSeconds   int
	RunID        string
}

// BoxInfo is a box as the node created it.
type BoxInfo struct {
	ID        string `json:"id"`
	Profile   string `json:"profile"`
	Isolation string `json:"isolation"`
	Network   string `json:"network"`
	ExpiresAt string `json:"expires_at"`
	RunID     string `json:"run_id"`
	Backend   string `json:"backend"`
}

// SandboxFile is one file to write: Text, or Bytes when set.
type SandboxFile struct {
	Path  string
	Text  string
	Bytes []byte
	Mode  int
}

// SandboxCommand is argv or code in a runtime; build it with Argv or Code.
type SandboxCommand struct {
	argv    []string
	code    string
	runtime string
}

// Argv is a command to run.
func Argv(argv ...string) SandboxCommand { return SandboxCommand{argv: argv} }

// Code is code to run in a runtime (python, node, bash, sh; "" is python).
func Code(code, runtime string) SandboxCommand { return SandboxCommand{code: code, runtime: runtime} }

// SandboxLimits are the limits an app may lower (0 is not sent).
type SandboxLimits struct {
	WallMS      int64
	OutputBytes int64
}

// RunOptions is how a run goes.
type RunOptions struct {
	Limits SandboxLimits
}

// RunResult is what a run ended with.
type RunResult struct {
	ExitCode        int              `json:"exit_code"`
	Outcome         string           `json:"outcome"`
	Stdout          string           `json:"stdout"`
	Stderr          string           `json:"stderr"`
	StdoutTruncated bool             `json:"stdout_truncated"`
	StderrTruncated bool             `json:"stderr_truncated"`
	Granted         map[string]int64 `json:"granted"`
	Used            map[string]int64 `json:"used"`
	ExecID          string           `json:"exec_id"`
	Detail          string           `json:"detail"`
}

// RunEvent is one event of a streamed run (Type stdout, stderr or exit).
type RunEvent struct {
	Type   string
	Data   string
	Result *RunResult
}

// FileContent is what a file read gives back.
type FileContent struct {
	Data      []byte
	Truncated bool
}

// AppTokenRequest is a pending app token, shown once.
type AppTokenRequest struct {
	AppID  string `json:"app_id"`
	Token  string `json:"token"`
	Status string `json:"status"`
}

// RunCodeOptions are the one-shot run's options.
type RunCodeOptions struct {
	CreateOptions
	Runtime string
	Files   []SandboxFile
	Limits  SandboxLimits
}

// SandboxClient talks to one target.
type SandboxClient struct{ o SandboxOptions }

// NewSandboxClient builds a client.
func NewSandboxClient(o SandboxOptions) *SandboxClient { return &SandboxClient{o: o} }

func envTrim(k string) string { return strings.TrimSpace(os.Getenv(k)) }

func (c *SandboxClient) node() string {
	n := c.o.NodeURL
	if n == "" {
		n = envTrim("SUPERBASED_NODE_URL")
	}
	if n == "" {
		n = defaultSandboxNode
	}
	return strings.TrimRight(n, "/")
}

func (c *SandboxClient) where() (base, prefix, auth string, err error) {
	if c.o.Target == "online" {
		org, key := c.o.OrgURL, c.o.APIKey
		if org == "" {
			org = envTrim("SUPERBASED_ORG_URL")
		}
		if key == "" {
			key = envTrim("SUPERBASED_API_KEY")
		}
		if org == "" || key == "" {
			return "", "", "", &SandboxError{Code: "no_target", Message: "Online sandboxes need SUPERBASED_ORG_URL and an SDK key with the sdk:sandbox scope."}
		}
		return strings.TrimRight(org, "/"), SandboxOnlinePrefix, key, nil
	}
	tok := c.o.AppToken
	if tok == "" {
		tok = envTrim(AppTokenEnv)
	}
	return c.node(), SandboxLocalPrefix, tok, nil
}

func (c *SandboxClient) httpClient() *http.Client {
	h := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if c.o.HTTP != nil {
		cp := *c.o.HTTP
		cp.CheckRedirect = h.CheckRedirect
		h = &cp
	}
	return h
}

func sandboxAnswerError(status int, raw []byte) *SandboxError {
	var env struct {
		Error   *string `json:"error"`
		Message string  `json:"message"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Error != nil {
		return &SandboxError{Code: *env.Error, Status: status, Message: env.Message}
	}
	msg := strings.TrimSpace(string(raw))
	if len(msg) > 500 {
		msg = msg[:500]
	}
	return &SandboxError{Code: fmt.Sprintf("http_%d", status), Status: status, Message: msg}
}

// send does one request; a 2xx answer's response is returned open.
func (c *SandboxClient) send(ctx context.Context, method, path string, body any, auth bool, base string, bounded bool) (*http.Response, context.CancelFunc, error) {
	b, _, tok, err := c.where()
	if err != nil && auth {
		return nil, nil, err
	}
	if base == "" {
		base = b
	}
	cancel := context.CancelFunc(func() {})
	if bounded {
		t := c.o.Timeout
		if t <= 0 {
			t = 2 * time.Minute
		}
		ctx, cancel = context.WithTimeout(ctx, t)
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			cancel()
			return nil, nil, err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		if tok == "" {
			cancel()
			return nil, nil, &SandboxError{Code: "unauthorized", Message: "This call needs an app token: ask for one with RequestAppToken and set " + AppTokenEnv + " once a person approved it."}
		}
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		cancel()
		return nil, nil, &SandboxError{Code: "transport", Message: "The sandbox call did not get an answer: " + err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		cancel()
		return nil, nil, sandboxAnswerError(resp.StatusCode, raw)
	}
	return resp, cancel, nil
}

func (c *SandboxClient) json(ctx context.Context, method, path string, body any, out any, bounded bool) error {
	resp, cancel, err := c.send(ctx, method, path, body, true, "", bounded)
	if err != nil {
		return err
	}
	defer cancel()
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return &SandboxError{Code: "transport", Message: "The sandbox answer was cut off: " + err.Error()}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &SandboxError{Code: "bad_answer", Status: resp.StatusCode, Message: "The sandbox answer is not JSON."}
	}
	return nil
}

func (c *SandboxClient) p(path string) string {
	_, prefix, _, _ := c.where()
	if prefix == "" {
		prefix = SandboxLocalPrefix
	}
	return prefix + path
}

func createWire(o CreateOptions) map[string]any {
	m := map[string]any{}
	if o.Profile != "" {
		m["profile"] = o.Profile
	}
	if o.MinIsolation != "" {
		m["min_isolation"] = o.MinIsolation
	}
	if o.Network != "" {
		m["network"] = o.Network
	}
	if o.TTLSeconds != 0 {
		m["ttl_seconds"] = o.TTLSeconds
	}
	if o.RunID != "" {
		m["run_id"] = o.RunID
	}
	return m
}

func filesWire(fs []SandboxFile) []map[string]any {
	out := make([]map[string]any, 0, len(fs))
	for _, f := range fs {
		m := map[string]any{"path": f.Path}
		if f.Bytes != nil {
			m["content_b64"] = base64.StdEncoding.EncodeToString(f.Bytes)
		} else {
			m["content"] = f.Text
		}
		if f.Mode != 0 {
			m["mode"] = f.Mode
		}
		out = append(out, m)
	}
	return out
}

func limitsWire(l SandboxLimits) map[string]any {
	m := map[string]any{}
	if l.WallMS > 0 {
		m["wall_ms"] = l.WallMS
	}
	if l.OutputBytes > 0 {
		m["output_bytes"] = l.OutputBytes
	}
	if len(m) == 0 {
		return nil
	}
	return m
}

func normalRun(r *RunResult) {
	if r.Granted == nil {
		r.Granted = map[string]int64{}
	}
	if r.Used == nil {
		r.Used = map[string]int64{}
	}
}

// RequestAppToken asks the machine for an app token (shown once; a person
// approves it on the dashboard).
func (c *SandboxClient) RequestAppToken(ctx context.Context, name string) (AppTokenRequest, error) {
	var out AppTokenRequest
	resp, cancel, err := c.send(ctx, http.MethodPost, AppTokenPath, map[string]any{"name": name, "scopes": []string{SandboxScope}}, false, c.node(), true)
	if err != nil {
		return out, err
	}
	defer cancel()
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return out, &SandboxError{Code: "bad_answer", Status: resp.StatusCode, Message: "The sandbox answer is not JSON."}
	}
	return out, nil
}

// Status answers where this app stands (its status, quota and usage).
func (c *SandboxClient) Status(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	err := c.json(ctx, http.MethodGet, c.p("/status"), nil, &out, true)
	return out, err
}

// Create creates a box.
func (c *SandboxClient) Create(ctx context.Context, o CreateOptions) (*Box, error) {
	var out struct {
		Box BoxInfo `json:"box"`
	}
	if err := c.json(ctx, http.MethodPost, c.p("/boxes"), createWire(o), &out, true); err != nil {
		return nil, err
	}
	return &Box{c: c, Info: out.Box}, nil
}

// Box is a handle on a box created earlier.
func (c *SandboxClient) Box(id string) *Box { return &Box{c: c, Info: BoxInfo{ID: id}} }

// RunCode runs one piece of code in a one-shot box (created, used and
// deleted by the node).
func (c *SandboxClient) RunCode(ctx context.Context, code string, o RunCodeOptions) (RunResult, error) {
	body := createWire(o.CreateOptions)
	body["code"] = code
	if o.Runtime != "" {
		body["runtime"] = o.Runtime
	}
	if len(o.Files) > 0 {
		body["files"] = filesWire(o.Files)
	}
	if l := limitsWire(o.Limits); l != nil {
		body["limits"] = l
	}
	var out struct {
		Result RunResult `json:"result"`
	}
	err := c.json(ctx, http.MethodPost, c.p("/run"), body, &out, false)
	normalRun(&out.Result)
	return out.Result, err
}

// Box is one sandbox: write files, run, read files, stop.
type Box struct {
	c    *SandboxClient
	Info BoxInfo
}

// ID is the box's id.
func (b *Box) ID() string { return b.Info.ID }

func (b *Box) path(rest string) string { return b.c.p("/boxes/" + url.PathEscape(b.Info.ID) + rest) }

// WriteFiles writes files into the box's workspace; answers how many.
func (b *Box) WriteFiles(ctx context.Context, files []SandboxFile) (int, error) {
	var out struct {
		Written int `json:"written"`
	}
	err := b.c.json(ctx, http.MethodPut, b.path("/files"), map[string]any{"files": filesWire(files)}, &out, true)
	return out.Written, err
}

// ReadFile reads a file out of the box (at most max bytes; 0 is the node's
// default).
func (b *Box) ReadFile(ctx context.Context, path string, max int) (FileContent, error) {
	q := url.Values{"path": {path}}
	if max > 0 {
		q.Set("max", fmt.Sprint(max))
	}
	var out struct {
		ContentB64 string `json:"content_b64"`
		Truncated  bool   `json:"truncated"`
	}
	if err := b.c.json(ctx, http.MethodGet, b.path("/files?"+q.Encode()), nil, &out, true); err != nil {
		return FileContent{}, err
	}
	data, err := base64.StdEncoding.DecodeString(out.ContentB64)
	if err != nil {
		return FileContent{}, &SandboxError{Code: "bad_answer", Message: "The file's content is not base64."}
	}
	return FileContent{Data: data, Truncated: out.Truncated}, nil
}

func execBody(cmd SandboxCommand, o RunOptions, stream bool) map[string]any {
	m := map[string]any{}
	if cmd.argv != nil {
		m["argv"] = cmd.argv
	} else {
		m["code"] = cmd.code
		if cmd.runtime != "" {
			m["runtime"] = cmd.runtime
		}
	}
	if stream {
		m["stream"] = true
	}
	if l := limitsWire(o.Limits); l != nil {
		m["limits"] = l
	}
	return m
}

// Run runs a command or code and answers the whole result.
func (b *Box) Run(ctx context.Context, cmd SandboxCommand, o RunOptions) (RunResult, error) {
	var out struct {
		Result RunResult `json:"result"`
	}
	err := b.c.json(ctx, http.MethodPost, b.path("/exec"), execBody(cmd, o, false), &out, false)
	normalRun(&out.Result)
	return out.Result, err
}

// RunStream runs a command or code, calling fn with each event as it comes,
// and answers the result (stdout and stderr filled from the events).
func (b *Box) RunStream(ctx context.Context, cmd SandboxCommand, o RunOptions, fn func(RunEvent)) (RunResult, error) {
	resp, cancel, err := b.c.send(ctx, http.MethodPost, b.path("/exec"), execBody(cmd, o, true), true, "", false)
	if err != nil {
		return RunResult{}, err
	}
	defer cancel()
	defer resp.Body.Close()
	var out, errb strings.Builder
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev struct {
			Type    string     `json:"type"`
			Data    string     `json:"data"`
			Result  *RunResult `json:"result"`
			Error   string     `json:"error"`
			Message string     `json:"message"`
		}
		if err := json.Unmarshal(line, &ev); err != nil {
			return RunResult{}, &SandboxError{Code: "bad_answer", Message: "A stream line is not JSON."}
		}
		switch ev.Type {
		case "stdout", "stderr":
			if ev.Type == "stdout" {
				out.WriteString(ev.Data)
			} else {
				errb.WriteString(ev.Data)
			}
			if fn != nil {
				fn(RunEvent{Type: ev.Type, Data: ev.Data})
			}
		case "exit":
			r := RunResult{}
			if ev.Result != nil {
				r = *ev.Result
			}
			normalRun(&r)
			if r.Stdout == "" {
				r.Stdout = out.String()
			}
			if r.Stderr == "" {
				r.Stderr = errb.String()
			}
			if fn != nil {
				fn(RunEvent{Type: "exit", Result: &r})
			}
			return r, nil
		case "error":
			code := ev.Error
			if code == "" {
				code = "error"
			}
			return RunResult{}, &SandboxError{Code: code, Message: ev.Message}
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, io.EOF) {
		return RunResult{}, &SandboxError{Code: "transport", Message: "The run's stream broke: " + err.Error()}
	}
	return RunResult{}, &SandboxError{Code: "stream_ended", Message: "The run's stream ended before its exit."}
}

// Stop deletes the box.
func (b *Box) Stop(ctx context.Context) (bool, error) {
	var out struct {
		Deleted bool `json:"deleted"`
	}
	err := b.c.json(ctx, http.MethodDelete, b.path(""), nil, &out, true)
	return out.Deleted, err
}
