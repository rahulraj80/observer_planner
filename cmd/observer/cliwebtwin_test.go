package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/testsupport/publictree"
	"github.com/marmutapp/superbased-observer/internal/webscan"
)

// loadWebSources reads one web app's sources for the scans.
func loadWebSources(t *testing.T, dir string) *webscan.Sources {
	t.Helper()
	w, err := webscan.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// cliwebtwin_test.go: the reverse of the T10 parity tests (T18, Rahul
// 2026-12-07: "anything that we do on console, we should also be able to do
// via the web UI"). Every `observer` verb has a web twin, a written
// exemption, or a counted TODO:
//
//   - a route verb (dashverbs.go, or a verb a webparity.go row names) has a
//     twin when the web app CALLS its route: web/src for the dashboard,
//     webcloud/src for the Observer Cloud console. The scan reads the
//     TypeScript sources, so a route only the CLI calls fails here;
//   - any other verb needs a cliWebTwins row: the page that does the same
//     thing (the page file must call the row's route), or an exemption of
//     an allowed kind, or a TODO (cliWebTwinTODOMax only shrinks);
//   - the generic callers (`observer api`, `org-console call`) are exempt
//     only while every route they can reach has a page or an exemption.

// webAppDirs are the sources the scans read, relative to this package.
const (
	dashWebSrc  = "../../web/src"
	cloudWebSrc = "../../webcloud/src"
	orgWebSrc   = "../../web2/src"
)

// cliLeaves walks the command tree and returns every leaf verb path (no
// subcommands), without the deprecated `observer observer` alias tree and
// cobra's own help/completion.
func cliLeaves(root *cobra.Command) []string {
	var out []string
	var walk func(c *cobra.Command, path string)
	walk = func(c *cobra.Command, path string) {
		for _, k := range c.Commands() {
			if k.Name() == "help" || k.Name() == "completion" || k.Deprecated != "" {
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
	walk(root, "")
	sort.Strings(out)
	return out
}

// verbRoutes maps every route verb to the routes the parity tables tie it
// to (a verb may serve several rows, e.g. a page's read and its save).
func verbRoutes() map[string][]string {
	out := map[string][]string{}
	for _, v := range dashVerbs {
		m, p := v.routePath()
		out[v.Path] = append(out[v.Path], m+" "+p)
	}
	for r, row := range dashboardWebParity {
		for _, v := range row.names() {
			out[v] = append(out[v], r)
		}
	}
	for r, row := range cloudPortalWebParity {
		if row.Verb != "" {
			out[row.Verb] = append(out[row.Verb], r)
		}
	}
	return out
}

// webAppFor picks the app that serves route.
func webAppFor(route string, dash, cloud *webscan.Sources) *webscan.Sources {
	if isCloudConsoleRoute(route) {
		return cloud
	}
	return dash
}

// routeVerbsTwinnedElsewhere are leaf verbs another parity test owns: the
// org console's route verbs, which TestEveryOrgConsoleVerbHasAWebTwin checks
// against web2 (orgconsole_parity_test.go adds them from its init, so a tree
// without the org console has none).
var routeVerbsTwinnedElsewhere = map[string]bool{}

// TestEveryCLIVerbHasAWebTwin: the T18 parity test of the `observer` tree
// (the org console has its own, TestEveryOrgConsoleVerbHasAWebTwin).
func TestEveryCLIVerbHasAWebTwin(t *testing.T) {
	dash := loadWebSources(t, dashWebSrc)
	cloud := loadWebSources(t, cloudWebSrc)
	// web2 is private-only, so a public tree has no org app to scan; the
	// org app's rows are checked on the private tree.
	var org *webscan.Sources
	if !publictree.In(publictree.RepoRoot(t)) {
		org = loadWebSources(t, orgWebSrc)
	}
	root := newRootCmd()
	leaves := cliLeaves(root)
	// About 1,000 with the org console's verbs, about 900 in the individual
	// edition's tree, which leaves the org console out.
	if len(leaves) < 800 {
		t.Fatalf("only %d leaf verbs; the walk would be vacuous", len(leaves))
	}
	routes := verbRoutes()
	isLeaf := map[string]bool{}
	todo := 0
	for _, v := range leaves {
		isLeaf[v] = true
		if routeVerbsTwinnedElsewhere[v] {
			continue // another parity test owns it (TestEveryOrgConsoleVerbHasAWebTwin)
		}
		if !strings.Contains(v, " ") && verbCompiledOut(v) {
			if cliWebTwins[v].TODO != "" {
				todo++ // the gap stands in every build that has the verb
			}
			continue // the compiled-out stand-in of a component this build leaves out (D-535)
		}
		row, hasRow := cliWebTwins[v]
		if hasRow {
			if msg := row.check(); msg != "" {
				t.Errorf("cliWebTwins[%q]: %s", v, msg)
				continue
			}
			switch {
			case row.TODO != "":
				todo++
			case row.Page != "":
				app := webAppFor(row.Route, dash, cloud)
				if row.App == "org" {
					if org == nil {
						continue // a public tree: no web2 to scan
					}
					app = org
				}
				if _, err := os.Stat(filepath.Join(app.Root, row.Page)); err != nil {
					t.Errorf("cliWebTwins[%q] names page %s, which does not exist under %s", v, row.Page, app.Root)
				} else if len(app.Callers(row.Route, "")) == 0 {
					t.Errorf("cliWebTwins[%q]: no file of %s calls %s, so page %s cannot", v, app.Root, row.Route, row.Page)
				}
			}
			continue
		}
		rs, isRouteVerb := routes[v]
		if !isRouteVerb {
			t.Errorf("`observer %s` has no web twin: add a cliWebTwins row (cliwebtwins.go) naming the page that does the same thing, or an exemption of an allowed kind", v)
			continue
		}
		called := false
		for _, r := range rs {
			if len(webAppFor(r, dash, cloud).Callers(r, "")) > 0 {
				called = true
				break
			}
		}
		if !called {
			t.Errorf("`observer %s` calls %v, which no web page calls: give the route a page, or add a cliWebTwins row", v, rs)
		}
	}
	for v, row := range cliWebTwins {
		switch {
		case isLeaf[v]:
		case verbCompiledOut(v):
			// A verb under a compiled-out stand-in is absent by design; its
			// TODO still counts toward the ratchet, which every build shares.
			if row.TODO != "" {
				todo++
			}
		default:
			t.Errorf("cliWebTwins row %q names no leaf verb of the command tree (stale row)", v)
		}
	}
	if todo != cliWebTwinTODOMax {
		t.Errorf("%d TODO rows, cliWebTwinTODOMax is %d: lower the ratchet when a twin lands, never raise it", todo, cliWebTwinTODOMax)
	}
}

// TestGenericCallersReachOnlyTwinnedRoutes: `observer api <method> <path>`
// is exempt as a generic caller only while every dashboard route it can
// reach that a verb names has a page; a route with no verb is a T10
// exemption (the SPA shell, an event stream, an ingest endpoint), so the
// browser or a program is its only caller by design.
func TestGenericCallersReachOnlyTwinnedRoutes(t *testing.T) {
	dash := loadWebSources(t, dashWebSrc)
	cloud := loadWebSources(t, cloudWebSrc)
	for r, row := range dashboardWebParity {
		if row.Verb == "" {
			if row.Exempt == "" {
				t.Errorf("dashboard route %q has neither a verb nor an exemption", r)
			}
			continue
		}
		if len(webAppFor(r, dash, cloud).Callers(r, "")) > 0 {
			continue
		}
		if routeTwinNoted(row.names()) {
			continue
		}
		t.Errorf("`observer api` reaches %s (verbs %v), which no web page calls: the generic-caller exemption needs a page for it", r, row.names())
	}
}

// routeTwinNoted reports whether one of a route's verbs has a cliWebTwins
// row (its page, its exemption or its TODO speaks for the route).
func routeTwinNoted(verbs []string) bool {
	for _, v := range verbs {
		if _, ok := cliWebTwins[v]; ok {
			return true
		}
	}
	return false
}

// TestCLIWebTwinRowsAreSound: each row sets exactly one of Page, Exempt,
// TODO; an exemption names an allowed kind; a page row names its route.
func TestCLIWebTwinRowsAreSound(t *testing.T) {
	for v, row := range cliWebTwins {
		if msg := row.check(); msg != "" {
			t.Errorf("cliWebTwins[%q]: %s", v, msg)
		}
	}
}

// isCloudConsoleRoute reports whether route is the Observer Cloud console's
// (webcloud): /portal, /connect or its root. cloudConsoleRoute says the same
// in cloudparity_test.go, which an sbo_omit_cloud_intelligence build leaves out.
func isCloudConsoleRoute(route string) bool {
	p := route
	if _, rest, ok := strings.Cut(route, " "); ok {
		p = rest
	}
	return strings.HasPrefix(p, "/portal") || strings.HasPrefix(p, "/connect") || p == "/{$}"
}
