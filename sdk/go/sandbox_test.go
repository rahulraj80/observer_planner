package superbased

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// sandbox_test.go: sdk/contract/sandbox-cases.json through SandboxClient
// against a stub node (and once online).

type sbxCase struct {
	Name string `json:"name"`
	Call struct {
		Op      string         `json:"op"`
		Box     string         `json:"box"`
		Args    map[string]any `json:"args"`
		Options map[string]any `json:"options"`
	} `json:"call"`
	Request struct {
		Method string            `json:"method"`
		Path   string            `json:"path"`
		Query  map[string]string `json:"query"`
		Body   json.RawMessage   `json:"body"`
		NoAuth bool              `json:"no_auth"`
	} `json:"request"`
	Response struct {
		Status int               `json:"status"`
		Body   json.RawMessage   `json:"body"`
		NDJSON []json.RawMessage `json:"ndjson"`
	} `json:"response"`
	Expect struct {
		Result json.RawMessage  `json:"result"`
		Error  map[string]any   `json:"error"`
		Events []map[string]any `json:"events"`
	} `json:"expect"`
}

type sbxContract struct {
	Token  string    `json:"token"`
	Cases  []sbxCase `json:"cases"`
	Online struct {
		Case   string `json:"case"`
		Path   string `json:"path"`
		APIKey string `json:"api_key"`
	} `json:"online"`
}

func loadSandboxContract(t *testing.T) sbxContract {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(contractDir(), "sandbox-cases.json"))
	if err != nil {
		t.Skipf("sdk/contract is not present: %v", err)
	}
	var c sbxContract
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

type sbxSeen struct {
	method, path, rawQuery string
	header                 http.Header
	body                   []byte
}

func sbxStub(t *testing.T, c sbxCase, seen *sbxSeen) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*seen = sbxSeen{method: r.Method, path: r.URL.Path, rawQuery: r.URL.RawQuery, header: r.Header.Clone(), body: b}
		if c.Response.NDJSON != nil {
			w.Header().Set("Content-Type", "application/x-ndjson")
			w.WriteHeader(c.Response.Status)
			for _, l := range c.Response.NDJSON {
				w.Write(append(append([]byte{}, l...), '\n'))
			}
			return
		}
		var s string
		if json.Unmarshal(c.Response.Body, &s) == nil {
			w.WriteHeader(c.Response.Status)
			io.WriteString(w, s)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(c.Response.Status)
		w.Write(c.Response.Body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func argStr(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func argInt(m map[string]any, k string) int64  { f, _ := m[k].(float64); return int64(f) }

func argCreate(a map[string]any) CreateOptions {
	return CreateOptions{Profile: argStr(a, "profile"), MinIsolation: argStr(a, "minIsolation"), Network: argStr(a, "network"), TTLSeconds: int(argInt(a, "ttl")), RunID: argStr(a, "runId")}
}

func argLimits(v any) SandboxLimits {
	m, _ := v.(map[string]any)
	return SandboxLimits{WallMS: argInt(m, "wall_ms"), OutputBytes: argInt(m, "output_bytes")}
}

func argFiles(v any) []SandboxFile {
	list, _ := v.([]any)
	var out []SandboxFile
	for _, x := range list {
		m := x.(map[string]any)
		f := SandboxFile{Path: argStr(m, "path"), Text: argStr(m, "content")}
		if b, ok := m["bytes_b64"].(string); ok {
			f.Bytes, _ = base64.StdEncoding.DecodeString(b)
		}
		out = append(out, f)
	}
	return out
}

func argCmd(a map[string]any) SandboxCommand {
	if v, ok := a["argv"].([]any); ok {
		argv := make([]string, len(v))
		for i, s := range v {
			argv[i] = s.(string)
		}
		return Argv(argv...)
	}
	return Code(argStr(a, "code"), argStr(a, "runtime"))
}

// sbxPerform runs a case's call; answers the result (wire names), the error and the events.
func sbxPerform(ctx context.Context, cl *SandboxClient, c sbxCase) (any, error, []map[string]any) {
	a, o := c.Call.Args, c.Call.Options
	switch c.Call.Op {
	case "requestToken":
		r, err := cl.RequestAppToken(ctx, argStr(a, "name"))
		return r, err, nil
	case "status":
		r, err := cl.Status(ctx)
		if err != nil {
			return nil, err, nil
		}
		return map[string]any{"app_id": r["app_id"], "status": r["status"], "backend": r["backend"], "quota": r["quota"]}, nil, nil
	case "create":
		b, err := cl.Create(ctx, argCreate(a))
		if err != nil {
			return nil, err, nil
		}
		return b.Info, nil, nil
	case "writeFiles":
		n, err := cl.Box(c.Call.Box).WriteFiles(ctx, argFiles(a["files"]))
		return map[string]any{"written": n}, err, nil
	case "readFile":
		f, err := cl.Box(c.Call.Box).ReadFile(ctx, argStr(a, "path"), int(argInt(a, "max")))
		return map[string]any{"content_b64": base64.StdEncoding.EncodeToString(f.Data), "truncated": f.Truncated}, err, nil
	case "run":
		ro := RunOptions{Limits: argLimits(o["limits"])}
		if s, _ := o["stream"].(bool); s {
			var evs []map[string]any
			r, err := cl.Box(c.Call.Box).RunStream(ctx, argCmd(a), ro, func(ev RunEvent) {
				evs = append(evs, map[string]any{"type": ev.Type, "data": ev.Data})
			})
			return r, err, evs
		}
		r, err := cl.Box(c.Call.Box).Run(ctx, argCmd(a), ro)
		return r, err, nil
	case "stop":
		ok, err := cl.Box(c.Call.Box).Stop(ctx)
		return map[string]any{"deleted": ok}, err, nil
	case "runCode":
		r, err := cl.RunCode(ctx, argStr(a, "code"), RunCodeOptions{CreateOptions: argCreate(a), Runtime: argStr(a, "runtime"), Files: argFiles(a["files"]), Limits: argLimits(a["limits"])})
		return r, err, nil
	}
	panic("unknown op " + c.Call.Op)
}

// sbxNorm turns a value into its JSON form (wire names), keeping only want's keys.
func sbxNorm(t *testing.T, v any, want json.RawMessage) (got, exp map[string]any) {
	raw, _ := json.Marshal(v)
	json.Unmarshal(raw, &got)
	json.Unmarshal(want, &exp)
	for k := range got {
		if _, ok := exp[k]; !ok {
			delete(got, k)
		}
	}
	return got, exp
}

func TestSandboxContract(t *testing.T) {
	C := loadSandboxContract(t)
	for _, c := range C.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var seen sbxSeen
			srv := sbxStub(t, c, &seen)
			cl := NewSandboxClient(SandboxOptions{NodeURL: srv.URL, AppToken: C.Token})
			res, err, evs := sbxPerform(context.Background(), cl, c)
			if seen.method != c.Request.Method || seen.path != c.Request.Path {
				t.Fatalf("request %s %s, want %s %s", seen.method, seen.path, c.Request.Method, c.Request.Path)
			}
			if c.Request.Query != nil {
				q := map[string]string{}
				vals, _ := url.ParseQuery(seen.rawQuery)
				for k := range vals {
					q[k] = vals.Get(k)
				}
				if !reflect.DeepEqual(q, c.Request.Query) {
					t.Fatalf("query %v, want %v", q, c.Request.Query)
				}
			}
			if c.Request.Body != nil {
				var got, want any
				json.Unmarshal(seen.body, &got)
				json.Unmarshal(c.Request.Body, &want)
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("body %s, want %s", seen.body, c.Request.Body)
				}
			} else if len(seen.body) != 0 {
				t.Fatalf("body %s, want none", seen.body)
			}
			auth := seen.header.Get("Authorization")
			if c.Request.NoAuth && auth != "" || !c.Request.NoAuth && auth != "Bearer "+C.Token {
				t.Fatalf("auth %q", auth)
			}
			for _, h := range []string{"Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Dest", "Sec-Fetch-User"} {
				if seen.header.Get(h) != "" {
					t.Fatalf("sent %s", h)
				}
			}
			if c.Expect.Error != nil {
				var se *SandboxError
				if !errors.As(err, &se) {
					t.Fatalf("err %v, want %v", err, c.Expect.Error)
				}
				got := map[string]any{"code": se.Code, "status": float64(se.Status), "message": se.Message}
				if !reflect.DeepEqual(got, c.Expect.Error) {
					t.Fatalf("error %v, want %v", got, c.Expect.Error)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, want := sbxNorm(t, res, c.Expect.Result)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("result %v, want %v", got, want)
			}
			if c.Expect.Events != nil {
				g, _ := json.Marshal(evs)
				w, _ := json.Marshal(c.Expect.Events)
				if string(g) != string(w) {
					t.Fatalf("events %s, want %s", g, w)
				}
			}
		})
	}
}

