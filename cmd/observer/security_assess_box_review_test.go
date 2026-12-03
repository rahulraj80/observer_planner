//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/llmwire"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	"github.com/marmutapp/superbased-observer/internal/secassess"
)

const (
	reviewNodeKey = "shk_test_review_node_key_01234567"
	// reviewRealKey is the model key the node holds. It must never appear in anything
	// this process sends to a box or reads back from it.
	reviewRealKey     = "nvapi-REALKEY-0123456789abcdefghijklmnopqrstuv"
	reviewPlaceholder = "sandhold-ph-0000aaaa1111bbbb"
)

// reviewNode is a scripted SandHold node that also plays the egress gateway: a box
// created from the review profile sees the placeholder, and the review script's
// request goes to the model's host with the real key put in. It records everything
// the daemon sent into a box and everything it read back.
type reviewNode struct {
	t   *testing.T
	srv *httptest.Server
	// model is the fake provider: it records the Authorization header it got.
	model *httptest.Server

	// keyMode is "placeholder" (the box sees the placeholder), "absent" (the profile
	// links no key) or "plain" (the box sees a real value).
	keyMode string
	// answers are the model's replies, in order; the last repeats.
	answers []modelAnswer

	mu        sync.Mutex
	boxes     map[string]bool
	deleted   []string
	templates []string
	cmds      []string
	uploads   map[string][]byte
	read      [][]byte
	modelAuth []string
	modelBody [][]byte
	refuse    bool
}

type modelAnswer struct {
	status int
	body   string
}

func newReviewNode(t *testing.T) *reviewNode {
	n := &reviewNode{t: t, boxes: map[string]bool{}, uploads: map[string][]byte{}, keyMode: "placeholder"}
	n.model = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		n.mu.Lock()
		n.modelAuth = append(n.modelAuth, r.Header.Get("Authorization"))
		n.modelBody = append(n.modelBody, b)
		i := len(n.modelBody) - 1
		a := n.answers[min(i, len(n.answers)-1)]
		n.mu.Unlock()
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
	}))
	n.srv = httptest.NewServer(http.HandlerFunc(n.serve))
	t.Cleanup(func() { n.srv.Close(); n.model.Close() })
	return n
}

