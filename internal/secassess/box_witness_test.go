package secassess

import (
	"strings"
	"testing"
)

// The report's line of the sandbox's own report of a box: plural and singular, a swap
// counted apart from a refusal, a stop for memory, a report that was not read, and text
// from the provider that stays in its cell.
func TestBoxWitnessSentence(t *testing.T) {
	for _, c := range []struct {
		name string
		w    BoxWitness
		want string
	}{
		{
			"none refused",
			BoxWitness{Box: "scan", Isolation: "shielded", Network: "none", Read: true},
			"- The sandbox's own report of the scan box says isolation shielded, network none, 0 refused connections.",
		},
		{
			"one refused",
			BoxWitness{Box: "run", Isolation: "shielded", Network: "limited", Refused: 1, Read: true},
			"- The sandbox's own report of the run box says isolation shielded, network limited, 1 refused connection.",
		},
		{
			"many refused and a memory stop",
			BoxWitness{Box: "run", Isolation: "shielded", Network: "limited", Refused: 4, OOM: true, Read: true},
			"- The sandbox's own report of the run box says isolation shielded, network limited, 4 refused connections, and a process in it was stopped for memory.",
		},
		{
			"one swap",
			BoxWitness{Box: "review", Isolation: "shielded", Network: "limited", Swapped: 1, Read: true},
			"- The sandbox's own report of the review box says isolation shielded, network limited, 0 refused connections, and the sandbox's gateway put the real model key in for its placeholder on 1 request (the box never held it).",
		},
		{
			"two swaps",
			BoxWitness{Box: "review", Isolation: "shielded", Network: "limited", Swapped: 2, Read: true},
			"- The sandbox's own report of the review box says isolation shielded, network limited, 0 refused connections, and the sandbox's gateway put the real model key in for its placeholder on 2 requests (the box never held it).",
		},
		{
			"words not stated",
			BoxWitness{Box: "fetch", Read: true},
			"- The sandbox's own report of the fetch box says isolation not stated, network not stated, 0 refused connections.",
		},
		{
			"not read",
			BoxWitness{Box: "scan", Refused: 9, Read: false},
			"- The sandbox's own report of the scan box could not be read.",
		},
		{
			"no box name",
			BoxWitness{Isolation: "x", Network: "y", Read: true},
			"- The sandbox's own report of the scan box says isolation x, network y, 0 refused connections.",
		},
	} {
		if got := boxWitnessSentence(c.w); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	// Words from the provider cannot break out of the line.
	hostile := boxWitnessSentence(BoxWitness{Box: "scan", Isolation: "a\n## Heading", Network: "b|c", Read: true})
	if strings.Contains(hostile, "\n") {
		t.Errorf("a provider word broke the line: %q", hostile)
	}
}

// The report writes the sandbox's own report of every box under "Where it ran", after the
// daemon's own read-back of the box, and the section appears for a run that has only that.
func TestBoxReportWritesTheWitnessBesideTheReadBack(t *testing.T) {
	doc := BoxDoc{
		RunID: "3fa9c2d17b0e4a56", Provider: "Fake sandbox", BoxesDeleted: true,
		Posture: &BoxPostureRecord{Network: "none", Isolation: "hw_vm", Accepted: true},
		Witness: []BoxWitness{{Box: "scan", Isolation: "shielded", Network: "none", Read: true}, {Box: "run", Read: false}},
	}
	md := BoxReportMarkdown(doc, nil)
	i := strings.Index(md, "## Where it ran")
	if i < 0 {
		t.Fatalf("no section:\n%s", md)
	}
	sec := md[i:]
	read, report, run := strings.Index(sec, "network none"), strings.Index(sec, "The sandbox's own report of the scan box"), strings.Index(sec, "The sandbox's own report of the run box could not be read.")
	if read < 0 || report < read || run < report {
		t.Errorf("order or lines wrong (%d %d %d):\n%s", read, report, run, sec)
	}
	only := BoxReportMarkdown(BoxDoc{RunID: "3fa9c2d17b0e4a56", Provider: "Fake sandbox", Witness: []BoxWitness{{Box: "scan", Read: true}}}, nil)
	if !strings.Contains(only, "## Where it ran") || !strings.Contains(only, "own report of the scan box") {
		t.Errorf("a run with only a witness has no section:\n%s", only)
	}
	if none := BoxReportMarkdown(BoxDoc{RunID: "3fa9c2d17b0e4a56", Provider: "Fake sandbox"}, nil); strings.Contains(none, "own report") {
		t.Errorf("a run with no report says one:\n%s", none)
	}
	if strings.Contains(md, "—") {
		t.Error("an em-dash in the report")
	}
}