func TestSandboxOnlineCreate(t *testing.T) {
	C := loadSandboxContract(t)
	var c sbxCase
	for _, x := range C.Cases {
		if x.Name == C.Online.Case {
			c = x
		}
	}
	var seen sbxSeen
	srv := sbxStub(t, c, &seen)
	cl := NewSandboxClient(SandboxOptions{Target: "online", OrgURL: srv.URL, APIKey: C.Online.APIKey})
	res, err, _ := sbxPerform(context.Background(), cl, c)
	if err != nil {
		t.Fatal(err)
	}
	if seen.path != C.Online.Path || seen.header.Get("Authorization") != "Bearer "+C.Online.APIKey {
		t.Fatalf("online request %s auth %q", seen.path, seen.header.Get("Authorization"))
	}
	if got, want := sbxNorm(t, res, c.Expect.Result); !reflect.DeepEqual(got, want) {
		t.Fatalf("result %v, want %v", got, want)
	}
}

func TestSandboxTokenFromEnv(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.Header.Get("Authorization") != "Bearer sbat1_env" {
			w.WriteHeader(401)
			return
		}
		w.WriteHeader(201)
		io.WriteString(w, `{"box":{"id":"sbx-env"}}`)
	}))
	defer srv.Close()
	t.Setenv("SUPERBASED_NODE_URL", srv.URL)
	t.Setenv(AppTokenEnv, "")
	_, err := NewSandboxClient(SandboxOptions{}).Create(context.Background(), CreateOptions{})
	var se *SandboxError
	if !errors.As(err, &se) || se.Code != "unauthorized" || hits != 0 {
		t.Fatalf("no token: %v hits %d", err, hits)
	}
	t.Setenv(AppTokenEnv, "sbat1_env")
	b, err := NewSandboxClient(SandboxOptions{}).Create(context.Background(), CreateOptions{})
	if err != nil || b.ID() != "sbx-env" {
		t.Fatalf("env token: %v", err)
	}
}
