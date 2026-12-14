<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/mascot/obs-idle-dark-512.png">
    <img src="docs/assets/mascot/obs-idle-light-512.png" alt="Obs, the SuperBased mascot: a small robot with a terminal prompt for a face and a cape" width="136">
  </picture>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/brand/superbased-lockup-dark.png">
    <img src="docs/assets/brand/superbased-lockup-light.png" alt="SuperBased" height="36">
  </picture>
</p>

<h1 align="center">Track what every AI coding agent costs. See the limit coming.</h1>

<p align="center">
  <strong>See what Claude Code, Codex, Cursor and 47 more AI coding tools cost, per session and per model,<br>
  from the tokens your provider actually billed. Free, Apache-2.0, and it runs on your machine.</strong>
</p>

<p align="center">
  <a href="https://www.npmjs.com/package/@superbased/observer"><img src="https://img.shields.io/npm/v/@superbased/observer.svg?label=npm" alt="npm version"></a>
  <a href="https://pypi.org/project/superbased-observer/"><img src="https://img.shields.io/pypi/v/superbased-observer.svg?label=PyPI" alt="PyPI version"></a>
  <a href="https://marketplace.visualstudio.com/items?itemName=superbased.superbased-observer"><img src="https://img.shields.io/visual-studio-marketplace/v/superbased.superbased-observer.svg?label=VS%20Code" alt="VS Code Marketplace version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache--2.0-blue.svg" alt="License: Apache 2.0"></a>
  <img src="https://img.shields.io/badge/platforms-Linux%20%7C%20macOS%20%7C%20Windows-blue.svg" alt="Platforms: Linux, macOS, Windows">
</p>

<p align="center">
  <a href="https://superbased.app/docs/getting-started/quickstart">Quickstart</a> ·
  <a href="https://superbased.app/docs">Docs</a> ·
  <a href="https://superbased.app/docs/compare/overview">Compare</a> ·
  <a href="CHANGELOG.md">Changelog</a> ·
  <a href="https://superbased.app">Website</a>
</p>

<p align="center">
  <img src="docs/assets/screenshots/session-cost-and-limits.png" alt="Session detail in the SuperBased dashboard: total cost, a low, typical and high cost for the next message, the 5-hour and weekly limit, and the cost of switching to a cheaper model" width="900">
</p>

## Try it in one command

```bash
npx @superbased/observer
```

No install, no config, no network. It reads the session logs your coding agents already keep on
disk, prints a 30-day cost table by tool and model, and deletes its temporary database on exit.

On Windows PowerShell, type `npx.cmd` and `npm.cmd` instead of `npx` and `npm` (or use Command Prompt): PowerShell's default execution policy blocks the `npx.ps1` and `npm.ps1` scripts.

## Why SuperBased

**One local binary that tracks Claude Code token usage, Codex cost and Cursor spend side by side,
and helps you control them.**

- **Provider-exact cost, not estimates.** An optional local proxy records the tokens your provider
  returned: net input, 5-minute vs 1-hour cache writes, reasoning tokens and long-context repricing.
  Log-only trackers have to estimate those.
- **Every coding agent in one place.** 50 adapters normalize Claude Code, Codex, Cursor, GitHub
  Copilot, Gemini CLI, Cline, Aider, Kiro, Devin, OpenCode, Junie and more into one local database.
- **Local-first, no account.** No sign-in. Everything lives in one SQLite file under `~/.observer/`,
  and your session content is never uploaded without your explicit consent.
- **Know the next bill before it lands.** Prompt-cache tracking with expiry warnings, a low / typical
  / high cost band for your next message, and a 5-hour and weekly limit gauge for proxied sessions.
- **Guardrails on your own agents.** The guard checks each agent action against built-in rules
  (destructive commands, secrets egress, MCP pinning, budgets) and your own. It starts in observe
  mode; `observer guard simulate` replays your history before you turn on enforcement.
- **Your agents as terminals, from anywhere.** Launch agent CLIs from the dashboard as real terminals,
  join a running session from a paired device over your Tailscale tailnet, and hand a session from
  one tool to another.

