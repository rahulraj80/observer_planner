package sdkapptoken

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

func mint(t *testing.T, seed byte) (string, App) {
	t.Helper()
	tok, app, err := Mint(bytes.NewReader(bytes.Repeat([]byte{seed}, 40)), "my-bot", []string{ScopeSandbox}, now)
	if err != nil {
		t.Fatal(err)
	}
	return tok, app
}

func TestMintKeepsOnlyTheHash(t *testing.T) {
	t.Parallel()
	tok, app := mint(t, 7)
	if !strings.HasPrefix(tok, Prefix) || app.Status != StatusPending || !strings.HasPrefix(app.ID, "app_") {
		t.Fatalf("token %q app %+v", tok, app)
	}
	if app.TokenHash != Hash(tok) || strings.Contains(app.TokenHash, tok) {
		t.Fatal("the record must hold the hash only")
	}
	if _, _, err := Mint(bytes.NewReader(nil), "x", []string{ScopeSandbox}, now); err == nil {
		t.Fatal("a short random source must fail")
	}
	if _, _, err := Mint(bytes.NewReader(make([]byte, 40)), "../bad", []string{ScopeSandbox}, now); err == nil {
		t.Fatal("a bad name must be refused")
	}
	if _, _, err := Mint(bytes.NewReader(make([]byte, 40)), "ok", []string{"sdk:admin"}, now); err == nil {
		t.Fatal("an unknown scope must be refused")
	}
}

func TestCheckTable(t *testing.T) {
	t.Parallel()
	tok, app := mint(t, 1)
	other, _ := mint(t, 2)
	cases := []struct {
		name   string
		status Status
		scopes []string
		token  string
		code   string
		http   int
	}{
		{"no token", StatusApproved, []string{ScopeSandbox}, "", CodeUnauthorized, 401},
		{"unknown token", StatusApproved, []string{ScopeSandbox}, other, CodeUnauthorized, 401},
		{"pending", StatusPending, []string{ScopeSandbox}, tok, CodeAppPending, 403},
		{"denied", StatusDenied, []string{ScopeSandbox}, tok, CodeAppDenied, 403},
		{"revoked", StatusRevoked, []string{ScopeSandbox}, tok, CodeAppRevoked, 403},
		{"no sdk:sandbox scope", StatusApproved, nil, tok, CodeInsufficientScope, 403},
		{"approved with the scope", StatusApproved, []string{ScopeSandbox}, tok, "", 0},
	}
	for _, tc := range cases {
		a := app
		a.Status, a.Scopes = tc.status, tc.scopes
		_, ref := Check([]App{a}, tc.token, ScopeSandbox)
		switch {
		case tc.code == "" && ref != nil:
			t.Errorf("%s: refused %+v", tc.name, ref)
		case tc.code != "" && (ref == nil || ref.Code != tc.code || ref.Status != tc.http):
			t.Errorf("%s: got %+v, want %s/%d", tc.name, ref, tc.code, tc.http)
		case ref != nil && (!strings.HasSuffix(ref.Message, ".") || strings.Contains(ref.Message, tok)):
			t.Errorf("%s: message %q is not a plain sentence without the token", tc.name, ref.Message)
		}
	}
}

func TestLifecycle(t *testing.T) {
	t.Parallel()
	s, err := Transition(StatusPending, EventApprove)
	if err != nil || s != StatusApproved {
		t.Fatal(s, err)
	}
	if s, err = Transition(s, EventRevoke); err != nil || s != StatusRevoked {
		t.Fatal(s, err)
	}
	for _, bad := range []struct {
		s  Status
		ev Event
	}{{StatusRevoked, EventApprove}, {StatusDenied, EventApprove}, {StatusApproved, EventApprove}, {StatusPending, EventRevoke}} {
		if _, err := Transition(bad.s, bad.ev); !errors.Is(err, ErrTransition) {
			t.Errorf("%s on %s: %v", bad.ev, bad.s, err)
		}
	}
}

func TestBearerAndPendingCap(t *testing.T) {
	t.Parallel()
	if Bearer("Bearer sbat1_abc") != "sbat1_abc" || Bearer("bearer  sbat1_x ") != "sbat1_x" || Bearer("Bearer sbk_x") != "" || Bearer("") != "" {
		t.Fatal("Bearer")
	}
	var apps []App
	for i := 0; i < PendingCap; i++ {
		apps = append(apps, App{Status: StatusPending})
	}
	if CanRequest(apps) == nil {
		t.Fatal("the pending cap must refuse")
	}
	if CanRequest(apps[1:]) != nil {
		t.Fatal("below the cap must pass")
	}
}
