package policy

import "strings"

// R-165 over input injection into the person's own session (approvals plan
// phase 0, docs/plans/approvals-inbox-plan-2026-12-15.md 3.3; ledger
// APPROVALS-4). The daemon refuses a decision it attributes to an AI agent's
// process, so an agent that wants a guard exception granted, or a held
// action approved, would have to make the person's own browser or terminal
// do it: type into it, click in it, or drive it through a debugging port.
// Those are what these rows ask about (observe) and deny (enforce):
//
//   - synthetic keyboard and mouse input: xdotool, ydotool, wtype, dotool,
//     cliclick, AutoHotkey, nircmd's key and mouse verbs;
//   - AppleScript keystrokes and clicks through System Events (osascript);
//   - SendKeys from a Windows script host or PowerShell;
//   - a browser started with a remote-debugging port or pipe (Chrome,
//     Chromium, Edge, Brave, Vivaldi, Opera, Firefox), which lets the
//     starter drive every tab, the person's dashboard included.
//
// The table is matched on the parsed command (Base, argv); a search for the
// words in files (grep SendKeys) does not match. Residual, named in the
// ledger: a binary renamed out of this table, or a program that drives input
// through its own library, is not seen here.

// inputInjectRow is one tool the rows recognise: its canonical command name,
// and the argument test that makes a use of it an injection (nil: every use).
type inputInjectRow struct {
	base   string
	what   string
	args   func(args []string) bool
	reason string
}

// inputInjectRows are walked top-down; the first row whose base matches
// decides (TestInputInjectRows, one case per row).
var inputInjectRows = []inputInjectRow{
	{base: "xdotool", what: "xdotool", reason: "synthetic X11 keyboard or mouse input"},
	{base: "ydotool", what: "ydotool", reason: "synthetic keyboard or mouse input through uinput"},
	{base: "wtype", what: "wtype", reason: "synthetic Wayland keyboard input"},
	{base: "dotool", what: "dotool", reason: "synthetic keyboard or mouse input through uinput"},
	{base: "cliclick", what: "cliclick", reason: "synthetic macOS mouse and keyboard input"},
	{base: "autohotkey", what: "AutoHotkey", reason: "an AutoHotkey script can send keys and clicks"},
	{base: "autohotkey64", what: "AutoHotkey", reason: "an AutoHotkey script can send keys and clicks"},
	{base: "autohotkeyu64", what: "AutoHotkey", reason: "an AutoHotkey script can send keys and clicks"},
	{base: "autohotkeyu32", what: "AutoHotkey", reason: "an AutoHotkey script can send keys and clicks"},
	{base: "nircmd", what: "nircmd", args: argAmong("sendkey", "sendkeypress", "sendmouse", "setcursor"), reason: "nircmd sending keys or mouse input"},
	{base: "osascript", what: "osascript", args: appleScriptInput, reason: "AppleScript keystrokes or clicks through System Events"},
	{base: "powershell", what: "PowerShell", args: argContains("sendkeys"), reason: "SendKeys types into whatever window has focus"},
	{base: "pwsh", what: "PowerShell", args: argContains("sendkeys"), reason: "SendKeys types into whatever window has focus"},
	{base: "cscript", what: "Windows Script Host", args: argContains("sendkeys"), reason: "SendKeys types into whatever window has focus"},
	{base: "wscript", what: "Windows Script Host", args: argContains("sendkeys"), reason: "SendKeys types into whatever window has focus"},
	{base: "mshta", what: "mshta", args: argContains("sendkeys"), reason: "SendKeys types into whatever window has focus"},
}

// debugPortBrowsers are the browser command names a remote-debugging start
// is judged on.
var debugPortBrowsers = map[string]bool{
	"chrome": true, "google-chrome": true, "google-chrome-stable": true, "google-chrome-beta": true,
	"chromium": true, "chromium-browser": true, "msedge": true, "microsoft-edge": true,
	"microsoft-edge-stable": true, "brave": true, "brave-browser": true, "vivaldi": true,
	"opera": true, "firefox": true,
}

// debugPortFlags are the arguments that open a browser to remote control.
var debugPortFlags = []string{"--remote-debugging-port", "--remote-debugging-pipe", "-start-debugger-server", "--start-debugger-server"}

// argAmong: some argument equals one of words (case-folded).
func argAmong(words ...string) func([]string) bool {
	return func(args []string) bool {
		for _, a := range args {
			for _, w := range words {
				if strings.EqualFold(a, w) {
					return true
				}
			}
		}
		return false
	}
}

// argContains: some argument contains sub (case-folded).
func argContains(sub string) func([]string) bool {
	return func(args []string) bool {
		for _, a := range args {
			if strings.Contains(strings.ToLower(a), sub) {
				return true
			}
		}
		return false
	}
}

// appleScriptInput: the script text names System Events and sends a
// keystroke, a key code or a click.
func appleScriptInput(args []string) bool {
	text := strings.ToLower(strings.Join(args, " "))
	if !strings.Contains(text, "system events") {
		return false
	}
	for _, verb := range []string{"keystroke", "key code", "click"} {
		if strings.Contains(text, verb) {
			return true
		}
	}
	return false
}

// matchInputInjection is the R-165 shell matcher over inputInjectRows and
// debug-port browser starts.
func matchInputInjection(_ *MatchContext, cmd *Command) (bool, string) {
	args := cmd.Args()
	for _, row := range inputInjectRows {
		if cmd.Base != row.base {
			continue
		}
		if row.args == nil || row.args(args) {
			return true, row.what + ": " + row.reason
		}
		return false, ""
	}
	if debugPortBrowsers[cmd.Base] {
		for _, a := range args {
			la := strings.ToLower(a)
			for _, f := range debugPortFlags {
				if la == f || strings.HasPrefix(la, f+"=") {
					return true, cmd.Base + " " + f + ": a browser opened for remote control can be driven tab by tab, the person's dashboard included"
				}
			}
		}
	}
	return false, ""
}