<p align="center">
  <img src="docs/assets/screenshots/overview-dashboard.png" alt="Overview page of the SuperBased dashboard: 30-day spend, sessions, actions and proxy-accurate API turns, cache efficiency, cost over time by billing bucket and actions over time by coding tool" width="900">
</p>

## How it compares

| | SuperBased | ccusage | CodeBurn | Langfuse | Helicone | LiteLLM |
|---|---|---|---|---|---|---|
| Built for | Coding-agent cost & control | CC/Codex cost meter | Local CC spend + budget toolkit | LLM-app observability | LLM-app observability + gateway | AI gateway |
| Coding tools covered | **50 adapters** | Claude Code, Codex, + companion pkgs | 31-36 per their own docs | Instrument-per-app | Instrument-per-app | Anything routed through it |
| Provider-reported (not estimated) tokens | ✓ via local proxy | Partial (from logs) | Partial (from logs) | ✓ (SDK) | ✓ (proxy) | ✓ (proxy) |
| Cache 5-min vs 1-hour write split | ✓ | ✗ | ✗ | ✗ | ✗ | ✗ |
| Reasoning + long-context surcharge accounting | ✓ | Partial | Partial | Partial | Partial | Partial |
| Runs locally, no cloud required | ✓ | ✓ | ✓ (opt-in team-sync preview) | Self-host a stack | Self-host or SaaS | Self-host |
| Agent-queryable memory over your history (MCP) | ✓ | ✓ (usage MCP) | ✓ | ✓ (trace MCP) | ✗ | ✗ |
| Cross-tool session handoff | ✓ | ✗ | ✗ | ✗ | ✗ | ✗ |
| License | Apache-2.0 | MIT | MIT | MIT (core) | Apache-2.0 | MIT |

