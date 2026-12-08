//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// `observer sandbox secrets ls|show|set|rm`: the connected SandHold node's
// org secrets (SandHold decision 2026-12-02), over the shared client in
// internal/sandboxremote/sandhold. A secret is added with the hosts it is
// for: a sandbox sees a placeholder and the real value goes only to those
// hosts, which join its allow list (and the network of every profile that
// links it). A plain secret, whose value the sandbox reads, is an explicit
// --plain. The value is read from standard input or a hidden prompt, never
// from the command line, goes straight to the node and is not kept. The
// node lets org admins set and delete secrets (an API key is never admin);
// set and rm are the person's call (guard rule R-165), ls and show only
// read.

func init() {
	f := &profilesCLIFlags{}
	sandboxSubcommands = append(sandboxSubcommands, func() *cobra.Command {
		cmd := newSandboxSecretsCmd(f)
		f.register(cmd)
		return cmd
	})
}

func newSandboxSecretsCmd(f *profilesCLIFlags) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secrets",
		Short: "List, show, set and delete the SandHold org's secrets (each bound to the hosts it is for)",
		// No alias: the guard's rows (R-165) name `sandbox secrets <verb>`.
		Long: "An org secret is a value a sandbox uses by name without seeing it: added with the hosts\n" +
			"it is for, the sandbox sees a placeholder and the node puts the real value in only on\n" +
			"requests to those hosts, which join the sandbox's allow list. A profile links secrets by\n" +
			"name, and its network is its own hosts plus its secrets' ('observer sandbox profiles show').\n" +
			"Setting and deleting secrets is for org admins; values are never shown.",
	}
	cmd.AddCommand(newSecretsLsCmd(f), newSecretsShowCmd(f), newSecretsSetCmd(f), newSecretsRmCmd(f))
	return cmd
}

