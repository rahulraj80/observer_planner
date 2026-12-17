//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/sandboxbackend"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_use_cmd.go is `observer sandbox use sandhold`, the
// command-line form of the SandHold card's Use SandHold button, over the
// same plan and writers (sandbox_sandhold_use.go); `--undo` is Stop using
// SandHold. It prints every change before it makes one and asks, unless
// --yes is given.

func init() {
	sandboxSubcommands = append(sandboxSubcommands, newSandboxUseCmd)
}

func newSandboxUseCmd() *cobra.Command {
	var (
		cfgPath string
		yes     bool
		undo    bool
		dryRun  bool
	)
	cmd := &cobra.Command{
		Use:   "use sandhold",
		Short: "Make sandboxed terminals run on SandHold (the dashboard's Use SandHold); --undo puts back what it changed",
		Long: "Make this machine's sandboxed terminals run on SandHold, the same change as the Use SandHold button on the SandHold\n" +
			"card (Terminals > Settings > Sandboxes) and in New Terminal. It turns on the SandHold sandboxes component, turns on\n" +
			"sandboxed launches, puts sandhold first in [terminal.sandbox].backends (the others kept, in order) and checks Run in\n" +
			"sandbox in New Terminal by default. Each change is printed before it is made; nothing else in config.toml is rewritten,\n" +
			"and a running Observer picks it up without a restart. When this machine is not connected to a SandHold node yet, the\n" +
			"same step connects it: through your Observer org when the org offers its node, otherwise to SandHold's default node\n" +
			"with no browser (it makes a SandHold account for this machine there, and making the change accepts SandHold's Terms\n" +
			"and DPA, both shown, with their addresses, before you agree). A node without that one-step sign-up gets its browser\n" +
			"sign-in next instead.\n\n" +
			"Allowing an agent and a project folder stays New Terminal's own first-launch step.\n\n" +
			"With --undo it puts back each setting it changed, where you have not changed it again since. Turning the SandHold\n" +
			"component back off also stops the sandboxes for your AI apps (apps.sandbox), which run on SandHold.",
		Args:      cobra.ExactArgs(1),
		ValidArgs: []string{sandboxbackend.BackendSandHold},
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] != sandboxbackend.BackendSandHold {
				return fmt.Errorf("sandbox use: %q is not a backend this command sets up (only sandhold)", args[0])
			}
			deps, err := sandholdDefaultDeps(cfgPath)
			if err != nil {
				return fmt.Errorf("sandbox use: %w", err)
			}
			return runSandholdUse(cmd, cfgPath, deps, undo, yes, dryRun)
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", "", "config file (default ~/.observer/config.toml)")
	cmd.Flags().BoolVar(&yes, "yes", false, "make the changes without asking")
	cmd.Flags().BoolVar(&undo, "undo", false, "stop using SandHold: put back the settings Use SandHold changed")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the changes and make none")
	return cmd
}

// runSandholdUse prints the plan (and, when this machine is not connected,
// the account the step makes), asks (or takes --yes), then applies it.
func runSandholdUse(cmd *cobra.Command, cfgPath string, deps sandholdDeps, undo, yes, dryRun bool) error {
	out := sandhold.PlainWriter(cmd.OutOrStdout())
	observerDir := deps.observerDir
	uio := sandholdUseIOFor(cfgPath, "cli")
	v, err := sandholdUsePlanView(cmd.Context(), cfgPath, observerDir, uio)
	if err != nil {
		return fmt.Errorf("sandbox use: %w", err)
	}
	changes, fp, verb := v.Changes, v.Fingerprint, "Use SandHold"
	if undo {
		changes, fp, verb = v.Undo, v.UndoFingerprint, "Stop using SandHold"
	}
	var acct sandholdAccountView
	if !undo {
		acct = sandholdAccount(cmd.Context(), deps, true)
	}
	register := sandholdUseConnects(acct)
	if len(changes) == 0 && !register {
		sandholdUseNothing(out, observerDir, undo, v.Kept, acct)
		return nil
	}
	if !undo && v.Refused != "" && len(changes) > 0 {
		return errors.New("sandbox use: " + v.Refused)
	}
	sandholdUsePrintPlan(out, verb, changes, acct)
	if undo && len(v.Kept) > 0 {
		fmt.Fprintf(out, "Left as they are (you changed them again since): %v\n", v.Kept)
	}
	if dryRun {
		fmt.Fprintln(out, "Dry run: nothing was changed and nothing was sent.")
		return nil
	}
	if !yes {
		if !isInteractiveTerminal(cmd) {
			return errors.New("sandbox use: run it again with --yes to make these changes (or answer in a terminal)")
		}
		ok, err := promptYesNo(cmd, sandholdUseQuestion(register, acct))
		if err != nil || !ok {
			fmt.Fprintln(out, "Nothing was changed.")
			return err
		}
	}
	if undo {
		res, _, err := sandholdUseUndo(cmd.Context(), cfgPath, observerDir, fp, uio)
		if err != nil {
			return fmt.Errorf("sandbox use: %w", err)
		}
		fmt.Fprintln(out, "Done: sandboxed terminals no longer run on SandHold by default. The SandHold connection, if any, is kept (`observer sandbox disconnect` removes it).")
		if res.Note != "" {
			fmt.Fprintln(out, res.Note)
		}
		return nil
	}
	res, err := sandholdUseOneClick(cmd.Context(), cfgPath, observerDir, deps, fp, sandholdUseReqFor(register, acct), uio)
	if err != nil {
		return sandholdUseCLIErr(res, err)
	}
	sandholdUsePrintDone(out, res)
	switch {
	case res.Kept != nil:
		fmt.Fprintln(out, res.connectedLine())
		fmt.Fprintln(out, "Next: open New Terminal and pick a project; before the first run it shows what is sent to SandHold and asks you to agree.")
	case res.Browser:
		fmt.Fprintf(out, "%s has no one-step sign-up yet, so its browser sign-in is next.\n", res.Node)
		return runSandholdConnectWith(cmd.Context(), out, deps, "", sandholdConnectOpts{browser: true})
	default:
		sandholdUseNext(out, observerDir)
	}
	return nil
}

