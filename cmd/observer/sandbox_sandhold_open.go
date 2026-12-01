//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_open.go is "Open in SandHold" (SandHold decision
// 2026-12-01): the SandHold card's button and `observer sandbox open` open
// the node's portal in the browser already signed in as the person this
// machine is connected as. The daemon (or the command) asks the node for a
// single-use sign-in link with the connection it already has: the
// account's key (saved, or SANDHOLD_API_KEY). Only the link, which works once within a
// minute, goes to the browser; the key and the token never do. A node older
// than the link answers 404, and the portal's plain address is opened
// instead, with a note that says what the person will meet there.
//
//   - POST /api/terminal/sandbox/sandhold/open {"page"?} answers
//     {"url", "signed_in", "expires_at"?, "note"?, "node", "via"}.
//
// The route follows the other SandHold routes' rules: owner-local, the
// confirm token with its cookie and a JSON body, refused when an AI agent's
// process sent it (a sign-in link is the person's session; the guard's R-165
// row denies the route and the verb too).

// sandholdOpenClient is what the node is told the link is for (its org's
// Activity reads "signed in to the portal from Observer on <host>").
var sandholdOpenClient = func() string { return sandholdClientID(os.Hostname) }

// sandholdOpenView is the answer of an open.
type sandholdOpenView struct {
	URL string `json:"url"`
	// SignedIn: url signs the person in (once, before ExpiresAt). False:
	// url is the portal's plain address and Note says why.
	SignedIn  bool   `json:"signed_in"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Note      string `json:"note,omitempty"`
	Node      string `json:"node"`
	// Via is how this machine reaches the node: key, org or env.
	Via string `json:"via"`
}

// sandholdOldNodeNote is what the person meets when the node cannot sign
// them in: the portal's own sign-in page.
func sandholdOldNodeNote(via string) string {
	if via == "org" {
		return "This node is older than the sign-in link Observer asks for, so its portal opens at the sign-in page, where an org member connected through the org cannot sign in yet. Ask the node's operator to update the node."
	}
	return "This node is older than the sign-in link Observer asks for, so its portal opens at the sign-in page: sign in there as you usually do."
}

// sandholdOpenPortal asks the connected node for a portal sign-in link
// landing on page ("" for the overview). The key is returned so an answer
// can be scrubbed of it.
func sandholdOpenPortal(ctx context.Context, obs, page string) (sandholdOpenView, string, error) {
	if !sandhold.ValidPortalPage(page) {
		return sandholdOpenView{}, "", fmt.Errorf("%q is not a portal page; give a path such as /sandboxes", sandhold.PlainLine(page))
	}
	place := sandholdPlace(obs, time.Now())
	c, key, err := sandholdConnectedClient(obs)
	if err != nil {
		return sandholdOpenView{}, key, err
	}
	v := sandholdOpenView{Node: c.URL, Via: place.Via}
	link, err := c.PortalHandoff(ctx, page, sandholdOpenClient())
	if errors.Is(err, sandhold.ErrNoPortalHandoff) {
		v.URL, v.Note = sandhold.PortalURL(c.URL, page), sandholdOldNodeNote(v.Via)
		return v, key, nil
	}
	if err != nil {
		return sandholdOpenView{}, key, err
	}
	v.URL, v.SignedIn = link.URL, true
	if !link.ExpiresAt.IsZero() {
		v.ExpiresAt = link.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return v, key, nil
}

// sandholdOpenRoute is the card's Open in SandHold button.
func sandholdOpenRoute(caller sandholdCaller) dashapi.ExtraRoute {
	return dashapi.ExtraRoute{
		Pattern: "POST /api/terminal/sandbox/sandhold/open", Capability: dashapi.CapabilityLocal,
		Section: dashapi.Section("terminals"), Handler: sandholdOpenHandler(caller),
	}
}

func sandholdOpenHandler(caller sandholdCaller) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hostedConfirmed(w, r) || sandholdOpenAgentRefused(w, r, caller) {
			return
		}
		var body struct {
			Page string `json:"page"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1024))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "the request body is not {\"page\": \"/<portal page>\"}"}, "")
			return
		}
		if !sandhold.ValidPortalPage(body.Page) {
			sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "the page is not one of the portal's pages", "fix": "give a path such as /sandboxes, or none"}, "")
			return
		}
		obs, err := hostedObserverDir()
		if err != nil {
			sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()}, "")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
		defer cancel()
		v, key, err := sandholdOpenPortal(ctx, obs, body.Page)
		switch {
		case errors.Is(err, errSandholdNotConnected):
			sandholdDashJSON(w, http.StatusConflict, map[string]string{
				"error": err.Error(),
				"fix":   "press Connect on Terminals > Sandboxes, or run " + sandholdConnectCommand,
			}, key)
		case err != nil:
			sandholdWriteNodeError(w, err, key)
		default:
			sandholdDashJSON(w, http.StatusOK, v, key)
		}
	}
}

