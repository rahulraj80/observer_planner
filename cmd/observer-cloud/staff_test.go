package main

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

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

// T18 staff web twins: the reverse of TestStaffConsoleCLIParity (T18, Rahul
// 2026-12-07: "anything that we do on console, we should also be able to do
// via the web UI"). Every leaf verb of `observer-cloud staff`, `deletions`
// and `signer` has a web twin in the staff console (webcloud/src/staff), a
// written exemption, or a counted TODO. A route verb (a staffConsoleParity
// row) has its twin when the staff console calls its route, which this test
// finds by scanning the console's sources.

// staffWebTwin is one row for a verb that is not a staff route verb.
type staffWebTwin struct{ Page, Route, Exempt, TODO string }

// staffWebTwinTODOMax only shrinks.
const staffWebTwinTODOMax = 3

// staffWebTwins: the staff, deletions and signer verbs with no route row.
var staffWebTwins = map[string]staffWebTwin{
	"staff serve":                         {Exempt: "daemon: it is the staff console's own server"},
	"staff enrol":                         {Exempt: "trust: creates a staff member and prints the one-time code their first passkey is registered with; it is the staff console's trust root, run by the box operator with the staff database login, so a stolen staff session cannot mint staff members"},
	"staff revoke-credential":             {Exempt: "trust: the staff console's only recovery path for a lost or stolen passkey (it ends every session that passkey signed in); it must work when no passkey does, so it runs on the box with the staff database login"},
	"staff credentials":                   {TODO: "a read-only list of staff members' passkeys (ids, names, last use) for an admin in the staff console; needs a staff route (action staff.read) and a screen"},
	"deletions dry-run":                   {TODO: "a read-only 'what the driver would do now' view of one org deletion on the staff Deletions screen; needs a staff route"},
	"deletions resume":                    {TODO: "clearing a blocked deletion once its reason is fixed, from the staff Deletions screen (a write: fresh passkey, reason, staff_actions row); needs a staff route"},
	"signer document build":               {Exempt: "trust: builds and signs the availability document with the signer's key on the signer host; the staff console issues it through the signer (staff availability issue) and never holds the key"},
	"signer document keygen":              {Exempt: "trust: creates the document signer's private key on the signer host; a web path to it would defeat the signer's isolation"},
	"signer document public-key":          {Exempt: "trust: prints the document signer's public key on the signer host, for the verifiers' pin"},
	"signer document raise-floor history": {Exempt: "trust: reads the signer host's own floor history file, where the signer's state lives"},
	"signer document serve":               {Exempt: "daemon: the document signer's own process on its own socket"},
	"signer oidc build":                   {Exempt: "trust: builds the support OIDC issuer's signed key set on the signer host"},
	"signer oidc keygen":                  {Exempt: "trust: creates a support OIDC issuer signing key on the signer host"},
	"signer oidc promote":                 {Exempt: "trust: rotates the support OIDC issuer's current key on the signer host"},
	"signer oidc public-key":              {Exempt: "trust: prints a support OIDC issuer public key on the signer host"},
	"signer oidc retire":                  {Exempt: "trust: retires a support OIDC issuer key on the signer host"},
	"signer oidc serve":                   {Exempt: "daemon: the support OIDC signer's own process on its own socket"},
}

func staffLeaves(root *cobra.Command) []string {
	var out []string
	var walk func(c *cobra.Command, path string)
	walk = func(c *cobra.Command, path string) {
		for _, k := range c.Commands() {
			if k.Name() == "help" || k.Name() == "completion" {
				continue
			}
			p := strings.TrimSpace(path + " " + k.Name())
			if len(k.Commands()) == 0 {
				out = append(out, p)
				continue
			}
			walk(k, p)
		}
	}
	for _, top := range []string{"staff", "deletions", "signer"} {
		c, _, err := root.Find([]string{top})
		if err != nil || c == root {
			continue
		}
		walk(c, top)
	}
	sort.Strings(out)
	return out
}