Checked against each project's public repo (July 2026). Each of these tools is good at what it was
built for; the [full comparison](https://superbased.app/docs/compare/overview) covers more tools and
when to pick which.

## Install

| Channel | Command |
|---|---|
| npm | `npm install -g @superbased/observer` |
| PyPI | `uv tool install superbased-observer` (or `pipx install` / `pip install`) |
| VS Code | `code --install-extension superbased.superbased-observer` (Cursor, VSCodium and Windsurf: [Open VSX](https://open-vsx.org/extension/superbased/superbased-observer)) |
| Installer | `curl -fsSLO https://github.com/superbasedapp/observer/releases/latest/download/install.sh && sh install.sh` |

Every channel ships the same prebuilt, pure-Go binary for Linux (x64, arm64), macOS (Intel, Apple
Silicon) and Windows x64. The installer (Windows: `install.ps1`) also offers smaller editions
(`minimal`, `developer`, `managed`), checks each archive against `SHA256SUMS` and its Ed25519
signature, never runs sudo, and supports offline installs with `--from-dir`. Run
`sh install.sh --help` for every option.
On Windows PowerShell, type `npx.cmd` and `npm.cmd` instead of `npx` and `npm` (or use Command Prompt): PowerShell's default execution policy blocks the `npx.ps1` and `npm.ps1` scripts.

**macOS needs version 13 Ventura or later.** Observer is built with Go 1.27, which no longer runs
on macOS 12 Monterey. On macOS 12, stay on v1.36.0 or upgrade macOS first. v1.36.0 was meant to
carry an advance notice of this and did not. Linux and Windows are not affected.

## Get started

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/assets/mascot/obs-celebrate-dark-small.png">
  <img src="docs/assets/mascot/obs-celebrate-light-small.png" alt="" width="54" align="right">
</picture>

```bash
observer start    # proxy + watcher + dashboard; opens http://localhost:8081
observer scan     # backfill history from the session logs already on disk
```

1. **Route your agent through the proxy** for provider-exact tokens. In the dashboard, open
   Compression, click your tool's status pill and choose **Route through the observer proxy**: it
   previews the exact config change and writes only when you confirm. One-off alternatives:
   `observer claude` / `observer codex`, or `ANTHROPIC_BASE_URL=http://localhost:8820`.
2. **Use your agent as normal.** Sessions, cost and cache numbers appear within minutes.
3. **Optional:** `observer init` also registers the MCP server so your agents can query their own
   history (it adds tool schemas to every turn, so it stays opt-in).

`observer doctor` checks the install; `observer status` shows what has been captured.

<p align="center">
  <img src="docs/assets/screenshots/terminals-workspace.png" alt="Terminals page: Claude Code, Codex, Antigravity CLI and Copilot CLI running side by side as live terminals in one dashboard" width="900">
</p>

## Try SandHold (this fork)

This fork runs sandboxed terminals on a [SandHold](https://sandhold.superbased.app:48000) node: the
agent works in a box on the node, not on your machine. The released packages above do not carry it
yet, so build this fork from source (Go 1.21 or newer, which fetches the Go 1.27 toolchain the module asks
for; the dashboard is prebuilt in the repository):

```bash
git clone https://github.com/rahulraj80/observer_planner.git && cd observer_planner
make build && ./bin/observer start
```

`observer start` prints the dashboard's address (http://127.0.0.1:8081 unless `[dashboard] addr` in
`~/.observer/config.toml` says otherwise); open it in your browser.

1. **Use SandHold.** In the dashboard, open Terminals > Sandboxes. The SandHold node card's **Use
   SandHold** lists what it does: the four settings it changes (the SandHold component, sandboxed
   launches, SandHold first in the backends, Run in sandbox checked by default) and the SandHold
   account it creates for this machine on SandHold's node, with the node's offer (start free with no
   card: $10 of credit for 14 days on Sealed sandboxes). Pressing it accepts SandHold's Terms and DPA
   (linked in the list). One click does it all: no browser tab, no password, no restart. To keep the
   account, press **Keep this account** in **Open in SandHold** and set an email, a password and an
   authenticator app (a passkey is optional). **Stop using SandHold** puts the settings back and keeps
   the connection. CLI: `observer sandbox use sandhold`.
2. **Another node, or your own sign-in.** **Connect** > **Another node** (or `observer sandbox connect
   <node> --browser`) uses the node's sign-in page instead: an email, a password and a code from an
   authenticator app.
3. **Agree to what is sent.** The first time you start a SandHold run from a project, New Terminal
   shows what leaves this machine for the node (the project folder's files, the agent, the network it
   gets) and an **Agree** button. CLI: `observer sandbox hosted consent sandhold --workspace <folder>`.
4. **New Terminal.** Pick your agent and a project folder. The first time, the dialog asks to allow the
   agent and the folder, and the agent must also be installed on this machine (the dialog offers its
   installer), although the box installs its own copy. The dialog then starts on "SandHold (your
   node)", and **SandHold profile** picks a profile from Terminals > Sandboxes > Profiles. The box is
   deleted when the terminal ends.

**An agent with no model key.** OpenCode's free Zen models (`opencode/big-pickle` and others; New
Terminal lists them as free) need no key, in a box too. Zen's free tier refuses any request a proxy
relays, so without a Zen key Observer passes them through unopened and records each call as free
Zen at zero cost; it cannot check prompts on that route. With a Zen key, Zen requests go through
Observer's proxy like any paid model.

SandHold support is beta: `observer sandbox status` and the SandHold row's note on Terminals >
Sandboxes say what it offers and what it does not yet.

## What you get

- **Dashboard** (`localhost:8081`): Overview, Live, Sessions, Cost, Plans & limits, Cache, Security, Settings and
  more, filterable by tool and project, and readable on a phone.
- **Cost you can reconcile**: per session, model, project and tool, with cache read/write splits and
  a session drill-down down to each API turn.
- **Cross-tool memory**: an opt-in MCP server so an agent can ask what another agent already read,
  ran or broke in the same repo, plus `observer <tool> --continue-from <session>` handoffs.
- **Waste detection**: stale re-reads, repeated commands and files several agents fight over.
- **Terminals**: daemon-owned PTY terminals with multi-seat join, a live cost cockpit and native
  resume after a restart.
- **Your editor and shell**: a VS Code extension (status bar, sidebar, dashboard tab), a one-line
  `observer statusline`, and a CLI for everything (`observer usage`, `cost`, `predict`, `tail`).

<table>
  <tr>
    <td width="50%"><img src="docs/assets/screenshots/sessions.png" alt="Sessions page: one row per coding-agent session with tool, model, start time, elapsed time, actions and cost, plus tag totals" width="430"><br><sub><b>Sessions:</b> every session from every agent, with cost and tags.</sub></td>
    <td width="50%"><img src="docs/assets/screenshots/cache.png" alt="Cache page: live prompt caches with time left before they expire, cache ratio, reads and writes, and provider coverage" width="430"><br><sub><b>Cache:</b> which prompt caches are warm and when they go cold.</sub></td>
  </tr>
</table>

Supported agents include Claude Code, Codex, Cursor, Copilot and Copilot CLI, Gemini CLI, Cline and
Cline CLI, Antigravity, OpenCode, OpenClaw, Pi, Hermes, Kilo Code, Qwen Code, Kiro CLI, Kiro Crew,
Crush, Kimi Code, Grok, Devin, Aider, Qoder, goose, droid, Open Interpreter, Command Code, Junie,
Poolside, Zed, Mistral Code, Muse, Prime Agent, DeepSeek, zcode, Freebuff, Cowork, Grok Bot, Autohand
Code, IBM Bob, Cortex Code, CodeBuddy Code, Deep Agents Code, DimCode, Dirac, Kimchi, Stakpak and
VT Code, plus ChatGPT, Claude, Gemini, Copilot and Perplexity on the web through an optional browser
extension. The extension is a preview: it is not in any browser store yet, so you load it unpacked
from [`browser-extension/`](browser-extension/README.md#install).
Per-tool setup: [superbased.app/docs/track](https://superbased.app/docs/track/overview).

## Inside a session

Click any session to open its detail view. Four of its tabs:

<table>
  <tr>
    <td width="50%"><img src="docs/assets/screenshots/session-detail.png" alt="Session detail, Overview tab: total cost, actions, elapsed time and tokens, the action breakdown, token buckets by billing tier and the cost per model" width="430"><br><sub><b>Overview:</b> cost, tokens by billing tier and the models used.</sub></td>
    <td width="50%"><img src="docs/assets/screenshots/session-messages.png" alt="Session detail, Messages tab: every message in the session with time, role, model, tool calls and cost" width="430"><br><sub><b>Messages:</b> each message with its model, tool calls and cost.</sub></td>
  </tr>
  <tr>
    <td width="50%"><img src="docs/assets/screenshots/session-cost-and-limits-tab.png" alt="Session detail, Cost and limits tab: low, typical and high cost for the next message and the 5-hour and weekly limit" width="430"><br><sub><b>Cost &amp; limits:</b> what the next message will cost and how much of your limit is left.</sub></td>
    <td width="50%"><img src="docs/assets/screenshots/session-cache-tab.png" alt="Session detail, Cache tab: the session's live cache and when it expires, cache hits, writes, rewrites and the read to write ratio" width="430"><br><sub><b>Cache:</b> the session's live cache, hits, writes and rewrites.</sub></td>
  </tr>
</table>

## This fork (`observer_planner`)

`observer_planner` is a feature fork of
[`superbasedapp/observer`](https://github.com/superbasedapp/observer), maintained by
`rahulraj80`. Upstream is merged in periodically (last: v1.43.1, released 2026-11-24);
everything else on this page describes the upstream product. The fork adds:

- **Daily Briefing** (`/briefing` in the node and org dashboards). One screen telling the story of
  the most recent completed day: KPIs, per-tool activity, top sessions, a narrative, and expandable
  opportunity cards (routing-shadow savings, trivial-model overprovisioning, low cache hit-rate,
  long-context surcharge, recurring failures, realized-vs-estimated, virtuous-cycle). Each card shows
  its query, its math and its confidence, served from a per-day snapshot. The composer
  (`internal/briefing/`) is pure and deterministic: no network, no prompt text, no file paths. The same
  page ships as a daily email (`observer digest --kind briefing`).
- **One-click actions on opportunity cards.** Apply, Pause, Snooze, Resume and Revert, backed by an
  append-only ledger (`~/.observer/briefing-cta-ledger.jsonl`). Applying a routing lever edits
  `config.toml` through one writer with an atomic `.bak` backup. Everything is per node and opt-in.
- **LLM analysis connections** (opt-in). `observer llm` manages keychain-backed connections
  (Anthropic, OpenAI-compatible, local models) that improve the Briefing's narrative and
  ask-your-past retrieval. With no connection configured, the Briefing uses its deterministic template.
- **Org manager Briefing.** The org dashboard composes the org's day from every enrolled node into
  the same document, shipped hash-only under `[org_client.share] briefing_aggregates = true`, plus an
  `observer-org digest --kind briefing` email.
- **`observer demoseed [-d days] [-u users]`** seeds deterministic multi-user history for
  demos (default 5 past days and 20 future-dated days x 30 users; re-running purges only its own rows).
- **Telemetry contract mirror** (`internal/telemetry/contract/`, `make verify-telemetry-contract`),
  kept identical to the reporter server's contract.

## Privacy

SuperBased needs no account, sends no crash reports, and never uploads your session
content without your explicit consent. It stores paths, commands and short excerpts, scrubs secrets
before anything is written, and binds the proxy and dashboard to `127.0.0.1` by default. The proxy
forwards your own requests, unchanged, to the provider you already use. By default it also makes a
few small requests of its own that carry none of your data, such as a daily download of the public
model price table from superbased.app (turn it off with `[pricing.feed] enabled = false`). Remove
everything with `observer uninstall --all --purge`.

**Usage telemetry is on by default.** Observer sends content-free usage counts: event names,
counts, sizes and timings, such as sessions and how long they ran, tool-use counts, token totals by
model, error classes, and the app version and OS. At this default level it never sends prompt or output text, code, file
contents, file paths, project names or commands. It sends a batch about every 15 minutes while it
runs, to cloud.superbased.app (or to a telemetry server your organization runs, once you register
with it), under an install id made on your machine, with no account. Leaving it on helps us improve Observer; we never sell these counts or use them for advertising. Where the telemetry server offers it, you can also see your machines' usage there and link your other machines to compare them (`observer telemetry link`). To turn it off, use the switch in Settings, Account, run
`observer telemetry consent off`, start Observer with `OBSERVER_TELEMETRY=off`, or set
`enabled = false` under `[telemetry]` in `~/.observer/config.toml` and restart. An organization's
policy cannot turn it on or change it. `observer telemetry data` shows what the server holds, and
`observer telemetry delete --yes` deletes it.

Details: [PRIVACY.md](PRIVACY.md).

## Documentation

- [Quickstart](https://superbased.app/docs/getting-started/quickstart) and
  [install options](https://superbased.app/docs/getting-started/install)
- [Connect your agents](https://superbased.app/docs/connect/overview) and
  [track costs by tool](https://superbased.app/docs/track/overview)
- Guides: [dashboard](https://superbased.app/docs/guides/dashboard),
  [token and cost tracking](https://superbased.app/docs/guides/token-cost-tracking),
  [cache tracking](https://superbased.app/docs/guides/cache-tracking),
  [cost predictor](https://superbased.app/docs/guides/cost-predictor),
  [terminals](https://superbased.app/docs/guides/terminals),
  [security guard](https://superbased.app/docs/guides/security-guard),
  [MCP server](https://superbased.app/docs/guides/mcp-server)
- Reference: [CLI](https://superbased.app/docs/reference/cli),
  [configuration](https://superbased.app/docs/reference/configuration),
  [measurement honesty](https://superbased.app/docs/reference/measurement-honesty)

## For organizations

Running coding agents across a whole engineering org? SuperBased also offers central visibility
across developers, budgets and policy, and SSO sign-in.
See [SuperBased for organizations](https://superbased.app/enterprise) or write to contact@superbased.app.

## Community

Questions go to [Discussions](https://github.com/superbasedapp/observer/discussions), bugs and
adapter requests to [Issues](https://github.com/superbasedapp/observer/issues), and security reports
through [SECURITY.md](SECURITY.md). Pull requests are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md)
(building needs Go 1.27+, no CGO). If SuperBased saves you a surprise bill, a star helps others find it.

## License

[Apache 2.0](LICENSE)
