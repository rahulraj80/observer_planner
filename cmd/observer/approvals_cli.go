package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// approvals_cli.go is `observer approvals`, the terminal twin of the
// dashboard's Approvals page (approvals plan
// docs/plans/approvals-inbox-plan-2026-12-15.md 8; web/CLI parity): every
// verb calls the very route the page calls on the running daemon
// (dashboard/approvals_routes.go), so the person check is the route's own.
// An AI agent's process that runs a deciding verb is refused by the daemon
// (403 agent_initiated) and its hook stops it first (guard rule R-165);
// `approvals status` is read-only, and an agent may run it.

// approvalsSpanHelp lists the spans a decision takes.
const approvalsSpanHelp = "once (default), 1h, 8h, 7d, project (until removed, in the request's project), always (every project, until removed)"

// newApprovalsCmd builds `observer approvals`.
func newApprovalsCmd() *cobra.Command {
	var configPath string
	var asJSON bool
	call := func(c *cobra.Command, method, path string, body any) (dashResponse, error) {
		var raw []byte
		if body != nil {
			raw, _ = json.Marshal(body)
		}
		return dashCall(c.Context(), configPath, method, path, raw)
	}
	// answer prints a decision's or a read's answer: JSON with --json, the
	// human line otherwise; the HTTP status maps onto the exit code.
	answer := func(c *cobra.Command, resp dashResponse, human func(io.Writer, map[string]any)) error {
		if asJSON || resp.Status < 200 || resp.Status >= 300 {
			if resp.Status >= 200 && resp.Status < 300 {
				return dashPrint(c, resp, "")
			}
			var b struct {
				Error string `json:"error"`
				Fix   string `json:"fix"`
			}
			if json.Unmarshal(resp.Body, &b) == nil && b.Error != "" {
				fmt.Fprintf(c.ErrOrStderr(), "observer: %s\n", b.Error)
				if b.Fix != "" {
					fmt.Fprintf(c.ErrOrStderr(), "  %s\n", b.Fix)
				}
				return exitErr(dashExitForStatus(resp.Status))
			}
			return dashPrint(c, resp, "")
		}
		var v map[string]any
		if err := json.Unmarshal(resp.Body, &v); err != nil {
			return dashPrint(c, resp, "")
		}
		human(c.OutOrStdout(), v)
		return nil
	}
	idPath := func(id, verb string) string {
		p := "/api/approvals/" + url.PathEscape(strings.TrimSpace(id))
		if verb != "" {
			p += "/" + verb
		}
		return p
	}

	cmd := &cobra.Command{
		Use:   "approvals",
		Short: "What Observer holds for you to decide, your exceptions, and History (the Approvals page)",
		Long: "What Observer stopped or holds for you, and the exceptions you allowed: the\n" +
			"dashboard's Approvals page in your terminal. A request an AI agent made that\n" +
			"only a person may take (Connect to SandHold, a launch, a hosted sandbox\n" +
			"consent) waits here; approve it and it runs once, as it was asked.\n\n" +
			"Every verb calls the running daemon. Only a person decides: the daemon refuses\n" +
			"a deciding verb an AI agent's process runs. `approvals status` is read-only.\n\n" +
			dashExitCodesHelp,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			resp, err := call(c, http.MethodGet, "/api/approvals", nil)
			if err != nil {
				return dashCallFailed(c, err)
			}
			return answer(c, resp, printApprovalsWaiting)
		},
	}
	cmd.PersistentFlags().StringVar(&configPath, "config", "", "Path to config.toml (defaults to ~/.observer/config.toml)")
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, "print the daemon's JSON answer")

	show := &cobra.Command{
		Use: "show <id>", Short: "Show one request in full (every field it is bound to)", Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			resp, err := call(c, http.MethodGet, idPath(args[0], ""), nil)
			if err != nil {
				return dashCallFailed(c, err)
			}
			return answer(c, resp, func(w io.Writer, v map[string]any) {
				if req, ok := v["request"].(map[string]any); ok {
					printApprovalItem(w, req, true)
					return
				}
				enc := json.NewEncoder(w)
				enc.SetIndent("", "  ")
				_ = enc.Encode(v)
			})
		},
	}
	status := &cobra.Command{
		Use: "status <id>", Short: "A request's state alone (read-only; an agent may run it)", Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			resp, err := call(c, http.MethodGet, idPath(args[0], "status"), nil)
			if err != nil {
				return dashCallFailed(c, err)
			}
			return answer(c, resp, func(w io.Writer, v map[string]any) {
				fmt.Fprintf(w, "%s  %s\n%s\n", apStr(v["short"]), apStr(v["state_label"]), apStr(v["next"]))
			})
		},
	}
	var span string
	approve := &cobra.Command{
		Use:   "approve <id>",
		Short: "Approve a held request: it runs once, as asked; --for also allows later ones",
		Long: "Approve a held request. It runs once, exactly as it was asked, and its answer\n" +
			"comes back here. --for also makes an exception, so later requests of the\n" +
			"same kind (and the same project, for project and timed spans) run without\n" +
			"waiting: " + approvalsSpanHelp + ".\nRemove one with `observer approvals exceptions remove <e-id>`.\n\n" + dashExitCodesHelp,
		Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			resp, err := call(c, http.MethodPost, idPath(args[0], "approve"), map[string]string{"span": span, "via": "terminal"})
			if err != nil {
				return dashCallFailed(c, err)
			}
			return answer(c, resp, printApprovalDecision)
		},
	}
	approve.Flags().StringVar(&span, "for", "once", "how long the allow lasts: "+approvalsSpanHelp)
	decide := func(verb, short string) *cobra.Command {
		return &cobra.Command{
			Use: verb + " <id>", Short: short, Args: cobra.ExactArgs(1),
			RunE: func(c *cobra.Command, args []string) error {
				resp, err := call(c, http.MethodPost, idPath(args[0], verb), map[string]string{"via": "terminal"})
				if err != nil {
					return dashCallFailed(c, err)
				}
				return answer(c, resp, printApprovalDecision)
			},
		}
	}
	reject := decide("reject", "Reject a held request: it does not run")
	dismiss := decide("dismiss", "Dismiss a held request: off Waiting, kept in History; it does not run")

	exceptions := &cobra.Command{
		Use: "exceptions", Short: "The exceptions you allowed (what runs without waiting, and until when)", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			resp, err := call(c, http.MethodGet, "/api/approvals/exceptions", nil)
			if err != nil {
				return dashCallFailed(c, err)
			}
			return answer(c, resp, printApprovalExceptions)
		},
	}
	remove := &cobra.Command{
		Use: "remove <e-id>", Short: "Remove an exception now (later requests wait for you again)", Args: cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			resp, err := call(c, http.MethodPost, "/api/approvals/exceptions/"+url.PathEscape(strings.TrimSpace(args[0]))+"/remove", map[string]string{})
			if err != nil {
				return dashCallFailed(c, err)
			}
			return answer(c, resp, func(w io.Writer, v map[string]any) {
				e, _ := v["removed"].(map[string]any)
				fmt.Fprintf(w, "Removed %s (%s). The next such request waits for you.\n", apStr(e["short"]), apStr(e["kind_label"]))
			})
		},
	}
	exceptions.AddCommand(remove)
	history := &cobra.Command{
		Use: "history", Short: "Decided requests: who decided, how, and when", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			resp, err := call(c, http.MethodGet, "/api/approvals/history", nil)
			if err != nil {
				return dashCallFailed(c, err)
			}
			return answer(c, resp, printApprovalHistory)
		},
	}
	open := &cobra.Command{
		Use: "open [<id>]", Short: "Open the Approvals page in your default browser", Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			t := resolveDaemonHandoff(c.Context(), configPath)
			if !t.Use {
				fmt.Fprintln(c.ErrOrStderr(), "observer: no running Observer daemon serves this database; start it with `observer start`")
				return exitErr(dashExitUpstream)
			}
			target := t.Base + "/approvals"
			if len(args) == 1 {
				target += "?item=" + url.QueryEscape(strings.TrimSpace(args[0]))
			}
			openBrowser(target)
			fmt.Fprintln(c.OutOrStdout(), target)
			return nil
		},
	}
	cmd.AddCommand(show, status, approve, reject, dismiss, exceptions, history, open)
	return cmd
}

