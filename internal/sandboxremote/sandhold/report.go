package sandhold

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// report.go reads the node's own account of a sandbox's whole life,
// GET /v1/sandboxes/{id}/report (contract vector sandbox-report): who started
// it, the isolation and the network the node applied, the commands run and
// their exit status, the network connections the node refused, the files written
// through the API, and how it ended. It is the node's word from outside the box,
// not the box's: a project's code that ran in a box cannot edit it. The box
// assessment keeps it with the run as an independent witness.

// MaxReportBytes bounds the report body read.
const MaxReportBytes = 512 << 10

// ReportCommand is one command the node recorded: its exit status when it ended
// with one, and a note when it was stopped (a time limit, memory, the process
// limit).
type ReportCommand struct {
	At       time.Time `json:"at"`
	By       string    `json:"by,omitempty"`
	From     string    `json:"from,omitempty"`
	ExitCode *int      `json:"exitCode,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// ReportLine is one dated thing in a report.
type ReportLine struct {
	At   time.Time `json:"at"`
	By   string    `json:"by,omitempty"`
	Text string    `json:"text"`
}

// ReportDenial is a network host the node refused, with how often.
type ReportDenial struct {
	Kind   string `json:"kind"`
	Host   string `json:"host"`
	Detail string `json:"detail,omitempty"`
	Count  int    `json:"count"`
}

// SandboxReport is the node's report of one sandbox.
type SandboxReport struct {
	ID             string   `json:"id"`
	Owner          string   `json:"owner"`
	State          string   `json:"state"`
	Image          string   `json:"image"`
	Isolation      string   `json:"isolation,omitempty"`
	IsolationMeans string   `json:"isolationMeans,omitempty"`
	RunsOn         string   `json:"runsOn"`
	Network        string   `json:"network"`
	Allow          []string `json:"allow"`
	OpenGateway    bool     `json:"openGateway,omitempty"`
	Started        struct {
		At              time.Time `json:"at"`
		How             string    `json:"how,omitempty"`
		LifetimeSeconds int64     `json:"lifetimeSeconds,omitempty"`
	} `json:"started"`
	Commands []ReportCommand `json:"commands"`
	Files    []ReportLine    `json:"files"`
	Refusals struct {
		Network     []ReportDenial `json:"network"`
		NetworkNote string         `json:"networkNote,omitempty"`
		Asked       []ReportLine   `json:"asked"`
	} `json:"refusals"`
	Changes []ReportLine `json:"changes"`
	Ended   *ReportLine  `json:"ended,omitempty"`
	Partial bool         `json:"partial,omitempty"`
	// Text is the node's plain-text rendering of the report.
	Text string `json:"text"`
}

// Report reads a sandbox's report. The body is read up to MaxReportBytes; the
// text is the node's, kept as it is.
func (c *Client) Report(ctx context.Context, id string) (*SandboxReport, error) {
	p, err := sandboxPath(id)
	if err != nil {
		return nil, err
	}
	var r SandboxReport
	if err := c.Do(ctx, "GET", p+"/report", nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Report reads the node's report of a box (the box's wire client is a Client's).
func (b *Box) Report(ctx context.Context, id string) (*SandboxReport, error) {
	return b.api.Report(ctx, id)
}

// Witness is the part of a report an assessment keeps in words: the isolation
// and network the node applied, how many connections it refused, whether a
// command was stopped for memory, and its own text.
type Witness struct {
	Isolation string
	Network   string
	// Refused counts the connections and requests the node refused (denied names and
	// addresses, hosts outside the policy, credentials lost on a restart). Swapped
	// counts the requests on which the egress gateway put a bound secret's real value
	// in for its placeholder: the node lists these in the same feed as the refusals
	// (kind "credential"), but a swap is the secret doing what it is bound to do, not a
	// refusal, so it is counted apart.
	Refused int
	Swapped int
	OOM     bool
	NonZero int
}

// Witness reads the report's closed facts.
func (r *SandboxReport) Witness() Witness {
	if r == nil {
		return Witness{}
	}
	w := Witness{Isolation: r.Isolation, Network: r.Network}
	for _, d := range r.Refusals.Network {
		if d.Kind == "credential" {
			w.Swapped += d.Count
			continue
		}
		w.Refused += d.Count
	}
	for _, c := range r.Commands {
		if strings.Contains(c.Note, "ran out of memory") {
			w.OOM = true
		}
		if c.ExitCode != nil && *c.ExitCode != 0 {
			w.NonZero++
		}
	}
	return w
}

// JSON is the report as the node sent it, re-encoded (the typed subset): what a
// run keeps in its side data.
func (r *SandboxReport) JSON() []byte {
	b, _ := json.Marshal(r)
	return b
}
