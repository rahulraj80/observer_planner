// Package sdkapptoken is the node-issued app token of the AI Apps SDK's
// local calls (SDK sandbox build, owner decision 2026-12-02, ledger row
// SDKSBX-2).
//
// The node dashboard's SDK routes answered any local process. A route that
// spends a sandbox and sends files to it needs more than "the caller is on
// loopback", so an app asks the node for a token, and a person approves it
// once on the dashboard. It is modelled on the SDK key grant
// (internal/sdkkeygrant): a short prefix-tagged secret the caller holds, of
// which the node keeps only the SHA-256, and a closed set of scopes, here
// one: sdk:sandbox.
//
// Lifecycle (a table, Transition): pending (asked, nothing allowed) ->
// approved (a person on the dashboard) or denied; approved -> revoked. A
// denied or revoked app stays refused; the app asks again for a new token.
//
// Check is the one decision a route makes: the bearer token's app, and a
// typed refusal (401 for no or an unknown token, 403 for a pending, denied
// or revoked app or a scope the app was not given), each with one plain
// sentence. The token itself is never stored, logged or returned after the
// request that minted it.
//
// Pure: no SQL, HTTP, clock or file reads (imports_test.go). The cmd layer
// stores the records owner-only and passes now and a random source in.
package sdkapptoken
