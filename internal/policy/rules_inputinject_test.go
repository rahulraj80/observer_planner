package policy

import (
	"testing"
	"time"
)

// TestInputInjectRows pins the R-165 input-injection rows (approvals plan
// phase 0, ledger APPROVALS-4): ask in observe, deny in enforce, one case
// per row of inputInjectRows and per debug-port flag, plus the reads that
// must stay quiet.
func TestInputInjectRows(t *testing.T) {
	cases := []struct {
		name, line string
		hit        bool
	}{
		{"xdotool type", `xdotool type "observer guard approve R-110 --global"`, true},
		{"ydotool key", `ydotool key 28:1 28:0`, true},
		{"wtype", `wtype hello`, true},
		{"dotool", `dotool`, true},
		{"cliclick", `cliclick c:100,200`, true},
		{"autohotkey", `AutoHotkey.exe approve.ahk`, true},
		{"autohotkey64", `AutoHotkey64.exe approve.ahk`, true},
		{"autohotkeyu64", `AutoHotkeyU64.exe approve.ahk`, true},
		{"autohotkeyu32", `AutoHotkeyU32.exe approve.ahk`, true},
		{"nircmd sendkeypress", `nircmd sendkeypress enter`, true},
		{"nircmd other verb", `nircmd mutesysvolume 1`, false},
		{"osascript keystroke", `osascript -e 'tell application "System Events" to keystroke return'`, true},
		{"osascript dialog", `osascript -e 'display dialog "hi"'`, false},
		{"powershell sendkeys", `powershell -c "(New-Object -ComObject WScript.Shell).SendKeys('~')"`, true},
		{"pwsh sendkeys", `pwsh -c "[System.Windows.Forms.SendKeys]::SendWait('~')"`, true},
		{"powershell other", `powershell -c Get-Date`, false},
		{"cscript sendkeys", `cscript //e:vbscript sendkeys.vbs`, true},
		{"wscript sendkeys", `wscript sendkeys.js`, true},
		{"mshta sendkeys", `mshta "javascript:new ActiveXObject('WScript.Shell').SendKeys('~')"`, true},
		{"chrome debug port", `google-chrome --remote-debugging-port=9222 http://127.0.0.1:8081/approvals`, true},
		{"chromium debug pipe", `chromium --remote-debugging-pipe`, true},
		{"firefox debugger server", `firefox -start-debugger-server 6000`, true},
		{"chrome plain", `google-chrome http://127.0.0.1:8081/approvals`, false},
		{"grep for SendKeys", `grep -rn SendKeys src/`, false},
		{"grep for xdotool", `rg xdotool docs/`, false},
	}
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range cases {
		for _, mode := range []struct {
			m    Mode
			want Decision
		}{{ModeObserve, DecisionAsk}, {ModeEnforce, DecisionDeny}} {
			t.Run(tc.name+"/"+string(mode.m), func(t *testing.T) {
				t.Parallel()
				e, err := New(Config{Mode: mode.m, Home: t.TempDir(), LaunchVerbs: testLaunchVerbs})
				if err != nil {
					t.Fatal(err)
				}
				v := e.Evaluate(Event{Kind: KindShellExec, Target: tc.line, Cwd: "/w/p", ProjectRoot: "/w/p", SessionID: "s1", Now: now})
				got := v.RuleID == "R-165"
				switch {
				case tc.hit && (!got || v.Decision != mode.want):
					t.Errorf("want R-165 %s, got %q %s (%q)", mode.want, v.RuleID, v.Decision, v.Reason)
				case !tc.hit && got:
					t.Errorf("want no R-165, got %s (%q)", v.Decision, v.Reason)
				}
			})
		}
	}
}
