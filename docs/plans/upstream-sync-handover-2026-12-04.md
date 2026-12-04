# Upstream sync hand-over: what to take from `observer_planner` (2026-12-04)

For the maintainers of `superbasedapp/observer`. This fork is merged with your
v1.48.1 public snapshot and is a fast-forward from it, so the only step left
on our side is for you to merge. This note says what to merge, what you get,
what the migrations do, what to check and what to leave out. Every SHA, file
name and test name below was checked against git on 2026-12-04.

## 1. What to merge

| | |
|---|---|
| Repository | `rahulraj80/observer_planner` |
| Branch and commit | `main` at `85859cd5be270c90c61a515792d647909806f937` |
| Your head it is built on | `235481ad2893b6e9b54244558287ef970d943809` ("Release v1.48.1: sanitized source snapshot (2026-12-03)") |
| Merge base | `235481ad28` itself (your head is an ancestor of ours) |
| Ahead / behind | 181 commits ahead (173 without merges), 0 behind |
| Merge kind | fast-forward, or `git merge --no-ff 85859cd5be` |

The commit that adds this note sits directly on top of `85859cd5be` and
changes only docs.

How this fork relates to the private fork. Most commits here are ports of
the same work in the private fork (`rahulraj80/superbased-observer-private`,
which is merged with your private `main`): the SDK sandbox, SandHold, the box
assessment, telemetry and Zen. Your public repo is generated from your
private one, so those features are best taken there, through the private
fork, and they then reach this repository with your next public snapshot.
What only this fork offers is section 2.6 (Daily Briefing and friends). If
you take this fork as a whole instead, read blocker B2 first.

## 2. What the fork adds (`git log 235481ad28..85859cd5be --no-merges`)

### 2.1 Sandboxes for AI apps through the SDK (component `apps.sandbox`, beta)

An app built with the SDKs creates a box, writes files into it, runs a
command or code with the output streamed back, reads files and deletes the
box, through the Observer node on its machine. Commits `8eb62351e5`,
`59e79a3df2` (TypeScript, Python), `2a7124be1c` (Go, Java), `2ae086b204`
(approval card), `bd9cc2dd1c`.

How it is offered backend-neutral (the owner's decision of 2026-12-02: offer
it upstream backend-neutral, with SandHold as one backend):

- **The API names no backend.** `sdk/contract/sandbox-cases.json` (16 cases,
  run by all four SDKs) speaks of a box id, a profile name, an isolation
  class (`process`, `container`, `userspace_kernel`, `hw_vm`) and a network of
  `none` (default) or `internet`. Modules: `sdk/typescript/src/sandbox.ts`,
  `sdk/python/superbased_sdk/_sandbox.py`, `sdk/go/sandbox.go`,
  `sdk/java/.../Sandbox.java`.
- **The node's pure core is backend-neutral.** `internal/sdksandbox` (wire
  shapes, bounds, per-app quota, the ask rule, labels) and
  `internal/sdkapptoken` (node-issued app tokens, scope `sdk:sandbox`).
- **Execution goes through your existing seams.** Every run goes through
  your `sandboxexec.Service` with an executor table keyed by backend id; the
  executor drives your `sandboxremote.Client` interface, which your Modal,
  Vercel, Docker Sandboxes and Daytona rows already implement. `sandboxexec`
  gains `Request.Box`, `Request.Argv`, `Request.Stream` and one D-14 row,
  `consented_hosted` (a vendor-hosted connection runs only after the person
  recorded the data-leaves consent for that app); code mode's table is
  unchanged.
- **One place binds the backend.** In `cmd/observer/sdk_sandbox.go`,
  `sdkSandboxBackend = "sandhold"` and `realConnect` resolve this machine's
  SandHold connection into a `sandboxremote.Client`. Another backend is:
  resolve that vendor's connection in `realConnect`, register its executor
  under its own id, add its D-14 facts. The SDKs, the contract, `sdksandbox`,
  `sdkapptoken` and `sandboxexec` do not change.
