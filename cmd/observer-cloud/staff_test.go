package main

import (
	"bytes"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/cloudserver/staffauth"
	"github.com/marmutapp/superbased-observer/internal/cloudserver/store"
)

// fakeEnroller records the one EnrolStaff call runStaffEnrol makes.
type fakeEnroller struct {
	calls int
	got   store.EnrolStaffInput
}

func (f *fakeEnroller) EnrolStaff(_ context.Context, in store.EnrolStaffInput) (store.StaffEnrolment, error) {
	f.calls++
	f.got = in
	id := in.StaffID
	if id == "" {
		id = "11111111-2222-4333-8444-555555555555"
	}
	return store.StaffEnrolment{
		Staff:     store.StaffUser{StaffID: id, DisplayName: "Ops One", Role: staffauth.RoleAdmin},
		RawCode:   "one-time-code-abc",
		ExpiresAt: in.Now.Add(30 * time.Minute),
	}, nil
}

func TestRunStaffEnrol(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		flags staffEnrolFlags
		ok    bool
	}{
		{"new admin", staffEnrolFlags{displayName: "Ops One", role: "admin", reason: "first staff member"}, true},
		{"existing member", staffEnrolFlags{staffID: "11111111-2222-4333-8444-555555555555", reason: "lost key"}, true},
		{"no name", staffEnrolFlags{role: "admin", reason: "r"}, false},
		{"unknown role", staffEnrolFlags{displayName: "A", role: "root", reason: "r"}, false},
		{"no reason", staffEnrolFlags{displayName: "A", role: "ops"}, false},
		{"staff id with a role", staffEnrolFlags{staffID: "x", role: "ops", reason: "r"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeEnroller{}
			var out bytes.Buffer
			err := runStaffEnrol(context.Background(), f, c.flags, now, &out)
			if (err == nil) != c.ok {
				t.Fatalf("err = %v, want ok=%v", err, c.ok)
			}
			if !c.ok {
				if f.calls != 0 {
					t.Fatal("an invalid enrolment reached the store")
				}
				return
			}
			if f.calls != 1 {
				t.Fatalf("EnrolStaff calls = %d", f.calls)
			}
			// The code is printed exactly once.
			if n := strings.Count(out.String(), "one-time-code-abc"); n != 1 {
				t.Fatalf("code printed %d times:\n%s", n, out.String())
			}
		})
	}
}

// staffParityRow is one staff console route's CLI answer (T10 web/CLI
// parity): the `observer-cloud` verb that does the same on the cloud box, a
// reasoned exemption, or a TODO (the screen has no verb yet).
type staffParityRow struct{ Verb, Exempt, TODO string }

// staffConsoleTODOMax is the ratchet: lower it when a verb lands.
const staffConsoleTODOMax = 13

// staffConsoleParity maps every staff console route (internal/cloudserver/api
// staff.go staffRoutes, plus the console shell staffconsole.go mounts).
var staffConsoleParity = map[string]staffParityRow{
	"POST /staff/auth/webauthn/register/begin":        {Exempt: "staff passkey registration (WebAuthn ceremony), browser only; `staff enrol` issues the enrolment"},
	"POST /staff/auth/webauthn/register/finish":       {Exempt: "staff passkey registration (WebAuthn ceremony), browser only"},
	"POST /staff/auth/webauthn/assert/begin":          {Exempt: "staff sign-in (WebAuthn ceremony), browser only"},
	"POST /staff/auth/webauthn/assert/finish":         {Exempt: "staff sign-in (WebAuthn ceremony), browser only"},
	"POST /staff/auth/logout":                         {Exempt: "ends the browser's staff session"},
	"GET /staff/api/me":                               {Exempt: "the browser staff session's own identity; the CLI runs as the operator on the cloud box"},
	"GET oidcissuer.SupportAuthorizePath":             {Exempt: "staff support sign-in into a customer org: an OIDC browser redirect with a passkey step"},
	"GET /staff/api/log":                              {TODO: "staff action log screen"},
	"GET /staff/api/availability":                     {TODO: "availability screen: list"},
	"PUT /staff/api/availability/{section}/{key}":     {TODO: "availability screen: set a row"},
	"DELETE /staff/api/availability/{section}/{key}":  {TODO: "availability screen: delete a row"},
	"GET /staff/api/availability/document":            {Verb: "signer document"},
	"GET /staff/api/availability/preview":             {TODO: "availability screen: preview the next document"},
	"POST /staff/api/availability/issue":              {TODO: "availability screen: issue the document"},
	"POST /staff/api/availability/issue/{id}/cancel":  {TODO: "availability screen: cancel an issue"},
	"GET /staff/api/deletions":                        {Verb: "deletions status"},
	"GET /staff/api/team-allowlist":                   {Verb: "staff team-allowlist list"},
	"POST /staff/api/team-allowlist":                  {Verb: "staff team-allowlist add"},
	"DELETE /staff/api/team-allowlist/{id}":           {Verb: "staff team-allowlist remove"},
	"GET /staff/api/features":                         {TODO: "features screen"},
	"GET /staff/api/orgs":                             {TODO: "orgs screen: list"},
	"GET /staff/api/orgs/{id}":                        {TODO: "orgs screen: one org"},
	"GET /staff/api/orgs/{id}/components":             {TODO: "orgs screen: an org's components"},
	"PUT /staff/api/orgs/{id}/components/{component}": {TODO: "orgs screen: set an org's component"},
	"GET /staff/api/assistant":                        {TODO: "setup assistant hosts screen"},
}

