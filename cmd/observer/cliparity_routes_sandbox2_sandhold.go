//go:build !sbo_omit_agentaccess_relay && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// cliparity_routes_sandbox2_sandhold.go: the T18.3 routes (cliparity_routes.go)
// of `observer sandbox secrets set|rm`, for the Org secrets section of
// Terminals > Sandboxes. Each reaches the connected node over the connection
// this machine already has (sandholdConnectedClient, as the SandHold card's
// other routes do) and calls the client method its verb calls:
// sandholdSecretSetCheck + PutSecret, DeleteSecret.
//
// The key or token of the connection never reaches the browser
// (sandholdDashJSON scrubs every answer). A secret's value goes straight to
// the node in the request body: it is never echoed back, logged or put in
// the audit row (which names the route only), and it is scrubbed from any
// answer, an error the node returns included.
//
// Setting or deleting a secret is a person's call: a request an AI agent's
// process sent is refused here (personOnly), and the
// secrets routes are R-165's like their verbs (guardGrantRoutes).

func init() {
	cliTwinRouteFuncs = append(cliTwinRouteFuncs, sandholdCLITwinRoutes)
	dashboardWebParity["POST /api/terminal/sandbox/sandhold/secrets/set"] = webParity{Verb: "sandbox secrets set"}
	dashboardWebParity["POST /api/terminal/sandbox/sandhold/secrets/rm"] = webParity{Verb: "sandbox secrets rm"}
}

func sandholdCLITwinRoutes(env cliTwinEnv) []dashapi.ExtraRoute {
	sec := dashapi.Section("terminals")
	return []dashapi.ExtraRoute{
		env.route("POST /api/terminal/sandbox/sandhold/secrets/set", "sandbox secrets set", sec, env.personOnly("set a SandHold org secret", sandholdSecretSetHandler)),
		env.route("POST /api/terminal/sandbox/sandhold/secrets/rm", "sandbox secrets rm", sec, env.personOnly("delete a SandHold org secret", sandholdSecretRmHandler)),
	}
}

// sandholdTwinTimeout bounds one node call from these routes.
const sandholdTwinTimeout = 30 * time.Second

// sandholdSecretSetBody is `sandbox secrets set NAME (--host H... |
// --plain)` with the value the verb reads from standard input or a hidden
// prompt (64 KiB at most here, the body cap).
type sandholdSecretSetBody struct {
	Name  string   `json:"name"`
	Hosts []string `json:"hosts"`
	Plain bool     `json:"plain"`
	Value string   `json:"value"`
}

func sandholdSecretSetHandler(w http.ResponseWriter, r *http.Request) {
	var body sandholdSecretSetBody
	if !cliTwinWrite(w, r, &body) {
		return
	}
	value := body.Value
	body.Value = ""
	name := strings.TrimSpace(body.Name)
	hosts := make([]string, 0, len(body.Hosts))
	for _, h := range body.Hosts {
		if h = strings.TrimSpace(h); h != "" {
			hosts = append(hosts, h)
		}
	}
	if err := sandholdSecretSetCheck(name, hosts, body.Plain); err != nil {
		sandholdTwinScrubbed(w, http.StatusBadRequest, map[string]string{"error": strings.NewReplacer("--host", "a host", "--plain", "plain").Replace(err.Error())}, "", value)
		return
	}
	if value == "" {
		cliTwinError(w, http.StatusBadRequest, "the value is empty")
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdTwinTimeout)
	defer cancel()
	s, err := c.PutSecret(ctx, name, value, hosts, body.Plain)
	if err != nil {
		rec := &sandholdScrubWriter{header: http.Header{}}
		sandholdWriteNodeError(rec, err, key)
		rec.flush(w, value)
		return
	}
	sandholdTwinScrubbed(w, http.StatusOK, map[string]any{"node": c.URL, "secret": s, "saved": true}, key, value)
}

// sandholdSecretRmBody is `sandbox secrets rm NAME --yes` (the page asks
// first, as the verb does without --yes).
type sandholdSecretRmBody struct {
	Name string `json:"name"`
}

func sandholdSecretRmHandler(w http.ResponseWriter, r *http.Request) {
	var body sandholdSecretRmBody
	if !cliTwinWrite(w, r, &body) {
		return
	}
	name := strings.TrimSpace(body.Name)
	if !sandhold.ValidSecretName(name) {
		cliTwinError(w, http.StatusBadRequest, "that cannot be a secret's name: letters, digits and _, not starting with a digit")
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdTwinTimeout)
	defer cancel()
	if err := c.DeleteSecret(ctx, name); err != nil {
		sandholdWriteNodeError(w, err, key)
		return
	}
	sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "name": name, "deleted": true}, key)
}

// sandholdTwinScrubbed writes v as sandholdDashJSON does (key scrubbed),
// with every occurrence of value scrubbed too.
func sandholdTwinScrubbed(w http.ResponseWriter, status int, v any, key, value string) {
	b, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "the answer could not be encoded", http.StatusInternalServerError)
		return
	}
	sandholdDashJSON(w, status, json.RawMessage(sandholdScrubValue(b, value)), key)
}

// sandholdScrubValue replaces value, raw and as JSON escapes it, in b.
func sandholdScrubValue(b []byte, value string) []byte {
	if value == "" {
		return b
	}
	b = bytes.ReplaceAll(b, []byte(value), []byte("[the value]"))
	if q, err := json.Marshal(value); err == nil {
		b = bytes.ReplaceAll(b, bytes.Trim(q, `"`), []byte("[the value]"))
	}
	return b
}

// sandholdScrubWriter holds an answer so the value can be scrubbed from it
// before it is sent.
type sandholdScrubWriter struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func (s *sandholdScrubWriter) Header() http.Header         { return s.header }
func (s *sandholdScrubWriter) Write(b []byte) (int, error) { return s.buf.Write(b) }
func (s *sandholdScrubWriter) WriteHeader(status int)      { s.status = status }

func (s *sandholdScrubWriter) flush(w http.ResponseWriter, value string) {
	for k, v := range s.header {
		w.Header()[k] = v
	}
	if s.status == 0 {
		s.status = http.StatusOK
	}
	w.WriteHeader(s.status)
	_, _ = w.Write(sandholdScrubValue(s.buf.Bytes(), value))
}
