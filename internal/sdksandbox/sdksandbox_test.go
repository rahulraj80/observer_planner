package sdksandbox

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
)

func TestCheckCreate(t *testing.T) {
	t.Parallel()
	c, ref := CheckCreate(CreateRequest{})
	if ref != nil || c.Network != NetworkNone || c.TTL != DefaultTTL || c.MinIsolation != "" {
		t.Fatalf("defaults: %+v %v", c, ref)
	}
	c, _ = CheckCreate(CreateRequest{TTLSeconds: 5})
	if c.TTL != MinTTL {
		t.Fatalf("ttl raised to the minimum: %v", c.TTL)
	}
	c, _ = CheckCreate(CreateRequest{TTLSeconds: 99999, Network: "Internet", MinIsolation: "hw_vm", Profile: "py-data"})
	if c.TTL != MaxTTL || c.Network != NetworkInternet || c.MinIsolation != vocab.ClassHWVM {
		t.Fatalf("clamped: %+v", c)
	}
	for _, bad := range []CreateRequest{
		{Network: "open"}, {MinIsolation: "none"}, {MinIsolation: "steel"}, {Profile: "../x"}, {RunID: "a b"}, {TTLSeconds: -1},
	} {
		if _, ref := CheckCreate(bad); ref == nil || ref.Status != 400 || !strings.HasSuffix(ref.Message, ".") {
			t.Errorf("%+v: %v", bad, ref)
		}
	}
}

func TestFloorIsTheStrongest(t *testing.T) {
	t.Parallel()
	if Floor("", vocab.ClassContainer, vocab.ClassProcess) != vocab.ClassContainer {
		t.Fatal("container wins over process")
	}
	if Floor(vocab.ClassProcess, "", vocab.ClassHWVM) != vocab.ClassHWVM {
		t.Fatal("the org's hw_vm wins")
	}
	if Floor("", vocab.ClassNone) != "" {
		t.Fatal("no floor")
	}
}

func TestBoxPathStaysInTheWorkspace(t *testing.T) {
	t.Parallel()
	ok := map[string]string{"a.py": "/workspace/a.py", "src/./x/y.txt": "/workspace/src/x/y.txt", "x/": "/workspace/x"}
	for in, want := range ok {
		if got, ref := BoxPath(in); ref != nil || got != want {
			t.Errorf("%q: %q %v", in, got, ref)
		}
	}
	for _, bad := range []string{"", "/etc/passwd", "../x", "a/../../b", "a/..", ".", "a\\b", "a\x00b", "a\nb", strings.Repeat("a", 300)} {
		if _, ref := BoxPath(bad); ref == nil {
			t.Errorf("%q passed", bad)
		}
	}
}

func TestCheckFilesBounds(t *testing.T) {
	t.Parallel()
	dec := base64.StdEncoding.DecodeString
	fs, ref := CheckFiles([]FileIn{{Path: "a.txt", Content: "hi"}, {Path: "b.bin", ContentB64: base64.StdEncoding.EncodeToString([]byte{0, 1})}}, dec)
	if ref != nil || len(fs) != 2 || string(fs[0].Data) != "hi" || fs[1].Data[1] != 1 || fs[0].Mode != 0o644 {
		t.Fatalf("%+v %v", fs, ref)
	}
	big := strings.Repeat("x", MaxFileBytes+1)
	many := make([]FileIn, MaxFiles+1)
	for i := range many {
		many[i] = FileIn{Path: "f" + string(rune('a'+i%26)) + strings.Repeat("x", i)}
	}
	for name, in := range map[string][]FileIn{
		"none": nil, "too many": many, "too big": {{Path: "a", Content: big}},
		"both": {{Path: "a", Content: "x", ContentB64: "eA=="}}, "bad b64": {{Path: "a", ContentB64: "!!"}},
		"twice": {{Path: "a"}, {Path: "./a"}}, "escape": {{Path: "../a"}},
	} {
		if _, ref := CheckFiles(in, dec); ref == nil {
			t.Errorf("%s passed", name)
		}
	}
}

