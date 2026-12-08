package policy

import (
	"strings"
)

// The Observer CLI's named verbs for the local dashboard's routes (T10b, web/CLI
// parity: cmd/observer dashverbs*.go) are another way to send the request the
// guard judges when it is a curl line. The guard's route rules (R-165's
// guardGrantRoutes, R-167's sandboxAllowRoutes, R-168's agentLaunchRoutes) read
// an HTTP client command, so a verb that sends the same request through the
// daemon would be a way round them: the daemon's routes check no caller of
// their own for these (the guard is the only check).
//
// Two forms are read as the curl line they send:
//
//   - `observer api <method> <path> [--data X]`, the generic caller: judged by
//     its route, whatever the route is, so a route added later is covered
//     with no row;
//   - a named verb in observerRouteVerbs (one row per verb whose route a rule
//     above guards): the same, with the method and route the verb declares.
//
// Both are judged by the same route matchers as the curl line (matchHTTPViews),
// so the verdict is the route's, body narrowing included (--data is the body).
// The rows are data only: no verdict, no description. cmd/observer's
// TestEveryDashVerbIsAsGuardedAsItsRoute (dashverbs_guard_test.go) compares, for every dashVerb, the
// guard's verdict on the verb line with its verdict on curl to the route, so a
// verb on a guarded route with no row here fails there.

// observerRouteVerb is an Observer CLI verb that sends one dashboard route.
type observerRouteVerb struct {
	// path is the verb's subcommand path.
	path []string
	// method and route are what the verb sends; "{name}" segments are the
	// verb's positional arguments.
	method, route string
}

// observerRouteVerbs are the named verbs whose route a guard rule reads.
var observerRouteVerbs = []observerRouteVerb{
	{path: []string{"sdk", "apps", "approve"}, method: "POST", route: "/api/sdk/apps/{id}/approve"},                                         // R-165/deny
	{path: []string{"sdk", "apps", "deny"}, method: "POST", route: "/api/sdk/apps/{id}/deny"},                                               // R-165/deny
	{path: []string{"sdk", "apps", "revoke"}, method: "POST", route: "/api/sdk/apps/{id}/revoke"},                                           // R-165/deny
	{path: []string{"sdk", "apps", "allow"}, method: "POST", route: "/api/sdk/apps/{id}/allow"},                                             // R-165/deny
	{path: []string{"sdk", "apps", "consent"}, method: "POST", route: "/api/sdk/apps/{id}/consent"},                                         // R-165/deny
	{path: []string{"sdk", "apps", "rm"}, method: "DELETE", route: "/api/sdk/apps/{id}"},                                                    // R-165/deny
	{path: []string{"security", "scan", "reach", "run"}, method: "POST", route: "/api/security/reach/go-source/run"},                        // R-165/deny
	{path: []string{"security", "fix", "launch"}, method: "POST", route: "/api/security/fix/launch"},                                        // R-168/ask
	{path: []string{"guard", "cloud", "set"}, method: "PUT", route: "/api/guard/cloud"},                                                     // R-165/deny
	{path: []string{"guard", "policy", "set"}, method: "PUT", route: "/api/guard/policy"},                                                   // R-165/deny
	{path: []string{"guard", "policy", "set-project"}, method: "PUT", route: "/api/guard/policy/project"},                                   // R-165/deny
	{path: []string{"guard", "policy", "backup", "restore"}, method: "POST", route: "/api/guard/policy/backup"},                             // R-165/deny
	{path: []string{"sandbox", "refusal-allow"}, method: "PUT", route: "/api/sandbox/refusals/allow"},                                       // R-167/deny
	{path: []string{"terminals", "first-launch", "consent"}, method: "POST", route: "/api/terminal/first-launch"},                           // R-165/deny
	{path: []string{"terminals", "installs", "forget"}, method: "POST", route: "/api/terminal/installs/forget"},                             // R-165/deny
	{path: []string{"terminals", "policy", "set"}, method: "PUT", route: "/api/terminal/policy"},                                            // R-165/deny
	{path: []string{"terminals", "tool-paths", "set"}, method: "PUT", route: "/api/launch/tool-paths"},                                      // R-165/deny
	{path: []string{"terminals", "ssh-profiles", "set"}, method: "PUT", route: "/api/terminal/ssh/profiles"},                                // R-165/deny
	{path: []string{"sandbox", "strace", "set"}, method: "POST", route: "/api/terminal/sandbox/ptrace-seize"},                               // R-165/deny
	{path: []string{"sandbox", "readopt-end"}, method: "POST", route: "/api/terminal/sandbox/readopt/end"},                                  // R-165/deny
	{path: []string{"sandbox", "hosted", "key-source"}, method: "POST", route: "/api/terminal/sandbox/hosted/key-sources"},                  // R-165/deny
	{path: []string{"sandbox", "returns", "branch"}, method: "POST", route: "/api/terminal/sandbox/returns/branch"},                         // R-165/deny
	{path: []string{"sandbox", "returns", "remove-diff"}, method: "POST", route: "/api/terminal/sandbox/returns/remove-diff"},               // R-165/deny
	{path: []string{"sandbox", "returns", "remove-copy"}, method: "POST", route: "/api/terminal/sandbox/returns/remove-copy"},               // R-165/deny
	{path: []string{"sandbox", "returns", "remove-safe-copies"}, method: "POST", route: "/api/terminal/sandbox/returns/remove-safe-copies"}, // R-165/deny
	{path: []string{"sandbox", "sandhold", "connect-cancel"}, method: "POST", route: "/api/terminal/sandbox/sandhold/connect/cancel"},       // R-165/deny
	{path: []string{"update", "auto-apply", "set"}, method: "PUT", route: "/api/update/auto-apply"},                                         // R-165/deny
	{path: []string{"session", "launch"}, method: "POST", route: "/api/session/{id}/launch"},                                                // R-168/ask
	{path: []string{"session", "resume"}, method: "POST", route: "/api/session/{id}/resume"},                                                // R-168/ask
	{path: []string{"config", "backup", "restore"}, method: "POST", route: "/api/config/backup"},                                            // R-165/deny
	{path: []string{"sandbox", "config", "set"}, method: "PUT", route: "/api/terminal/sandbox/config"},                                      // R-165 and R-167 read the body (--data)
}