// TestEveryStaffVerbHasAWebTwin: see the file comment.
func TestEveryStaffVerbHasAWebTwin(t *testing.T) {
	web, err := loadWebScan("../../webcloud/src/staff")
	if err != nil {
		t.Fatal(err)
	}
	routeOf := map[string][]string{}
	for r, row := range staffConsoleParity {
		if row.Verb != "" {
			routeOf[row.Verb] = append(routeOf[row.Verb], r)
		}
	}
	leaves := staffLeaves(newRootCmd())
	if len(leaves) < 20 {
		t.Fatalf("only %d staff verbs; the walk would be vacuous", len(leaves))
	}
	isLeaf := map[string]bool{}
	todo := 0
	for _, v := range leaves {
		isLeaf[v] = true
		if row, ok := staffWebTwins[v]; ok {
			set := 0
			for _, s := range []string{row.Page, row.Exempt, row.TODO} {
				if s != "" {
					set++
				}
			}
			if set != 1 {
				t.Errorf("staffWebTwins[%q]: set exactly one of Page, Exempt, TODO", v)
			}
			if row.TODO != "" {
				todo++
			}
			if row.Page != "" && len(web.Callers(row.Route, "/staff")) == 0 {
				t.Errorf("staffWebTwins[%q]: the staff console never calls %s", v, row.Route)
			}
			continue
		}
		rs, ok := routeOf[v]
		if !ok {
			t.Errorf("`observer-cloud %s` has no web twin: add a staffWebTwins row (the staff console screen, or an exemption)", v)
			continue
		}
		called := false
		for _, r := range rs {
			if strings.HasPrefix(webRoutePath(r), "/staff/auth/") || len(web.Callers(r, "/staff")) > 0 {
				called = true
			}
		}
		if !called {
			t.Errorf("`observer-cloud %s` calls %v, which no staff console screen calls", v, rs)
		}
	}
	for v := range staffWebTwins {
		if !isLeaf[v] {
			t.Errorf("staffWebTwins row %q names no verb (stale row)", v)
		}
	}
	if todo != staffWebTwinTODOMax {
		t.Errorf("%d TODO rows, staffWebTwinTODOMax is %d: lower it when a twin lands", todo, staffWebTwinTODOMax)
	}
}

// ---- T18 (Rahul 2026-12-07, "anything that we do on console, we should
// also be able to do via the web UI"): a static scan of a web app's
// TypeScript sources that answers whether the app calls a route. It accepts
// the ways the apps spell a call: the whole path as a literal, a template
// with the ids filled in, or a base constant plus the rest. Test files,
// declaration files and dev mocks do not count. (The private repo keeps this
// as internal/webscan.)

// webSources is one web app's non-test sources and the path literals in them.
type webSources struct {
	Root  string
	files map[string]string   // file -> content
	lits  map[string][]string // file -> normalized path literals
	all   map[string]bool     // every normalized path literal
}

// webPathLit captures a quoted or backtick string that starts like a path.
var webPathLit = regexp.MustCompile("[\"'`](/[A-Za-z0-9_][^\"'`\\s]*)")

// webTemplateHole is one ${...} of a template literal.
var webTemplateHole = regexp.MustCompile(`\$\{[^}]*\}`)

// routeHole is one {name} of a Go route pattern.
var routeHole = regexp.MustCompile(`\{[^}]*\}`)

// normWebPath turns a literal into the comparable form: holes as {}, no query.
func normWebPath(s string) string {
	s = webTemplateHole.ReplaceAllString(s, "{}")
	// A hole with a nested template (`${qs ? `?${qs}` : ""}`) ends the
	// capture inside the hole: keep the path before it.
	if i := strings.Index(s, "${"); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	return s
}