- **Off unless chosen.** Off in every distro, requires
  `terminals.sandbox.sandhold`, omit tag `sbo_omit_apps_sandbox`. In this
  build a run is booked against the hosted box-minute ledger (no execution
  ledger), and the connection is a key connection.

Node routes: `POST /api/sdk/app-token`, `GET /api/sdk/apps`,
`POST /api/sdk/apps/{id}/approve|deny|revoke|allow|consent`,
`DELETE /api/sdk/apps/{id}`, `/api/sdk/sandbox/*`.

### 2.2 SandHold as a sandbox backend (component `terminals.sandbox.sandhold`, beta)

A `sandhold` row in `internal/sandboxbackend` (explicit-only, preview) and the
client `internal/sandboxremote/sandhold`: connect a machine by browser sign-in
(`observer sandbox connect`, Use SandHold and Connect on the dashboard), run
sandboxed terminals in a node box, profiles and secrets (`observer sandbox
profiles|secrets`, the profile editor), Open in SandHold, the Sandboxes tab
under Terminals, `observer launch --profile`. Off in every distro, omit tag
`sbo_omit_terminals_sandbox_sandhold`. Commits from `da20fef716` to
`b62fc015af`, `ac25628e77`, `bf8b77b5a7`.

### 2.3 Security assessments in boxes (`box_assessment` kind)

