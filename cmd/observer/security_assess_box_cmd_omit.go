//go:build sbo_omit_security || sbo_omit_terminals_sandbox_sandhold || sbo_omit_terminals_sandbox || sbo_omit_isolation || sbo_omit_terminals

package main

import "github.com/spf13/cobra"

// securityAssessBoxCommands has no verb in a build without the SandHold driver.
func securityAssessBoxCommands() []*cobra.Command { return nil }
