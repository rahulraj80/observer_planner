//go:build sbo_omit_apps_sandbox || sbo_omit_terminals_sandbox_sandhold || sbo_omit_terminals_sandbox || sbo_omit_isolation || sbo_omit_terminals

package main

import (
	"context"
	"net/netip"

	"github.com/marmutapp/superbased-observer/internal/components"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// The build reports apps.sandbox as compiled out (L1) wherever its own omit
// tag or an ancestor's on the SandHold chain removes it: the SDK sandbox
// routes are absent, so an app's call answers 404.
func init() { components.MarkOmitted("apps.sandbox") }

// sdkSandboxRoutes is absent with the component.
func sdkSandboxRoutes(string, func(context.Context, netip.AddrPort, netip.AddrPort) (string, string)) []dashapi.ExtraRoute {
	return nil
}