func (n *reviewNode) serve(w http.ResponseWriter, r *http.Request) {
	js := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("X-API-Key") != reviewNodeKey {
		js(401, map[string]string{"error": "unauthorized"})
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/v1/sandboxes":
		var req sandhold.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if n.refuse {
			js(400, map[string]string{"error": "bad_request", "message": "refused"})
			return
		}
		id := fmt.Sprintf("sbx-%d", len(n.boxes)+len(n.deleted)+1)
		n.boxes[id] = true
		n.templates = append(n.templates, req.Template)
		js(201, map[string]any{
			"id": id, "state": "Running", "isolation": sandhold.TierVault, "network": sandhold.NetworkLimited, "allow": []string{"integrate.api.nvidia.com"},
			"metadata": req.Metadata, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	case r.Method == http.MethodGet && p == "/v1/sandboxes":
		js(200, map[string]any{"sandboxes": []any{}})
	case strings.HasPrefix(p, "/v1/profiles/"):
		name := strings.TrimPrefix(p, "/v1/profiles/")
		js(200, sandhold.Profile{
			Name: name, Setup: sandhold.ProfileSetup{Secrets: []string{"NVIDIA_API_KEY"}},
			SecretLinks: []sandhold.SecretLink{{Name: "NVIDIA_API_KEY", Hosts: []string{"integrate.api.nvidia.com"}, Bound: true}},
		})
	case strings.HasPrefix(p, "/v1/sandboxes/"):
		id, sub, _ := strings.Cut(strings.TrimPrefix(p, "/v1/sandboxes/"), "/")
		if !n.boxes[id] {
			js(404, map[string]string{"error": "not_found", "message": "no such sandbox"})
			return
		}
		switch {
		case sub == "" && r.Method == http.MethodDelete:
			delete(n.boxes, id)
			n.deleted = append(n.deleted, id)
			w.WriteHeader(204)
		case sub == "report":
			js(404, map[string]string{"error": "not_found", "message": "no report"})
		case sub == "files" && r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			n.uploads[r.URL.Query().Get("path")] = b
			w.WriteHeader(204)
		case sub == "files" && r.Method == http.MethodGet:
			p := r.URL.Query().Get("path")
			if strings.HasSuffix(p, "response.json") {
				if b, ok := n.uploads[p]; ok {
					n.read = append(n.read, b)
					_, _ = w.Write(b)
					return
				}
			}
			js(404, map[string]string{"error": "not_found", "message": "no file"})
		case sub == "exec" && r.Method == http.MethodPost:
			var body struct {
				Command string `json:"command"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			n.cmds = append(n.cmds, body.Command)
			w.Header().Set("Content-Type", "text/event-stream")
			ev := func(name string, v any) {
				b, _ := json.Marshal(v)
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
				w.(http.Flusher).Flush()
			}
			cmd := body.Command
			switch {
			case strings.Contains(cmd, `printf %s "$HOME"`):
				ev("stdout", map[string]string{"text": "/home/box"})
				ev("exit", map[string]int{"exitCode": 0})
			case strings.Contains(cmd, "'sha256sum'"):
				for path, b := range n.uploads {
					sum := sha256.Sum256(b)
					ev("stdout", map[string]string{"text": hex.EncodeToString(sum[:]) + "  " + path + "\n"})
				}
				ev("exit", map[string]int{"exitCode": 0})
			case strings.Contains(cmd, "observer-review"):
				n.runReviewScript(ev)
			default:
				ev("exit", map[string]int{"exitCode": 0})
			}
		default:
			w.WriteHeader(404)
		}
	default:
		w.WriteHeader(404)
	}
}

// runReviewScript plays the box running the review script and the gateway
// swapping the placeholder for the real key on the way out. n.mu is held.
func (n *reviewNode) runReviewScript(ev func(string, any)) {
	switch n.keyMode {
	case "absent":
		ev("stdout", map[string]string{"text": "observer-review key=absent\n"})
		ev("exit", map[string]int{"exitCode": 126})
		return
	case "plain":
		ev("stdout", map[string]string{"text": "observer-review key=not_placeholder\n"})
		ev("exit", map[string]int{"exitCode": 127})
		return
	}
	var request []byte
	for p, b := range n.uploads {
		if strings.HasSuffix(p, "request.json") {
			request = b
		}
	}
	// The box posts request.json with Authorization: Bearer <placeholder>; the
	// gateway puts the real key in for this host and re-sends it.
	req, _ := http.NewRequest(http.MethodPost, n.model.URL, strings.NewReader(string(request)))
	req.Header.Set("Authorization", "Bearer "+reviewRealKey)
	n.mu.Unlock()
	resp, err := http.DefaultClient.Do(req)
	n.mu.Lock()
	if err != nil {
		ev("stdout", map[string]string{"text": "observer-review http=000 curl=7\n"})
		ev("exit", map[string]int{"exitCode": 0})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	for p := range n.uploads {
		if strings.HasSuffix(p, "request.json") {
			n.uploads[strings.TrimSuffix(p, "request.json")+"response.json"] = b
		}
	}
	ev("stdout", map[string]string{"text": fmt.Sprintf("observer-review http=%d curl=0\n", resp.StatusCode)})
	ev("exit", map[string]int{"exitCode": 0})
}

func (n *reviewNode) state() (boxes, deleted int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.boxes), len(n.deleted)
}

// reviewRun makes a run over the scripted node and a project folder.
func reviewRun(t *testing.T, n *reviewNode, files map[string]string) (*assessBoxRun, string) {
	t.Helper()
	obs := t.TempDir()
	if err := os.Chmod(obs, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := sandhold.NewBox(n.srv.URL, reviewNodeKey)
	if err != nil {
		t.Fatal(err)
	}
	cred := sandboxremote.Credential{Provider: sandboxremote.VendorSandHold, Endpoint: n.srv.URL, Fields: map[string]string{"api_key": reviewNodeKey}}
	maker := &boxMaker{obsDir: obs, cfg: boxLimits{Provider: sandboxremote.VendorSandHold, DailyMinutes: 120, MaxRunMinutes: 30}, client: c, cred: cred, now: time.Now}
	w := &boxWire{cfg: config.Default()}
	r := &assessBoxRun{
		w: w, in: dashapi.BoxRunIn{RunID: "3fa9c2d17b0e4a56", Root: root, Steps: []string{"review"}, Nonce: "0123456789abcdef", ReviewModel: "nvidia:nvidia/nemotron-3.5-lightning-30b-a3b"},
		maker: maker, now: time.Now, witnessJSON: map[string][]byte{},
	}
	m, err := boxPlanManifest(context.Background(), root, w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.m = m
	r.scan, r.run, r.review = &boxScanState{}, &boxRunState{}, &boxReviewState{}
	return r, obs
}

const reviewGoodReply = `{"model":"nvidia/nemotron-3.5-lightning-30b-a3b","choices":[{"message":{"content":"{\"summary\":\"The handler evaluates request data.\",\"comments\":[{\"path\":\"app.py\",\"line\":2,\"severity\":\"high\",\"comment\":\"eval of request data runs attacker code; parse it instead.\"},{\"path\":\"ghost.py\",\"line\":1,\"severity\":\"high\",\"comment\":\"a file the model was never shown\"}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":812,"completion_tokens":96}}`

var reviewFiles = map[string]string{
	"app.py":                  "import flask\neval(flask.request.args['x'])\n",
	"lib/db.py":               "def q(c, n):\n    return c.execute('select * from t where n=' + n)\n",
	"README.md":               "# readme\n",
	"keys.py":                 "AWS_KEY = 'AKIAABCDEFGHIJKLMNOP'\nAWS_SECRET = 'wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY'\n",
	"node_modules/x/index.js": "module.exports = 1\n",
}

func TestReviewRunsInItsOwnBoxWithOnlyAPlaceholderAndKeepsTheSecretFileHome(t *testing.T) {
	n := newReviewNode(t)
	n.answers = []modelAnswer{{200, reviewGoodReply}}
	r, obs := reviewRun(t, n, reviewFiles)
	raw := r.runReview(context.Background())
	r.deleteAll(context.Background())
	if !raw.Ran || raw.EngineReason != "" || raw.Review == nil {
		t.Fatalf("%+v", raw)
	}
	rv := raw.Review
	if rv.Provider != "nvidia" || rv.Host != "integrate.api.nvidia.com" || rv.HTTP != 200 || !rv.KeyIsPlaceholder || !rv.Paid || rv.Free {
		t.Errorf("%+v", rv)
	}
	if rv.PromptTokens != 812 || rv.CompletionTokens != 96 || rv.Served != "nvidia/nemotron-3.5-lightning-30b-a3b" {
		t.Errorf("tokens: %+v", rv)
	}
	if len(rv.Comments) != 2 || rv.Summary == "" {
		t.Errorf("comments: %+v", rv.Comments)
	}
	// The files the model saw: the code, never the readme or the
	// file the detectors flag.
	var seen []string
	for _, s := range rv.Seen {
		seen = append(seen, s.Path)
	}
	if strings.Join(seen, ",") != "app.py,lib/db.py" {
		t.Errorf("seen: %v", seen)
	}
	if rv.Skipped[secassess.SkipWithheld] != 1 || rv.Skipped[secassess.SkipNotCode] != 1 {
		t.Errorf("skipped: %v", rv.Skipped)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	// The review box is made from the provider's review profile, and only one box was.
	if len(n.templates) != 1 || n.templates[0] != "assess-review-nvidia" {
		t.Errorf("templates: %v", n.templates)
	}
	// What this process sent into the box: the request file and the commands. The
	// real key is in none of them; the placeholder check is in the script.
	everything := strings.Join(n.cmds, "\n")
	for _, b := range n.uploads {
		everything += "\n" + string(b)
	}
	for _, b := range n.read {
		everything += "\n" + string(b)
	}
	if strings.Contains(everything, reviewRealKey) || strings.Contains(everything, "AKIAABCDEFGHIJKLMNOP") || strings.Contains(everything, "wJalrXUtnFEMI") {
		t.Errorf("a key or a flagged file's secret reached the box or came back:\n%s", everything)
	}
	if !strings.Contains(everything, "sandhold-ph-*") || !strings.Contains(everything, "https://integrate.api.nvidia.com/v1/chat/completions") {
		t.Errorf("the box's script:\n%s", everything)
	}
	// What went out of the gateway carried the real key (the node's swap).
	if len(n.modelAuth) != 1 || n.modelAuth[0] != "Bearer "+reviewRealKey {
		t.Errorf("the provider saw %v", n.modelAuth)
	}
	// The request the provider got holds the files and the fence, and nothing flagged.
	var sent struct {
		Model    string `json:"model"`
		Messages []struct{ Role, Content string }
	}
	if err := json.Unmarshal(n.modelBody[0], &sent); err != nil || sent.Model != "nvidia/nemotron-3.5-lightning-30b-a3b" || len(sent.Messages) != 2 {
		t.Fatalf("%v %+v", err, sent)
	}
	user := sent.Messages[1].Content
	for _, want := range []string{"<<< file \"app.py\"", "2| eval(flask.request.args['x'])", "<<< file \"lib/db.py\"", ">>> end [0123456789abcdef]"} {
		if !strings.Contains(user, want) {
			t.Errorf("the request lacks %q:\n%s", want, user)
		}
	}
	if strings.Contains(user, "keys.py") || strings.Contains(user, "node_modules") || strings.Contains(user, "README") {
		t.Errorf("a file that should not go was sent:\n%s", user)
	}
	// The box is gone and no record is left.
	if len(n.boxes) != 0 || len(n.deleted) != 1 {
		t.Errorf("boxes %d deleted %d", len(n.boxes), len(n.deleted))
	}
	if recs := hostedLoadRecords(obs); len(recs) != 0 {
		t.Errorf("records left: %+v", recs)
	}
}

func TestReviewStopsWhenTheBoxHoldsARealKeyOrNone(t *testing.T) {
	for mode, reason := range map[string]string{"plain": "key_not_placeholder", "absent": "key_absent"} {
		n := newReviewNode(t)
		n.keyMode = mode
		n.answers = []modelAnswer{{200, reviewGoodReply}}
		r, _ := reviewRun(t, n, reviewFiles)
		raw := r.runReview(context.Background())
		r.deleteAll(context.Background())
		if !raw.Ran || raw.EngineReason != reason || raw.Review == nil || raw.Review.KeyIsPlaceholder || len(raw.Review.Comments) != 0 {
			t.Errorf("%s: %+v", mode, raw)
		}
		n.mu.Lock()
		if len(n.modelAuth) != 0 {
			t.Errorf("%s: a request went to the provider: %v", mode, n.modelAuth)
		}
		n.mu.Unlock()
		if boxes, deleted := n.state(); boxes != 0 || deleted != 1 {
			t.Errorf("%s: boxes %d deleted %d", mode, boxes, deleted)
		}
	}
}

func TestReviewKeepsWhatTheHostRefusedAsAReason(t *testing.T) {
	for status, reason := range map[int]string{401: "model_key_refused", 429: "model_rate_limited", 503: "model_unavailable", 404: "model_bad_request"} {
		n := newReviewNode(t)
		n.answers = []modelAnswer{{status, `{"error":{"message":"no"}}`}}
		r, _ := reviewRun(t, n, reviewFiles)
		raw := r.runReview(context.Background())
		r.deleteAll(context.Background())
		if !raw.Ran || raw.EngineReason != reason || raw.Review == nil || raw.Review.HTTP != status || len(raw.Review.Comments) != 0 {
			t.Errorf("%d: %+v", status, raw)
		}
		if !raw.Review.KeyIsPlaceholder {
			t.Errorf("%d: the box did hold the placeholder", status)
		}
	}
	// A reply that is not a chat-completions document.
	n := newReviewNode(t)
	n.answers = []modelAnswer{{200, "<html>gateway</html>"}}
	r, _ := reviewRun(t, n, reviewFiles)
	if raw := r.runReview(context.Background()); raw.EngineReason != "model_unreadable" {
		t.Errorf("%+v", raw)
	}
	r.deleteAll(context.Background())
}

func TestReviewRetriesOnceInTheShapeTheHostAsksFor(t *testing.T) {
	n := newReviewNode(t)
	n.answers = []modelAnswer{
		{400, `{"error":{"type":"invalid_request_error","param":"max_tokens","code":"unsupported_parameter","message":"use max_completion_tokens"}}`},
		{200, reviewGoodReply},
	}
	r, _ := reviewRun(t, n, reviewFiles)
	raw := r.runReview(context.Background())
	r.deleteAll(context.Background())
	if raw.EngineReason != "" || raw.Review == nil || len(raw.Review.Comments) != 2 {
		t.Fatalf("%+v", raw)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.modelBody) != 2 || !strings.Contains(string(n.modelBody[0]), `"max_tokens"`) || !strings.Contains(string(n.modelBody[1]), `"max_completion_tokens"`) || strings.Contains(string(n.modelBody[1]), `"temperature"`) {
		t.Errorf("the two requests:\n%s\n%s", n.modelBody[0], n.modelBody[1])
	}
	// One box held both calls.
	if len(n.templates) != 1 {
		t.Errorf("templates: %v", n.templates)
	}
}

func TestReviewMakesNoBoxWhenNoFileQualifies(t *testing.T) {
	n := newReviewNode(t)
	n.answers = []modelAnswer{{200, reviewGoodReply}}
	r, _ := reviewRun(t, n, map[string]string{"README.md": "# x\n", "keys.py": "AWS_KEY = 'AKIAABCDEFGHIJKLMNOP'\nAWS_SECRET = 'wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY'\n"})
	raw := r.runReview(context.Background())
	if raw.Ran || raw.NotRunReason != "review_no_files" {
		t.Fatalf("%+v", raw)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.templates) != 0 || len(n.modelAuth) != 0 {
		t.Errorf("a box or a call was made for nothing: %v %v", n.templates, n.modelAuth)
	}
}

func TestReviewNeedsAKnownKeyedModelAndABox(t *testing.T) {
	n := newReviewNode(t)
	r, _ := reviewRun(t, n, reviewFiles)
	for _, m := range []string{"", "nvidia", "zen-free:big-pickle", "acme:x"} {
		r.in.ReviewModel = m
		if raw := r.runReview(context.Background()); raw.Ran || raw.NotRunReason != "review_no_model" {
			t.Errorf("%q: %+v", m, raw)
		}
	}
	r.in.ReviewModel = "nvidia:nvidia/x"
	n.refuse = true
	n.answers = []modelAnswer{{200, reviewGoodReply}}
	if raw := r.runReview(context.Background()); raw.Ran || raw.NotRunReason != "box_failed" || r.stop != "box_failed" {
		t.Errorf("a refused create: %+v stop %q", raw, r.stop)
	}
	// A run whose connection or upload failed says so, and makes no box.
	r.review.code = "upload_failed"
	if raw := r.runReview(context.Background()); raw.Ran || raw.NotRunReason != "upload_failed" {
		t.Errorf("%+v", raw)
	}
}

func TestReviewFlaggedAndWithheldPathsFollowEarlierSteps(t *testing.T) {
	n := newReviewNode(t)
	r, _ := reviewRun(t, n, reviewFiles)
	r.noteFindings("sast", dashapi.BoxStepRaw{Ran: true, Findings: []dashapi.BoxFinding{{Path: "lib/db.py"}}})
	r.noteFindings("secrets", dashapi.BoxStepRaw{Ran: true, Findings: []dashapi.BoxFinding{{Path: "app.py"}}})
	r.noteFindings("sca", dashapi.BoxStepRaw{Ran: false, Findings: []dashapi.BoxFinding{{Path: "README.md"}}})
	if !r.flagged["lib/db.py"] || !r.flagged["app.py"] || r.flagged["README.md"] || !r.withheld["app.py"] || r.withheld["lib/db.py"] {
		t.Errorf("flagged %v withheld %v", r.flagged, r.withheld)
	}
	prep, err := r.prepareReview(context.Background(), mustChoice(t, "nvidia:x"))
	if err != nil || len(prep.seen) != 1 || prep.seen[0].Path != "lib/db.py" || prep.skipped[secassess.SkipWithheld] < 1 {
		t.Fatalf("%v %+v", err, prep)
	}
}

func mustChoice(t *testing.T, s string) secassess.BoxReviewChoice {
	t.Helper()
	c, bad := secassess.BoxParseReviewModel(s)
	if bad != "" {
		t.Fatal(bad)
	}
	return c
}

func TestReviewFileReaderRefusesBinaryAndNonText(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if _, _, ok := readReviewFile(write("bin", append([]byte("ab"), 0, 1, 2)), 100); ok {
		t.Error("a binary file was read")
	}
	if _, _, ok := readReviewFile(write("latin", []byte{'a', 0xe9, 'b'}), 100); ok {
		t.Error("a non-UTF-8 file was read")
	}
	if _, _, ok := readReviewFile(write("empty", nil), 100); ok {
		t.Error("an empty file was read")
	}
	text, trunc, ok := readReviewFile(write("long", []byte(strings.Repeat("line of code\n", 20))), 50)
	if !ok || !trunc || len(text) > 50 || !strings.HasSuffix(text, "code") {
		t.Errorf("%q %v %v", text, trunc, ok)
	}
	if err := os.Symlink(filepath.Join(dir, "long"), filepath.Join(dir, "link")); err == nil {
		if _, _, ok := readReviewFile(filepath.Join(dir, "link"), 100); ok {
			t.Error("a symlink was followed")
		}
	}
}

func TestBoxReviewFactsReadKeysAndProfiles(t *testing.T) {
	secrets := []sandhold.Secret{
		{Name: "NVIDIA_API_KEY", Hosts: []string{"integrate.api.nvidia.com"}, Bound: true},
		{Name: "OPENAI_API_KEY"}, // plain
	}
	profs := []sandhold.Profile{{
		Name: "assess-review-nvidia", Setup: sandhold.ProfileSetup{Secrets: []string{"NVIDIA_API_KEY"}},
		SecretLinks: []sandhold.SecretLink{{Name: "NVIDIA_API_KEY", Hosts: []string{"integrate.api.nvidia.com"}, Bound: true}},
		Network:     &sandhold.ProfileNetwork{Allow: []string{"integrate.api.nvidia.com"}},
	}}
	got := boxReviewFacts(secrets, profs)
	nv := got["nvidia"]
	if !nv.SecretExists || !nv.SecretBound || len(nv.SecretHosts) != 1 || !nv.Profile.Exists || len(nv.Profile.Linked) != 1 || nv.Profile.Linked[0] != "NVIDIA_API_KEY" ||
		nv.Profile.Network != "limited" || len(nv.Profile.Hosts) != 1 {
		t.Errorf("nvidia: %+v", nv)
	}
	if oa := got["openai"]; !oa.SecretExists || oa.SecretBound || oa.Profile.Exists {
		t.Errorf("openai: %+v", oa)
	}
	if mi := got["mistral"]; mi.SecretExists || mi.Profile.Exists {
		t.Errorf("mistral: %+v", mi)
	}
	if _, free := got["zen-free"]; free {
		t.Error("a provider whose models a box cannot call has facts")
	}
}

// The review script posts to llmwire's chat route under each provider's API prefix.
func TestBoxReviewRouteIsLLMWiresChatPath(t *testing.T) {
	want := map[string]string{
		"nvidia": "/v1" + llmwire.ChatPath, "mistral": "/v1" + llmwire.ChatPath, "openai": "/v1" + llmwire.ChatPath,
		"openrouter": "/api/v1" + llmwire.ChatPath, "zen": "/zen/v1" + llmwire.ChatPath, "zen-free": "/zen/v1" + llmwire.ChatPath,
	}
	for _, p := range secassess.BoxReviewProviders() {
		if got := boxReviewRoute(p); got != want[p.ID] {
			t.Errorf("%s: route %q, want %q", p.ID, got, want[p.ID])
		}
		if !p.Free {
			if script, ok := secassess.BoxReviewScript(p.Host, boxReviewRoute(p), p.Secret); !ok || !strings.Contains(script, "https://"+p.Host+want[p.ID]) {
				t.Errorf("%s: the script does not post to the route: %v", p.ID, ok)
			}
		}
	}
	if len(want) != len(secassess.BoxReviewProviders()) {
		t.Errorf("a provider has no expected route: %d vs %d", len(want), len(secassess.BoxReviewProviders()))
	}
}