// str is a JSON value as text ("" for none).
func apStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return fmt.Sprintf("%g", x)
	default:
		b, _ := json.Marshal(x)
		return string(b)
	}
}

// whenText is an RFC 3339 time as local "2006-01-02 15:04" ("" for none).
func apWhen(v any) string {
	t, err := time.Parse(time.RFC3339Nano, apStr(v))
	if err != nil || t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

// printApprovalsWaiting prints the Waiting list.
func printApprovalsWaiting(w io.Writer, v map[string]any) {
	if viewer, ok := v["viewer"].(map[string]any); ok && viewer["can_decide"] == false {
		fmt.Fprintf(w, "%s\n\n", apStr(viewer["reason"]))
	}
	items, _ := v["waiting"].([]any)
	if len(items) == 0 {
		fmt.Fprintln(w, "Nothing is waiting for you.")
	}
	for i, it := range items {
		if i > 0 {
			fmt.Fprintln(w)
		}
		m, _ := it.(map[string]any)
		printApprovalItem(w, m, false)
	}
	if ex, _ := v["exceptions"].([]any); len(ex) > 0 {
		live := 0
		for _, e := range ex {
			if m, _ := e.(map[string]any); m["active"] == true {
				live++
			}
		}
		if live > 0 {
			fmt.Fprintf(w, "\n%d exception(s) in force: `observer approvals exceptions`.\n", live)
		}
	}
}

// printApprovalItem prints one held request.
func printApprovalItem(w io.Writer, m map[string]any, full bool) {
	fmt.Fprintf(w, "%s  %s\n", apStr(m["short"]), apStr(m["what"]))
	line := "  Held action"
	if s := apStr(m["parent_session_id"]); s != "" {
		line += " · asked by agent session " + s
	} else if apStr(m["initiator"]) == "agent" {
		line += " · asked by an AI agent"
	}
	if p := apStr(m["project"]); p != "" {
		line += " · " + p
	}
	fmt.Fprintln(w, line)
	fmt.Fprintf(w, "  Waiting for you · expires %s\n", apWhen(m["expires_at"]))
	details, _ := m["details"].([]any)
	if full || len(details) <= 4 {
		for _, d := range details {
			dm, _ := d.(map[string]any)
			mark := ""
			if dm["warn"] == true {
				mark = " (look twice)"
			}
			fmt.Fprintf(w, "    %s: %s%s\n", apStr(dm["label"]), apStr(dm["value"]), mark)
		}
	}
	if note := apStr(m["spans_note"]); note != "" {
		fmt.Fprintf(w, "  %s\n", note)
	}
	if cmds, ok := m["commands"].(map[string]any); ok {
		fmt.Fprintf(w, "  Approve: %s [--for 1h|8h|7d|project|always]   Reject: %s\n", apStr(cmds["approve"]), apStr(cmds["reject"]))
	}
}

// printApprovalDecision prints a decision's answer.
func printApprovalDecision(w io.Writer, v map[string]any) {
	req, _ := v["request"].(map[string]any)
	fmt.Fprintf(w, "%s: %s (%s)\n", apStr(v["state_label"]), apStr(req["what"]), apStr(req["short"]))
	if e, ok := v["exception"].(map[string]any); ok {
		until := apWhen(e["until"])
		if until == "" {
			until = "you remove it"
		}
		fmt.Fprintf(w, "Exception %s: %s, until %s. Remove it with `%s`.\n", apStr(e["short"]), apStr(e["span_label"]), until, apStr(e["command"]))
	}
	res, ok := v["result"].(map[string]any)
	if !ok {
		return
	}
	fmt.Fprintf(w, "It ran; it answered HTTP %s.\n", apStr(res["status"]))
	if body, ok := res["body"]; ok {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetIndent("", "  ")
		_ = enc.Encode(body)
		_, _ = w.Write(buf.Bytes())
	} else if t := apStr(res["text"]); t != "" {
		fmt.Fprintln(w, strings.TrimSpace(t))
	}
}

// printApprovalExceptions prints the exceptions.
func printApprovalExceptions(w io.Writer, v map[string]any) {
	list, _ := v["exceptions"].([]any)
	if len(list) == 0 {
		fmt.Fprintln(w, "No exceptions: everything Observer holds waits for you.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tWHAT\tBOUND TO\tPROJECT\tUNTIL\tUSES\tSTATE")
	for _, e := range list {
		m, _ := e.(map[string]any)
		until := apWhen(m["until"])
		if until == "" {
			until = "removed by you"
		}
		state := "in force"
		if m["active"] != true {
			state = "ended"
		}
		project := apStr(m["project"])
		if project == "" {
			project = "every project"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", apStr(m["short"]), apStr(m["kind_label"]), apStr(m["subject"]), project, until, apStr(m["uses"]), state)
	}
	_ = tw.Flush()
}

// printApprovalHistory prints History.
func printApprovalHistory(w io.Writer, v map[string]any) {
	list, _ := v["history"].([]any)
	if len(list) == 0 {
		fmt.Fprintln(w, "Nothing decided yet.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tREQUEST\tWHAT\tSTATE\tDECIDED BY\tVIA")
	for _, e := range list {
		m, _ := e.(map[string]any)
		when := apWhen(m["closed_at"])
		if when == "" {
			when = apWhen(m["opened_at"])
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", when, apStr(m["short"]), apStr(m["what"]), apStr(m["state_label"]), apStr(m["decided_by"]), apStr(m["via"]))
	}
	_ = tw.Flush()
}