// loadWebScan reads dir (relative to this package) recursively.
func loadWebScan(dir string) (*webSources, error) {
	w := &webSources{Root: dir, files: map[string]string{}, lits: map[string][]string{}, all: map[string]bool{}}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		n := d.Name()
		if !(strings.HasSuffix(n, ".ts") || strings.HasSuffix(n, ".tsx")) ||
			strings.Contains(n, ".test.") || strings.HasPrefix(n, "devmock") || strings.HasSuffix(n, ".d.ts") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		w.files[rel] = string(b)
		for _, m := range webPathLit.FindAllStringSubmatch(string(b), -1) {
			l := normWebPath(m[1])
			w.lits[rel] = append(w.lits[rel], l)
			w.all[l] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(w.files) < 20 {
		return nil, fmt.Errorf("web scan: only %d source files under %s; the scan would be vacuous", len(w.files), dir)
	}
	return w, nil
}

// webRoutePath strips the method of "METHOD /path" and returns the path with
// every {name} as {}.
func webRoutePath(route string) string {
	p := route
	if _, rest, ok := strings.Cut(route, " "); ok && !strings.HasPrefix(route, "/") {
		p = rest
	}
	return routeHole.ReplaceAllString(p, "{}")
}

// Callers reports the files that call route (empty: none does). strip is a
// base prefix the app leaves out of its literals (the staff console's
// request("GET", "/api/log") is /staff/api/log).
func (w *webSources) Callers(route, strip string) []string {
	n := webRoutePath(route)
	if strip != "" {
		n = strings.TrimPrefix(n, strip)
	}
	var out []string
	subtree := strings.HasSuffix(n, "/")
	for f, lits := range w.lits {
		if w.fileCalls(f, lits, n, subtree) {
			out = append(out, f)
		}
	}
	return out
}

func (w *webSources) fileCalls(f string, lits []string, n string, subtree bool) bool {
	for _, l := range lits {
		l2 := strings.TrimSuffix(l, "/")
		n2 := strings.TrimSuffix(n, "/")
		switch {
		case l2 == n2:
			return true
		case subtree && strings.HasPrefix(l, n):
			// A bare subtree registration ("/api/session/") serves every
			// path under it.
			return true
		case strings.Contains(l2, "{}") && holeMatch(l2, n2):
			return true
		case strings.Count(l2, "/") >= 3 && strings.HasPrefix(n2, l2+"/"):
			// A base constant: the rest of the route's fixed segments must
			// be spelled in the same file, or as a quoted string in another
			// (a client that takes the action word as an argument).
			ok := true
			for _, seg := range strings.Split(strings.TrimPrefix(n2, l2), "/") {
				if seg == "" || seg == "{}" {
					continue
				}
				if !segSpelled(w.files[f], seg) && !w.quotedInImporter(f, seg) {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
	}
	return false
}

// holeMatch reports whether the literal lit (holes as {}) spells route n
// (holes as {}): segment by segment, a hole on either side matches anything.
func holeMatch(lit, n string) bool {
	a, b := strings.Split(lit, "/"), strings.Split(n, "/")
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] == b[i] || a[i] == "{}" || b[i] == "{}" {
			continue
		}
		// A segment with a hole inside ("{}.json") matches by its fixed parts.
		if strings.Contains(a[i], "{}") {
			re := regexp.QuoteMeta(a[i])
			re = strings.ReplaceAll(re, `\{\}`, `[^/]*`)
			if regexp.MustCompile("^" + re + "$").MatchString(b[i]) {
				continue
			}
		}
		return false
	}
	return true
}

// segSpelled reports whether src spells seg as a whole path segment or
// string: "/hold" inside "/holds" does not count.
func segSpelled(src, seg string) bool {
	re := regexp.MustCompile("[/\"'`]" + regexp.QuoteMeta(seg) + "([/\"'`?$]|$)")
	return re.MatchString(src)
}

// importRe captures an import specifier.
var importRe = regexp.MustCompile(`(?:from|import)\s*\(?\s*["']([^"']+)["']`)

// quotedInImporter reports whether seg is a quoted string in a file that
// imports f ("@/lib/x" or a relative "./x", resolved against the importer).
func (w *webSources) quotedInImporter(f, seg string) bool {
	mod := strings.TrimSuffix(strings.TrimSuffix(f, ".tsx"), ".ts")
	for g, c := range w.files {
		if g == f || !(strings.Contains(c, `"`+seg+`"`) || strings.Contains(c, "'"+seg+"'")) {
			continue
		}
		for _, m := range importRe.FindAllStringSubmatch(c, -1) {
			spec := strings.TrimSuffix(strings.TrimSuffix(m[1], ".tsx"), ".ts")
			switch {
			case strings.HasPrefix(spec, "@/"):
				spec = spec[2:]
			case strings.HasPrefix(spec, "."):
				spec = path.Join(path.Dir(g), spec)
			default:
				continue
			}
			if spec == mod || spec+"/index" == mod {
				return true
			}
		}
	}
	return false
}
