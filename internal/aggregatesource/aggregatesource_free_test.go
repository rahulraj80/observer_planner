package aggregatesource

import (
	"testing"

	"github.com/marmutapp/superbased-observer/internal/intelligence/cost"
)

// The aggregate rail shares measured usage only: a free OpenCode Zen call (no tokens, no cost; the Cost
// page shows it) is neither a turn of its group nor a group of its own.
func TestMapRowsLeavesFreeZenCallsOut(t *testing.T) {
	rows := []cost.Row{
		{Key: "claude-sonnet-4||claude-code", TurnCount: 3, Reliability: "accurate"},
		{Key: "big-pickle||opencode", TurnCount: 4, FreeCallCount: 4, Reliability: "accurate"},
		{Key: "mixed||opencode", TurnCount: 5, FreeCallCount: 2, Reliability: "accurate"},
	}
	got := mapRows(rows)
	if len(got) != 2 {
		t.Fatalf("%d groups: %+v", len(got), got)
	}
	if got[0].Model != "claude-sonnet-4" || got[0].Turns != 3 || got[1].Model != "mixed" || got[1].Turns != 3 {
		t.Errorf("%+v", got)
	}
}
