//go:build sbo_omit_security || sbo_omit_terminals_sandbox_sandhold || sbo_omit_terminals_sandbox || sbo_omit_isolation || sbo_omit_terminals

package main

import (
	"context"
	"database/sql"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// security_assess_box_wire_omit.go stands in for security_assess_box_wire.go in a
// build without the security module or without the SandHold hosted driver: no seam
// is wired (the Options field stays nil, and the box kind's plan says this build
// cannot run a box assessment).
func dashboardBox(context.Context, config.Config, string, *sql.DB) *dashapi.Box { return nil }

// boxCleanupFor has nothing to clean in such a build.
func boxCleanupFor() func(context.Context, string) error { return nil }
