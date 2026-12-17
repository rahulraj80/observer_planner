package secipc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"reflect"

	"github.com/marmutapp/superbased-observer/internal/hookctx"
	"github.com/marmutapp/superbased-observer/internal/localipc"
	"github.com/marmutapp/superbased-observer/internal/policy"
)

func TestEnsurePostureRoundTrip(t *testing.T) {
	if !localipc.Supported() {
		t.Skip("no owner-only IPC transport on this platform")
	}
	dir, err := os.MkdirTemp("", "secipcensure")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, ep, err := Listen(filepath.Join(dir, "security"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	allowed := filepath.Join(dir, "repo")
	failRoot := filepath.Join(dir, "fail-repo")
	var called []string
	go func() {
		_ = ServeWith(ctx, ln, nil, Options{
			AllowRoot: func(r string) bool { return r == allowed || r == failRoot },
			EnsurePosture: func(_ context.Context, r string) error {
				called = append(called, r)
				if r == failRoot {
					return errors.New("boom")
				}
				return nil
			},
		})
	}()

	if !AskEnsurePosture(ctx, ep, allowed, time.Second) {
		t.Fatalf("AskEnsurePosture(%q) = false, want true", allowed)
	}
	if AskEnsurePosture(ctx, ep, filepath.Join(dir, "denied"), time.Second) {
		t.Fatal("denied root returned true, want false")
	}
	if AskEnsurePosture(ctx, ep, "relative/path", time.Second) {
		t.Fatal("relative path returned true, want false")
	}
	if AskEnsurePosture(ctx, ep, failRoot, time.Second) {
		t.Fatal("failing handler returned true, want false")
	}
	if len(called) != 2 || called[0] != allowed || called[1] != failRoot {
		t.Fatalf("called = %v, want [%s %s]", called, allowed, failRoot)
	}
}


func TestQuickScanExtendedFormRoundTrip(t *testing.T) {
	if !localipc.Supported() {
		t.Skip("no owner-only IPC transport on this platform")
	}
	dir, err := os.MkdirTemp("", "secipcform")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	ln, ep, err := Listen(filepath.Join(dir, "security"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	var got hookctx.QuickScanRequest
	go func() {
		_ = Serve(ctx, ln, func(_ context.Context, req hookctx.QuickScanRequest) (hookctx.QuickScanResult, error) {
			got = req
			return hookctx.QuickScanResult{Verdict: policy.QuickScanClean}, nil
		})
	}()

	want := hookctx.QuickScanRequest{
		ProjectRoot: filepath.Join(dir, "repo"),
		Form: policy.GitWrite{
			Form:           policy.GitWriteRebase,
			RebaseContinue: true,
			Untracked:      true,
			AddPaths:       []string{"a.md", "b/c.go"},
		},
	}
	res, err := Ask(ctx, ep, want, time.Second)
	if err != nil || res.Verdict != policy.QuickScanClean {
		t.Fatalf("Ask = (%+v, %v), want clean", res, err)
	}
	if !got.Form.RebaseContinue || !got.Form.Untracked || !reflect.DeepEqual(got.Form.AddPaths, want.Form.AddPaths) {
		t.Fatalf("decoded form = %+v, want %+v", got.Form, want.Form)
	}
}