// sandholdUseNothing says why Use SandHold (or its undo) has nothing to do.
func sandholdUseNothing(out io.Writer, observerDir string, undo bool, kept []string, acct sandholdAccountView) {
	switch {
	case undo && len(kept) > 0:
		fmt.Fprintf(out, "Nothing to put back: you changed these again since Use SandHold, so they stay as they are: %v\n", kept)
	case undo:
		fmt.Fprintln(out, "Nothing to put back: Use SandHold has not changed anything on this machine.")
	default:
		fmt.Fprintln(out, "This machine already uses SandHold for sandboxed terminals.")
		for _, l := range acct.Lines {
			fmt.Fprintln(out, l)
		}
		sandholdUseNext(out, observerDir)
	}
}

// sandholdUsePrintPlan prints the settings a step changes and, when this
// machine is not connected, the account it makes.
func sandholdUsePrintPlan(out io.Writer, verb string, changes []sandholdUseChange, acct sandholdAccountView) {
	if len(changes) > 0 {
		fmt.Fprintf(out, "%s changes:\n", verb)
		sandholdUsePrint(out, changes)
	}
	if !acct.Needed {
		return
	}
	if len(changes) > 0 {
		fmt.Fprintln(out, "And it connects this machine to SandHold:")
	} else {
		fmt.Fprintln(out, "Use SandHold connects this machine to SandHold:")
	}
	for _, l := range acct.Lines {
		fmt.Fprintf(out, "  %s\n", l)
	}
}

// sandholdUsePrintDone prints what a done Use SandHold changed.
func sandholdUsePrintDone(out io.Writer, res sandholdUseResult) {
	for _, n := range res.Notes {
		fmt.Fprintln(out, n)
	}
	if len(res.Changed) > 0 {
		fmt.Fprintln(out, "Done: sandboxed terminals run on SandHold by default.")
	}
	if res.View.Note != "" {
		fmt.Fprintln(out, res.View.Note)
	}
}

// sandholdUsePrint prints each change as "- label: from -> to (setting)".
func sandholdUsePrint(out io.Writer, changes []sandholdUseChange) {
	for _, c := range changes {
		fmt.Fprintf(out, "  - %s: %s -> %s (%s)\n", c.Label, c.From, c.To, c.Setting)
	}
}

// sandholdUseNext says what comes after Use SandHold: connecting, unless
// this machine already has a connection (a key, or an org member's through
// the org), when New Terminal is the next step.
func sandholdUseNext(out io.Writer, observerDir string) {
	if c, err := sandholdLoadConnection(observerDir); err == nil && c != nil {
		via := ""
		if c.ViaOrg() {
			via = " through your organization"
		}
		fmt.Fprintf(out, "This machine is already connected to SandHold node %s%s. Next: open New Terminal.\n", c.URL, via)
		return
	}
	fmt.Fprintln(out, "Next: connect this machine to a SandHold node (Connect on the SandHold card in Terminals > Settings > Sandboxes, or `observer sandbox connect <node-url>`), then open New Terminal.")
}

// sandholdUseConnects reports whether the click also connects this machine
// (through the org, by the one-step sign-up, or with the browser sign-in
// next).
func sandholdUseConnects(acct sandholdAccountView) bool {
	return acct.Needed && (acct.Org || sandholdAccountCanRegister(acct) || acct.Browser)
}

// sandholdUseQuestion is the CLI's question before a click.
func sandholdUseQuestion(register bool, acct sandholdAccountView) string {
	if register && !acct.Browser && !acct.Org {
		return "Make these changes and accept SandHold's Terms and DPA? [y/N] "
	}
	return "Make these changes? [y/N] "
}

// sandholdUseReqFor is the account half the CLI's click sends (nil: none).
func sandholdUseReqFor(register bool, acct sandholdAccountView) *sandholdUseAccountReq {
	if !register {
		return nil
	}
	return &sandholdUseAccountReq{Node: acct.Node, Terms: acct.Terms.Version, DPA: acct.DPA.Version, Org: acct.Org}
}

// sandholdUseCLIErr is a failed click as the CLI says it.
func sandholdUseCLIErr(res sandholdUseResult, err error) error {
	switch {
	case sandholdIsOrgUseErr(err):
		return fmt.Errorf("sandbox use: nothing was changed: %w", err)
	case res.Kept == nil && sandholdIsRegisterErr(err):
		msg, fix, _, _ := sandholdRegisterRefusal(err)
		return fmt.Errorf("sandbox use: nothing was changed: %s; to fix: %s", strings.TrimSuffix(msg, "."), fix)
	}
	return fmt.Errorf("sandbox use: %w", err)
}