// observerRouteHost is the loopback address the synthesised curl line names;
// any loopback spelling reads as this machine's dashboard.
const observerRouteHost = "http://127.0.0.1:8820"

// apiMethods are the methods `observer api` takes.
var apiMethods = setOf("GET", "POST", "PUT", "PATCH", "DELETE")

// routeView is one HTTP client command an Observer CLI line sends: a
// synthesised curl line, and how the verdict names it.
type routeView struct {
	cmd *Command
	via string
}

// observerRouteViews returns the curl lines an Observer CLI command line
// sends to the local dashboard (see above), nil when it is neither form.
func observerRouteViews(cmd *Command) []routeView {
	args, ok := observerArgs(cmd)
	if !ok || helpOnly(args) {
		return nil
	}
	var views []routeView
	data, hasData := observerDataFlag(args)
	if cobraReachesPath(args, []string{"api"}) {
		views = append(views, observerAPIViews(cmd, args, data, hasData)...)
	}
	for _, v := range observerRouteVerbs {
		if !cobraReachesPath(args, v.path) {
			continue
		}
		route := v.route
		for {
			open := strings.IndexByte(route, '{')
			if open < 0 {
				break
			}
			end := strings.IndexByte(route[open:], '}')
			if end < 0 {
				break
			}
			route = route[:open] + "x" + route[open+end+1:]
		}
		views = append(views, routeView{cmd: curlView(cmd, v.method, route, data, hasData), via: "observer " + strings.Join(v.path, " ")})
	}
	return views
}

// observerAPIViews reads `observer api <method> <path>`: every word that is
// a method names it (the first), every word that starts with "/" is a path
// (a flag's value that does too, such as --output, only adds a path no route
// guards). No method is read as a write: the generic caller's writes are
// deny-biased, like a curl line whose method cannot be read.
func observerAPIViews(cmd *Command, args []string, data string, hasData bool) []routeView {
	seen := false
	method := ""
	var paths []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !seen {
			seen = a == "api"
			continue
		}
		switch {
		case a == "--data":
			i++ // its value is the body, never a method or a path
		case strings.HasPrefix(a, "-"):
		case method == "" && apiMethods[strings.ToUpper(a)]:
			method = strings.ToUpper(a)
		case strings.HasPrefix(a, "/"):
			paths = append(paths, a)
		}
	}
	if method == "GET" {
		return nil
	}
	if method == "" {
		method = "POST"
	}
	var views []routeView
	for _, p := range paths {
		views = append(views, routeView{cmd: curlView(cmd, method, p, data, hasData), via: "observer api " + strings.ToLower(method)})
	}
	return views
}

// observerDataFlag returns the value of --data (JSON, @file or - for stdin) in
// an Observer CLI line.
func observerDataFlag(args []string) (string, bool) {
	for i, a := range args {
		if a == "--" {
			break
		}
		if a == "--data" && i+1 < len(args) {
			return args[i+1], true
		}
		if v, ok := strings.CutPrefix(a, "--data="); ok {
			return v, true
		}
	}
	return "", false
}

// curlView is the curl line that sends method and route (with data as its
// body when the CLI line gave one; a body the matchers cannot read, @file or -,
// reads as a body that may lower, as it does on a curl line).
func curlView(from *Command, method, route, data string, hasData bool) *Command {
	argv := []string{"curl", "-X", method}
	if hasData {
		argv = append(argv, "-d", data)
	}
	argv = append(argv, observerRouteHost+route)
	return &Command{Base: "curl", Argv: argv, Raw: strings.Join(argv, " "), Dialect: from.Dialect, Depth: from.Depth}
}

// matchHTTPViews judges cmd with one, then every curl line cmd sends as an
// Observer CLI line (observerRouteViews).
func matchHTTPViews(cmd *Command, one func(*Command) (bool, string)) (bool, string) {
	if ok, why := one(cmd); ok {
		return true, why
	}
	for _, v := range observerRouteViews(cmd) {
		if ok, why := one(v.cmd); ok {
			return true, v.via + " sends " + why
		}
	}
	return false, ""
}