`observer security assess box` and the Code security Overview's box card:
untrusted code (a folder, or a repository at one pinned commit) is assessed
in SandHold boxes. Scan box: code rules (Opengrep), secrets, dependencies
(osv-scanner, vulnerability data from this machine's verified store) and
infrastructure code (Trivy), with Observer's own pinned binaries re-hashed in
the box (`internal/boxexec`). Run box: tests as observed evidence, app scan
(nuclei) after a person's accept. Optional model review in a Vault box with
the model key bound to its host (the box sees a placeholder). A step that
cannot be shown clean is Unknown, never clean; an agent's launch is held for
a person (R-168); some steps are person-only (R-165). SandHold-specific today
(profiles, box report, Vault, host-bound secrets). Commits `163f3046c9` ..
`5d3d849930`.

### 2.4 Wider box network list, with an off switch

The run box may reach `proxy.golang.org` and `sum.golang.org` only for a Go
project that needs modules; the fetch box `gitlab.com` or `bitbucket.org`
only for a repository there; each named with why in the plan, held card,
profile editor and report. Off: the plan's tick or `--no-extra-hosts` per run,
`[security.assessments] box_extra_hosts = false` for every run. Commits
`c0e771a9b5`, `0a740a2698`, `a359706a18`.

### 2.5 Telemetry, machine linking and wording; Zen free calls; the rest

- Telemetry rail client: contract mirror `internal/telemetry/contract`
  (version 1.3.0, `make verify-telemetry-contract`), collector, derive,
  segment classifier, `observer telemetry data|delete|show|consent|link`.
  Default `baseline`, on, endpoint `https://cloud.superbased.app`, every
  900 s, one-time notice; `OBSERVER_TELEMETRY=off`, the Settings > Account
  switch or `observer telemetry consent off` turns it off, live.
  `OBSERVER_TELEMETRY_ENDPOINT` replaces the default. Linking with a link
  code, offered only when the server's config lists `features: ["link"]`.
  See blocker B1.
- OpenCode Zen: keyless calls pass through unopened and are recorded as free
  (`internal/zenpass`); the Cost page shows them as free at $0, never in
  spend (`ea508aeb15`, `6ac37a6165`, `aba7f83a2c`).
- OpenCode 2 (`@opencode/cli` 2.4.3) install and launch (`740d2649a8`).
- `[terminal.launch].auto_confirm_agent`, off by default (`16255bb255`).
- A short sidebar on the dashboard (`2d82a60216`).
- The fork-owned migration track for the node store (`35d6635e4a`).

### 2.6 Only in this fork

Daily Briefing (`/briefing`, `internal/briefing`, `observer digest --kind
briefing`), one-click actions on its opportunity cards with an append-only
ledger (`internal/configapply`), LLM analysis connections (`observer llm`,
`internal/llmconn`, `internal/llmrun`, `[llm]`), license and plan inventory
(`[licenses]`), turn-kind tagging (`internal/turnkind`), `observer demoseed`.
Commit `67a855e145`, tracker `ADDING_BRIEFING_PLANNER.md`, README section
"This fork (`observer_planner`)".

## 3. Migrations

This fork adds no step in any of your numbered lineages
(`git diff --name-status 235481ad28 85859cd5be -- '*migrations*/*'` lists
only the node fork track). Node SQLite only, `internal/db/forkmigrations/`:

| Step | What |
|---|---|
| `F001_briefing_snapshots.sql` | Briefing per-day snapshots |
| `F002_analysis_calls.sql` | LLM analysis call accounting |
| `F003_turn_kind.sql` | turn kind column |
| `F004_license_usage.sql` | license and plan usage |
| `F005_dispatch_benefit.sql` | dispatch benefit |
| `F006_cross_provider.sql` | cross-provider facts |
| `F007_session_summaries_fts.sql` | session summaries index |
| `F008_telemetry_staging.sql` | telemetry staging tables |
| `F009_telemetry_staged_dedup.sql` | telemetry dedup index |

Ledger: `schema_meta` key `fork_migration:<n>`
(`internal/migplan/forktrack`). Your node head at `235481ad28` is 263; your
tree has no fork-track names, so the namespace is free.

How it runs: your steps first, then the fork track, in one migrate run; the
fork track keeps no `version` record, so your pins and contiguity rules see
only your steps. Every F-step is idempotent. The one-time transition moves a
pre-track store's records 262-270 to F001-F009 (base 261), and it fires only
on a store that holds the fork's probe object and where your own 262 did not
run (`upstreamRan262`, probe table `cloud_relay_state`). On your stores it
never fires: they simply gain the fork ledger.

What you must do: keep your numbering (you reserve nothing for us); never
edit or renumber an F-step; add any later fork-style step as the next F
number. Because the transition is skipped wherever your 262 ran, your future
264-270 need nothing from you.

## 4. Configuration, components and defaults

| Key or component | Default | Notes |
|---|---|---|
| `[telemetry]` | `baseline`, `https://cloud.superbased.app`, on, 900 s, 262144 bytes | an explicit `tier = "off"` or `enabled = false` wins; blocker B1 |
| `[terminal.launch].auto_confirm_agent` | `false` | config.toml only |
| `[terminal.sandbox.hosted.sandhold]` | empty | beside your hosted vendor blocks; the node is the connected one |
| `[security.assessments].box_extra_hosts` | `true` | each extra host only where it applies |
| `[llm]`, `[licenses]` | empty | section 2.6 only |
| `terminals.sandbox.sandhold` | off in every distro | omit tag `sbo_omit_terminals_sandbox_sandhold` |
| `apps.sandbox` | off in every distro | omit tag `sbo_omit_apps_sandbox` |

`internal/config/schema/schema.gen.json` and the dashboard embed are
regenerated in this fork.

## 5. Docs and ledger rows

This fork carries `PRIVACY.md` (the telemetry default and linking, and rows
for SandHold connect, advisor, Open in SandHold, sandboxed run, profiles,
org secrets and the box assessment with its model review), `README.md` (the telemetry text,
"Try SandHold", "This fork"), `CHANGELOG.md` ("Changed (observer_planner
fork)" under Unreleased), the four SDK READMEs and `docs/plans/`. Code
comments, tests and the component catalog name the security ledger rows the
private fork added: SDKSBX-1 to SDKSBX-6 and ZEN-PASS-1.

## 6. Draft release notes (CHANGELOG voice)

### Added

- **Sandboxes for your AI apps (beta).** An app built with the SDKs can run
  the code it or its model writes in a sandbox instead of on your machine:
  `sandbox.create`, `box.writeFiles`, `box.run`, `box.readFile`, `box.stop`
  and the one-shot `sandbox.runCode`, in TypeScript, Python, Go and Java.
  The API names no backend; the first backend is a SandHold node this
  machine is connected to. A person approves each app's token once on
  Terminals > Sandboxes > Apps, and the sandbox key never reaches the app.
- **SandHold sandboxes (beta).** Connect this machine to a SandHold node by
  browser sign-in, then run sandboxed terminals there and manage profiles
  and secrets from Observer.
- **Assess untrusted code in a SandHold box.** Code rules, secrets,
  dependency and infrastructure-code scans, the project's tests, an app scan
  and an optional model review whose key is bound to its host. A step that
  cannot be shown clean reads Unknown, never clean.
- **Box assessments say which extra hosts a box may reach**, with
  `--no-extra-hosts` and `[security.assessments] box_extra_hosts = false`.
- **Link your machines' usage** with a link code.
- **OpenCode Zen's free models without a key**, shown on the Cost page as
  free at $0.
- **Daily Briefing**, its one-click actions and LLM analysis connections
  (this fork only).

### Changed

- **Usage telemetry is on by default at the content-free `baseline`
  level**, with a one-time notice and a live off switch.
- **OpenCode 2** is installed and launched.

## 7. Blockers and things to check

- **B1, telemetry server (decision for you).** The default endpoint
  `https://cloud.superbased.app` answers `GET /v1/telemetry/config` with 404
  today (checked 2026-12-04). This fork carries the client only; the cloud
  lane is in the private fork, and the linking routes live in our separate
  reporter service. `PRIVACY.md` and `README.md` say you can compare linked
  machines on cloud.superbased.app. Deploy the lane and the link routes
  first, or keep the default off until you do. The client offers linking
  only when the server lists `features: ["link"]`.
- **B2, node fork-track numbers (decision for you).** The private fork's
  node track is F001-F002 (the two telemetry steps) under the same
  `fork_migration:<n>` key, while here F001-F007 are Briefing steps and
  F008-F009 the telemetry steps. If you take the shared features through the
  private fork and the Briefing features from here, renumber this fork's
  F001-F007 after the private track and give this runner a move for its
  stores, before any store runs both.
- **B3, copy contradiction (fix before release).** `README.md` (Privacy:
  "sends no analytics or crash reports"), `PRIVACY.md` (lines 8 and 61:
  "It sends no analytics or crash reports") and the npm and PyPI READMEs
  ("no analytics or crash reports are sent") sit next to the new "usage
  telemetry is on by default" text. Change them to "no crash reports".
- Merge mechanics: regenerate, never merge by hand, the dashboard embed and
  the config schema.

## 8. Known test failures on our arm64 runner (environment only)

Our full-suite runner is arm64 Linux with a long `TMPDIR`. Last run at
`5d3d849930`, then `85859cd5be` for the componentstate fix.

| Test | Package | Why |
|---|---|---|
| `TestCodeStatusAndDoctorAreReadOnly` | `cmd/observer` | arm64: the Opengrep driver pin is amd64 only |
| `TestServerRejectsTargetPIDReuseAndUIDMismatch`, `TestServerAuthorizationFencesControllerReplacementDuringInspection`, `TestClientAllowsGroupWritableSocketAndRejectsWorldWritableSocket` | `internal/intervention/inspectionbroker` | unix socket path over the 107-byte limit under a long `TMPDIR`; green with a short one |

Load flake that passes alone: `TestBwrapIntegrationHelperDeathKillsChain`
(`cmd/observer`). Fixed and no longer on the list: `TestResolveTable`,
`TestModuleActiveFailsInvisible`, `TestLoadSetsAsideInactiveSandboxSection`
(`internal/componentstate`, test-only fix `85859cd5be`).

## 9. What this fork leaves out

It has no org server, so it carries none of the org side of these features:
no org connection to SandHold (a key connection only), no execution ledger
for SDK runs, no org audit additions for box assessments, no org dashboard
pages. Those are in the private fork and stay there.