func TestCheckExecAndLimits(t *testing.T) {
	t.Parallel()
	e, ref := CheckExec(ExecRequest{Code: "print(1)"})
	if ref != nil || e.Runtime != "python" || e.Limits[LimitWallMS] != DefaultWallMS || e.Limits[LimitOutputBytes] != DefaultOutput {
		t.Fatalf("%+v %v", e, ref)
	}
	e, _ = CheckExec(ExecRequest{Argv: []string{"ls"}, Limits: map[string]int64{LimitWallMS: 1 << 40}})
	if e.Limits[LimitWallMS] != MaxWallMS || e.Runtime != "" {
		t.Fatalf("wall clamped: %+v", e)
	}
	for name, r := range map[string]ExecRequest{
		"empty": {}, "both": {Argv: []string{"ls"}, Code: "x"}, "runtime": {Code: "x", Runtime: "ruby"},
		"limit name": {Argv: []string{"ls"}, Limits: map[string]int64{"cpu_ms": 1}}, "limit zero": {Argv: []string{"ls"}, Limits: map[string]int64{LimitWallMS: 0}},
		"env": {Argv: []string{"ls"}, Env: map[string]string{"A=B": "x"}}, "nul": {Argv: []string{"a\x00"}},
	} {
		if _, ref := CheckExec(r); ref == nil {
			t.Errorf("%s passed", name)
		}
	}
}

func TestQuotaRefusalsAreSentences(t *testing.T) {
	t.Parallel()
	q := Quota{}.Fill()
	if q != DefaultQuota {
		t.Fatalf("fill %+v", q)
	}
	if _, ref := q.PlanBox("bot", Usage{OpenBoxes: 2}, time.Minute); ref == nil || ref.Status != 429 || ref.Code != CodeQuotaExceeded || !strings.Contains(ref.Message, "Delete one") {
		t.Fatalf("boxes at once: %v", ref)
	}
	if _, ref := q.PlanBox("bot", Usage{BoxMinutesToday: 60}, time.Minute); ref == nil || !strings.Contains(ref.Message, "tomorrow") {
		t.Fatalf("box minutes: %v", ref)
	}
	ttl, ref := q.PlanBox("bot", Usage{BoxMinutesToday: 55}, time.Hour)
	if ref != nil || ttl != 5*time.Minute {
		t.Fatalf("ttl lowered to what is left: %v %v", ttl, ref)
	}
	if ref := q.CheckRun("bot", Usage{RunsLastMinute: 30}); ref == nil || !strings.Contains(ref.Message, "last minute") {
		t.Fatalf("runs per minute: %v", ref)
	}
	now := time.Now()
	n, keep := RunsInLastMinute([]time.Time{now.Add(-2 * time.Minute), now.Add(-10 * time.Second)}, now)
	if n != 1 || len(keep) != 1 {
		t.Fatal(n, keep)
	}
}

func TestAskFirstRunAndLabels(t *testing.T) {
	t.Parallel()
	if ref := AskFirstRun("bot", "py", nil); ref == nil || ref.Status != 409 || ref.Code != CodeApprovalRequired {
		t.Fatalf("%v", ref)
	}
	if AskFirstRun("bot", "py", []string{"py"}) != nil || AskFirstRun("bot", "", []string{DefaultProfileKey}) != nil {
		t.Fatal("an allowed profile runs")
	}
	if AskFirstRun("bot", "other", []string{"py"}) == nil {
		t.Fatal("another profile asks again")
	}
	l := RunLabel("app_00ff", 3)
	if l != "sdk-00ff-3" || !IsSDKRun(l) || IsSDKRun("run-1") {
		t.Fatal(l)
	}
	lab := Labels("observer-run", l, "app_00ff", "r1")
	if lab["observer-run"] != l || lab[LabelApp] != "app_00ff" || lab[LabelSDKRun] != "r1" {
		t.Fatal(lab)
	}
}