// staffConsoleRoutes reads staffRoutes' patterns from staff.go: every
// composite-literal field `pattern:`, resolving "METHOD " + a selector to its
// source text (the one pattern built from another package's constant).
func staffConsoleRoutes(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join("..", "..", "internal", "cloudserver", "api", "staff.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var resolve func(e ast.Expr) (string, bool)
	resolve = func(e ast.Expr) (string, bool) {
		switch v := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(v.Value)
			return s, err == nil
		case *ast.SelectorExpr:
			if x, ok := v.X.(*ast.Ident); ok {
				return x.Name + "." + v.Sel.Name, true
			}
		case *ast.BinaryExpr:
			l, lok := resolve(v.X)
			r, rok := resolve(v.Y)
			return l + r, lok && rok
		}
		return "", false
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "pattern" {
			return true
		}
		p, ok := resolve(kv.Value)
		if !ok {
			t.Errorf("%s: a staff route pattern this test cannot resolve", fset.Position(kv.Pos()))
			return true
		}
		out = append(out, p)
		return true
	})
	return out
}

// TestStaffConsoleCLIParity: every staff console route has an observer-cloud
// verb, a reasoned exemption, or a TODO row; the TODO list never grows.
func TestStaffConsoleCLIParity(t *testing.T) {
	routes := staffConsoleRoutes(t)
	if len(routes) < 15 {
		t.Fatalf("only %d staff routes found; the walk would be vacuous", len(routes))
	}
	root := newRootCmd()
	seen := map[string]bool{}
	todo := 0
	for _, r := range routes {
		seen[r] = true
		p, ok := staffConsoleParity[r]
		if !ok {
			t.Errorf("staff console route %q has no CLI verb: add one, or a reasoned exemption", r)
			continue
		}
		set := 0
		for _, v := range []string{p.Verb, p.Exempt, p.TODO} {
			if strings.TrimSpace(v) != "" {
				set++
			}
		}
		if set != 1 {
			t.Errorf("row %q must set exactly one of Verb, Exempt, TODO", r)
		}
		if p.Verb != "" {
			c, rest, err := root.Find(strings.Fields(p.Verb))
			if err != nil || c == root || len(rest) != 0 || !strings.HasSuffix(c.CommandPath(), p.Verb) {
				t.Errorf("row %q names `observer-cloud %s`, which is not in the command tree", r, p.Verb)
			}
		}
		if p.TODO != "" {
			todo++
		}
	}
	for r := range staffConsoleParity {
		if !seen[r] {
			t.Errorf("row %q names a route staff.go does not register (stale row)", r)
		}
	}
	if todo != staffConsoleTODOMax {
		t.Errorf("%d TODO rows, staffConsoleTODOMax is %d: lower it when a verb lands, never raise it", todo, staffConsoleTODOMax)
	}
}