func newSecretsLsCmd(f *profilesCLIFlags) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List the org's secrets: hosts and whether each is bound (never a value)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			b, err := f.box(cmd.Context())
			if err != nil {
				return err
			}
			list, err := b.ListSecrets(cmd.Context())
			if err != nil {
				return err
			}
			if asJSON {
				return profilesJSON(cmd.OutOrStdout(), list)
			}
			if len(list) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No secrets yet. An org admin adds one with: observer sandbox secrets set NAME --host api.example.com")
				return nil
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tHOSTS\tUPDATED")
			for _, s := range list {
				fmt.Fprintf(w, "%s\t%s\t%s by %s\n", s.Name, s.HostsWords(), s.UpdatedAt.Local().Format("2006-01-02 15:04"), s.UpdatedBy)
			}
			return w.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newSecretsShowCmd(f *profilesCLIFlags) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <NAME>",
		Short: "Show one secret's hosts and whether it is bound (never its value)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := f.box(cmd.Context())
			if err != nil {
				return err
			}
			s, err := b.GetSecret(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if asJSON {
				return profilesJSON(cmd.OutOrStdout(), s)
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "%s\n  %s\n  Updated %s by %s\n", s.Name, s.HostsWords(), s.UpdatedAt.Local().Format("2006-01-02 15:04"), s.UpdatedBy)
			if !s.Bound {
				fmt.Fprintf(out, "  Warning: %s. Bind it with: observer sandbox secrets set %s --host <host>\n", sandhold.PlainSecretWarning, s.Name)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// secretReadValue reads a secret's value: from a hidden prompt when in is
// a terminal, else the whole of in (at most 1 MiB, a trailing newline
// dropped).
var secretReadValue = func(in io.Reader, out io.Writer, name string) (string, error) {
	if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) { //nolint:gosec // G115: a descriptor number
		fmt.Fprintf(out, "Value for %s (not shown): ", name)
		b, err := term.ReadPassword(int(f.Fd())) //nolint:gosec // G115: a descriptor number
		fmt.Fprintln(out)
		return string(b), err
	}
	b, err := io.ReadAll(bufio.NewReader(io.LimitReader(in, 1<<20)))
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// sandholdSecretSetCheck checks a set before anything is read or sent:
// `observer sandbox secrets set` and the dashboard's Set secret form share
// it.
func sandholdSecretSetCheck(name string, hosts []string, plain bool) error {
	switch {
	case !sandhold.ValidSecretName(name):
		return fmt.Errorf("%q cannot be a secret's name: letters, digits and _, not starting with a digit", sandhold.PlainLine(name))
	case plain && len(hosts) > 0:
		return errors.New("a secret is either bound to hosts (--host) or plain (--plain), not both")
	case !plain && len(hosts) == 0:
		return fmt.Errorf("say which hosts %s is for: --host api.example.com (or --plain, only if code in the sandbox must read the real value)", name)
	}
	return nil
}

func newSecretsSetCmd(f *profilesCLIFlags) *cobra.Command {
	var (
		hosts []string
		plain bool
	)
	cmd := &cobra.Command{
		Use:   "set <NAME> (--host <host>... | --plain)",
		Short: "Add or replace an org secret (org admins); the value comes from standard input or a hidden prompt",
		Long: "The value is read from standard input (printf %s \"$VALUE\" | observer sandbox secrets set NAME --host api.example.com)\n" +
			"or a hidden prompt; never from the command line. A secret bound to hosts is a placeholder in the sandbox, its\n" +
			"real value put in only on requests to those hosts, which join the sandbox's allow list. --plain gives the\n" +
			"sandbox the real value (any code in it can read it). Changing the hosts takes the value again.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 {
				return errors.New("one name, then the options; the value is never an argument: printf %s \"$VALUE\" | observer sandbox secrets set NAME --host api.example.com")
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := sandholdSecretSetCheck(name, hosts, plain); err != nil {
				return err
			}
			b, err := f.box(cmd.Context())
			if err != nil {
				return err
			}
			v, err := secretReadValue(cmd.InOrStdin(), cmd.ErrOrStderr(), name)
			if err != nil {
				return err
			}
			if v == "" {
				return errors.New("the value is empty: pipe it in or type it at the prompt")
			}
			s, err := b.PutSecret(cmd.Context(), name, v, hosts, plain)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fmt.Fprintf(out, "Saved secret %s\n  %s\n", s.Name, s.HostsWords())
			if s.Warning != "" {
				fmt.Fprintf(out, "  Warning: %s\n", s.Warning)
			}
			fmt.Fprintf(out, "Link it to a profile: observer sandbox profiles edit <profile> --secret %s\n", s.Name)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&hosts, "host", nil, "a host the secret is for, such as api.example.com or *.example.com (repeatable)")
	cmd.Flags().BoolVar(&plain, "plain", false, "no network needed: the sandbox gets the real value in its environment")
	return cmd
}

func newSecretsRmCmd(f *profilesCLIFlags) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "rm <NAME>",
		Short: "Delete an org secret (org admins); asks first unless --yes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if !sandhold.ValidSecretName(name) {
				return fmt.Errorf("%q cannot be a secret's name", sandhold.PlainLine(name))
			}
			if !yes {
				if !isInteractiveTerminal(cmd) {
					return fmt.Errorf("sandbox secrets rm: run it again with --yes to delete secret %s (or answer in a terminal)", name)
				}
				ok, err := promptYesNo(cmd, "Delete secret "+name+"? Profiles that link it refuse to start until it is set again or unlinked. [y/N] ")
				if err != nil {
					return err
				}
				if !ok {
					fmt.Fprintln(cmd.OutOrStdout(), "Nothing was deleted.")
					return nil
				}
			}
			b, err := f.box(cmd.Context())
			if err != nil {
				return err
			}
			if err := b.DeleteSecret(cmd.Context(), name); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Deleted secret %s\n", name)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "delete without asking")
	return cmd
}
