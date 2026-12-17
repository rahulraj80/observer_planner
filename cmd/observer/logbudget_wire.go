package main

import (
	"sync/atomic"

	"github.com/marmutapp/superbased-observer/internal/logbudget"
)

// processLogBudget is the daemon's cap on one repeating log line
// (internal/logbudget). One budget for the process: every loop builds its
// own logger with newLogger, and they all write the same output, so a line
// repeated across loops is counted once. nil (no cap) in every command but
// `observer start`, which is the only long-lived writer.
var processLogBudget atomic.Pointer[logbudget.Budget]

// installLogBudget sets the cap from [protect] log_repeats_per_minute. Zero
// or less leaves the log uncapped.
func installLogBudget(perMinute int) {
	processLogBudget.Store(logbudget.New(logbudget.Options{Limit: perMinute}))
}