// sandholdOpenAgentRefused refuses an open an AI agent's process sent: the
// link is a signed-in portal session, the person's alone.
func sandholdOpenAgentRefused(w http.ResponseWriter, r *http.Request, caller sandholdCaller) bool {
	if caller == nil {
		return false
	}
	client, server := sandholdRequestEnds(r)
	if who, _ := caller(r.Context(), client, server); who != dashapi.InitiatorAgent {
		return false
	}
	sandholdDashJSON(w, http.StatusForbidden, map[string]string{
		"error": "An AI agent asked to open the SandHold portal signed in. Only a person opens it.",
		"fix":   "Press Open in SandHold on Terminals > Sandboxes yourself.",
		"code":  "agent_initiated",
	}, "")
	return true
}

func init() {
	sandboxSubcommands = append(sandboxSubcommands, newSandboxOpenCmd)
}

func newSandboxOpenCmd() *cobra.Command {
	var (
		cfgPath   string
		page      string
		noBrowser bool
	)
	cmd := &cobra.Command{
		Use:   "open",
		Short: "Open the connected SandHold node's portal in your browser, signed in as this machine's SandHold account",
		Long: "Open the connected SandHold node's portal in your browser, already signed in. The dashboard's Open in SandHold button\n" +
			"(Terminals > Sandboxes) does the same.\n\n" +
			"Observer asks the node for a sign-in link with the key it keeps for this machine's account (or SANDHOLD_API_KEY).\n" +
			"The link works once, within a minute, and does not carry the key. A node older than this link opens at its sign-in\n" +
			"page instead, and Observer says so.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			deps, err := sandholdDefaultDeps(cfgPath)
			if err != nil {
				return fmt.Errorf("sandbox open: %w", err)
			}
			if noBrowser {
				deps.openBrowser = nil
			}
			return runSandholdOpen(cmd.Context(), cmd.OutOrStdout(), deps, page)
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", "", "config file (default ~/.observer/config.toml)")
	cmd.Flags().StringVar(&page, "page", "", "the portal page to land on, such as /sandboxes (default: its overview)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the link without opening a browser (it works once, within a minute)")
	return cmd
}

// runSandholdOpen is `observer sandbox open`.
func runSandholdOpen(ctx context.Context, w io.Writer, deps sandholdDeps, page string) error {
	out := sandhold.PlainWriter(w)
	page = strings.TrimSpace(page)
	if page != "" && !strings.HasPrefix(page, "/") {
		page = "/" + page
	}
	ctx, cancel := context.WithTimeout(ctx, sandholdAdviseTimeout)
	defer cancel()
	v, _, err := sandholdOpenPortal(ctx, deps.observerDir, page)
	if errors.Is(err, errSandholdNotConnected) {
		return fmt.Errorf("sandbox open: %w; connect with `%s` first", err, sandholdConnectCommand)
	}
	if err != nil {
		return fmt.Errorf("sandbox open: %w", err)
	}
	if v.SignedIn {
		fmt.Fprintf(out, "Opening %s's portal, signed in (the link works once, within a minute).\n", v.Node)
	} else {
		fmt.Fprintln(out, v.Note)
	}
	if deps.openBrowser != nil && sandholdBrowserSafe.MatchString(v.URL) {
		deps.openBrowser(v.URL)
		return nil
	}
	fmt.Fprintf(out, "Open this in your browser: %s\n", v.URL)
	return nil
}
