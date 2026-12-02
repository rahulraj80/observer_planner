// Package sdksandbox is the pure core of the AI Apps SDK's sandbox facility
// (SDK sandbox build, owner decision 2026-12-02; ledger rows SDKSBX-1..6 in
// docs/security.md): an app creates a box on a sandbox backend through its
// node, writes files into it, runs commands or code in it with the output
// streamed back, reads files out, and deletes it.
//
// The API is backend-neutral (sdk/contract/sandbox-cases.json): a box is
// named by an id, a profile by its name, isolation by the sandbox
// vocabulary's classes, and the network as none or internet. SandHold is
// the first backend (the node composes internal/sandboxremote's Client).
//
// What this package owns (tables, no I/O):
//
//   - the wire shapes of the node routes /api/sdk/sandbox/* (and the org's
//     /v1/sdk/sandbox/*), and the refusal envelope: a closed code and one
//     plain sentence;
//   - request bounds: profile and run id shapes, the network words (none by
//     default), the box lifetime, the isolation floor (the strongest of what
//     the app asks, this machine's floor and the org's), file paths inside
//     the box's workspace (no absolute path, no ..), file counts and sizes,
//     argv and code sizes, the runtimes;
//   - the per-app quota: boxes at once, runs per minute and box-minutes per
//     day, each refusal a plain sentence;
//   - the ask rule: an app's first run on a profile waits for a person;
//   - the labels every box carries (the app and the run), which the node's
//     leftover sweep reads.
//
// Pure: no SQL, HTTP, clock or file reads (imports_test.go).
package sdksandbox
