---
title: "SuperBased Observer: see what your AI coding tools do"
subtitle: Install, read the dashboard, keep control of your data
audience: Developers who run AI coding tools on their own machine
product: SuperBased Observer (individual)
version: 1.0
date: {{var:guide_date}}
order: 4
kind: product
short: Observer
---

# What Observer is and who uses it

By the end of this chapter you will know what Observer records, where it keeps it, and whether it fits how you work.

SuperBased Observer{{idx:Observer}} is a program that runs on your own computer. It watches the AI coding tools you already use, such as Claude Code, Codex and Cursor, and records what they did and what it cost. It shows the result in a dashboard{{idx:dashboard}} in your web browser and in a few terminal commands. It needs no account.

## What it records

Observer records, for every AI-coding session{{idx:session}} (one run of one tool in one project):

- each action the tool took: reads, edits and commands, with timestamps and file paths;
- short excerpts of command output and error messages, capped in length;
- token counts and the cost worked out from them, per model.

Observer does not store full file contents or full command output, and it scrubs secret-shaped strings such as access tokens before anything is written. Everything goes into one database file under `~/.observer/`{{idx:database}}.

## Who uses it

This guide is for you if you run AI coding tools and want to know where the money and time go. If your employer runs a central Observer server for a team, read [the enterprise guide](guide:observer-enterprise) instead; this guide covers one person on one machine.

# Before you start

By the end of this chapter you will know whether your machine is ready and which choices to make during install.

You need:

- Linux (x64 or arm64), macOS (Intel or Apple Silicon) or Windows x64. On macOS you need version 13 Ventura or later.
- One or more supported AI coding tools that you have already used at least once, so they have session files to read.
- A web browser, and Node.js (for `npm`) or Python (for `uv`, `pipx` or `pip`) if you install that way.

> **Tip** To see what Observer reports before you install anything, run `npx @superbased/observer`. It reads your tool logs, prints a 30-day cost table by tool and model, and deletes its temporary database when it exits. On Windows PowerShell, type `npx.cmd` instead of `npx`.

# Install and first start

By the end of this chapter Observer will be running and its dashboard open in your browser.

## Install the program

Pick one channel. All of them install the same program.

| Channel | Command |
|---|---|
| npm | `npm install -g @superbased/observer` |
| PyPI | `uv tool install superbased-observer` (or `pipx install`, or `pip install`) |
| Installer script | `curl -fsSLO https://github.com/superbasedapp/observer/releases/latest/download/install.sh && sh install.sh` |

On Windows PowerShell, type `npm.cmd` instead of `npm`, or use Command Prompt. PowerShell's default execution policy blocks the `npm.ps1` script. The installer script checks each download against signed checksums and never runs `sudo`. `sh install.sh --help` lists every option. 

## Start Observer

1. Open a terminal.
2. Run `observer start`{{idx:observer start}}.

   ```console
   $ observer start
   ```

   Observer starts the proxy, the file watcher and the dashboard. By default the dashboard is at `http://127.0.0.1:8081`, and it opens in your browser.
3. If you want history that is already on disk, run `observer scan`{{idx:observer scan}} in a second terminal. It reads your tools' session files once. When no supported tool has left files, it ends with `scan complete: files_processed=0 errors=0`.

On the first visit a 10-step tour called "Welcome to SuperBased" appears.

![The welcome tour on first open. Choose Skip tour to close it, or step through it once.](../assets/walk-observer-node/shots/01-welcome-tour.png)

> **Note** The pictures in this guide were taken on a test machine filled with sample data (made-up activity in a temporary home folder). Addresses, names and numbers in the pictures are examples. Yours will differ.

## Check the install

Run `observer doctor`{{idx:observer doctor}}. It checks the database, the tool adapters, the hooks and the MCP wiring, and marks each line with a tick or a warning.

```console
$ observer doctor
✓ db.schema            schema version 255 applied
✓ db.integrity         PRAGMA quick_check ok
⚠ hooks.checksums      no hook_checksums.json yet - run `observer init` first
⚠ mcp.registrations    no MCP registrations found - run `observer init` to register
[exit 0]
```

Two warnings are normal on a fresh install: `no hook_checksums.json yet` and `no MCP registrations found`. They clear after you run `observer init` (see [Connect your tools](#connect-your-tools)).

# Read the dashboard

By the end of this chapter you will be able to find any session and see what it did and cost.

The sidebar on the left lists the pages. The main ones are Overview, Live, Sessions, Cost, Terminals, Security and Code security. The group named Advanced holds more pages, and Requests, You, Privacy and Settings sit at the bottom of the sidebar.

## Overview

Overview{{idx:Overview}} is the landing page. It shows spend, sessions, actions and API turns (one request to an AI provider) for the selected window. The default window is 30 days. The filter row lets you change the window and filter by tool, project and model.

![Overview: the four headline numbers, tool coverage and daily charts. Use the filter row at the top to change window, tool, project or model.](../assets/walk-observer-node/shots/02-overview.png)

## Live

Live{{idx:Live}} shows one card for each session active in the last 15 minutes, with its cost, tokens and latest actions. It refreshes every 5 seconds. Choose **Open in Sessions** on a card to jump to that session.

![Live: one card per active session, each with its latest actions.](../assets/walk-observer-node/shots/03-live.png)

## Sessions

Sessions{{idx:Sessions}} lists one row per AI-coding session with its tool, project, models, start time, elapsed time and number of actions. Type in the filter box, or use the **Client** and **Ran** drop-down lists, to narrow it.

![Sessions: one row per session. Click any row to open its detail beside the list.](../assets/walk-observer-node/shots/04-sessions.png)

1. Click a row.
2. Read the **Overview** tab of the panel that opens. It shows total cost, actions, elapsed time, tokens, a breakdown of action types and the models used.

   ![Session detail: cost, token buckets and the action breakdown for one session.](../assets/walk-observer-node/shots/05-session-detail.png)
3. Open the **Messages** tab for the message timeline, with model, tool calls and cost for each message. Click a message to expand its tool calls.

   ![Messages tab: the timeline of one session, with tool calls that expand.](../assets/walk-observer-node/shots/06-session-messages.png)

# Track cost and limits

By the end of this chapter you will be able to say what you spent, on which model, and print a monthly statement.

## Cost

Cost{{idx:Cost}} splits spend into net input, cache read, cache write and output tokens. It has four tabs: Overview, By model, Budgets and Statement.

From a terminal, `observer cost`{{idx:observer cost}} prints spend per model for the last 30 days:

```console
$ observer cost
KEY                       IN      OUT     CACHE_R  CACHE_W  TURNS  SRC    RELIAB    COST_USD   LATENCY_MS
claude-sonnet-4-6         5.48M   1.34M   8.89M    2.35M    1150   mixed  accurate  $49.5235   13454
claude-opus-4-8           1.14M   259.2k  2.07M    509.8k   194    mixed  accurate  $17.6522   13012
[exit 0]
```

> **Note** Totals for the same period can differ by a small amount between pages and `observer cost`. Compare numbers over the same window and project before you trust a difference.

## Print a monthly statement

The Statement{{idx:statement}} tab makes an "AI usage statement" for one month that you can keep or send to a client.

1. Open **Cost**, then the **Statement** tab.
2. Pick a month, and optionally one project, above the document.
3. Choose **Print / save as PDF**.

![Cost, Statement tab: choose the month and project, then print or save as PDF.](../assets/walk-observer-node/shots/07-cost-statement.png)

## Plans and limits

Plans & limits{{idx:Plans & limits}} (under Advanced) tracks how much of each coding plan or API balance is left. With nothing set up it shows "No plans yet". Choose **Add account**, or pick a suggested tool, to start tracking one.

![Plans & limits before any plan is added.](../assets/walk-observer-node/shots/08-plans.png)

Under Advanced, Cache tracks prompt-cache hits and Analysis gathers headline charts such as spend per day and cache savings.

# Cost by email

The Daily Briefing page (yesterday in one page, with suggestions you can apply and undo) ships in the individual build of Observer; this build has no Briefing page.

`observer digest send --dry-run`{{idx:digest}} composes the personal cost digest for the last completed period (`[digest].frequency`, weekly by default): spend per tool and per model with the change from the period before. `--dry-run` prints it and sends nothing; a real send needs `[email].enabled` and a recipient in `[digest].to` (or `[email].to`).

# See what your tools did

By the end of this chapter you will be able to look up any action, compare tools and projects, and find a past error.

## Actions, Tools and Projects

- **Actions**{{idx:Actions}} is a flat log of every recorded tool call. Filter by action type on the left and click a row for detail.
- **Tools**{{idx:Tools}} shows activity and success rate per AI tool. Its Coverage tab lists which supported tools Observer found.
- **Projects**{{idx:Projects}} lists each project with its sessions, actions and spend. "folder gone" means the folder is no longer on disk.

![Actions: every tool call across sessions, filtered by action type.](../assets/walk-observer-node/shots/14-actions.png)

![Tools: how much each AI tool does and how often it succeeds.](../assets/walk-observer-node/shots/15-tools.png)

![Projects: spend and activity per project.](../assets/walk-observer-node/shots/22-projects.png)

## Search

Search{{idx:Search}} finds text in captured command output, test failures and error messages. Press Cmd+K or Ctrl+K, or open **Search**, and type. The match is highlighted; **Session →** opens the session it came from.

![Search for "retry": the match is highlighted and Session → opens its session.](../assets/walk-observer-node/shots/23-search.png)

## Compression and Routing

Both pages need the proxy (see [Connect your tools](#connect-your-tools)).

- **Compression**{{idx:Compression}} shows what the proxy saved by trimming request context. It reads zero until a tool is routed through the proxy. The banner at the top has a **Configure now** button.
- **Routing**{{idx:Routing}} shows model-routing decisions, what a cheaper-model policy would have saved, and a health board for each model. The policy is off by default. Pick a template and choose **Preview savings** to replay your own recent turns; this changes nothing.

![Compression before any tool is routed through the proxy: zero savings and a banner to configure it.](../assets/walk-observer-node/shots/16-compression.png)

![Routing: advice and decisions, with the policy in advise mode.](../assets/walk-observer-node/shots/17-routing.png)

## Terminals

**Terminals** has a Workspace tab, a grid of live terminals for your agents. Starting a fresh agent from the dashboard is off until you enable it under Terminals > Settings. On the Sandboxes tab, with no SandHold node connected, you see "No node is connected" and gives the command `observer sandbox connect`{{idx:sandbox}}. The connect steps are in [the SandHold guide](guide:sandhold).

![Terminals, Sandboxes tab: no node connected, with the command to run.](../assets/walk-observer-node/shots/25-terminals-sandboxes.png)

Remote{{idx:Remote}} (under Advanced) opens the dashboard on your phone over Tailscale, read-only. It is off by default and takes effect after a daemon restart.

# Security guard

By the end of this chapter you will know whether the guard is watching, in which mode, and what it has found.

Security{{idx:Security guard}} is the guard: a set of built-in rules, such as destructive commands and secrets leaving the machine, applied to each action your tools take. The page shows the posture, the verdicts in the last 24 hours and 7 days, and whether the audit chain is intact. The posture is one of Off, Observe or Enforce, set on the Mode card. In Observe the guard records and warns but never blocks. It starts in Observe.

![Security: posture, recent verdicts and audit-chain status.](../assets/walk-observer-node/shots/18-security.png)

The same state is available in a terminal:

```console
$ observer guard status
Guard:        on
Mode:         observe
Strict:       false (fail-open on guard internal error)
Verdicts (24h): 0 total, 0 enforced
Audit chain:  OK (0 rows verified)
[exit 0]
```

**Code security** shows scanner findings, whether any commit is blocked, and which scanners are off. Choose **Scan...** to start a scan.

![Code security: findings, blocked commits and scanner coverage.](../assets/walk-observer-node/shots/20-code-security.png)

> **Note** The sidebar may also list Policies and Egress. Those are for organizations. On a personal install they show a message that the feature "is not in this build". Ignore them.

# Connect your tools

By the end of this chapter your AI tools will report through Observer's hooks, proxy and, if you choose, MCP server.

## Supported tools

Observer has about 50 adapters{{idx:adapter}}, one per supported tool, including Claude Code, Codex, Cursor, GitHub Copilot, Gemini CLI, Cline and Aider. `observer adapters` prints what each adapter can capture: proxy, hook, MCP, native files or token counts.

## Register hooks and MCP

Run `observer init`{{idx:observer init}}. With no options it selects every tool it detects; on a terminal it first shows a checklist. It registers Observer's hooks, the MCP server and the proxy route with each tool. Add `--dry-run` to print the intended changes without writing files. `--skip-hooks`, `--skip-mcp` and `--skip-proxy-route` leave one part out.

The MCP server{{idx:MCP}} lets an agent ask what another agent already read, ran or broke in the same repository. It adds tool descriptions to every turn, so skip it with `--skip-mcp` if you do not want that.

## Route a tool through the proxy

Routing a tool through the proxy gives provider-exact token counts and unlocks Compression and the limit gauge.

1. Open **Compression** in the dashboard.
2. Click your tool's status pill.
3. Choose **Route through the observer proxy**. Observer previews the change and writes it only when you confirm.

For one-off use, launch the tool through Observer instead: `observer claude`, `observer codex`, `observer aider`, `observer gemini` and similar commands start the tool with its traffic routed through the proxy. The default proxy port is 8820. For Claude Code you can also set `ANTHROPIC_BASE_URL` to the proxy address yourself.

> **Note** The footer of the sidebar says "Capturing · proxy" followed by a port. It shows the port from your configuration. If you started Observer with `observer start --port`, the proxy listens on that port instead.

## Change settings

**Settings** edits the live `config.toml`. Each section is tagged hot (applies at once), soft (applies to new sessions) or restart. From a terminal, use `observer config set`{{idx:observer config}}:

```console
$ observer config set --yes routing.mode advise
set routing.mode = advise (saved to .../home/.observer/config.toml)
no running daemon detected on the dashboard port - applies on next start (or dashboard save)
[exit 0]
```

![Settings: every config.toml option, grouped in sections.](../assets/walk-observer-node/shots/27-settings.png)

# Privacy, telemetry and consent

By the end of this chapter you will know what Observer keeps, what can leave your machine and how to switch each path off.

## What stays on your machine

Observer's data lives in `~/.observer/`. The **Privacy**{{idx:Privacy page}} page lists what is stored and what never is. Stored: action metadata, capped output excerpts, token usage and failure context. Never stored: full file contents, full command outputs, and credentials. Its **Scrub tester**{{idx:scrub tester}} lets you paste text and choose **test scrub** to see what would be redacted. Nothing you paste is stored.

![Privacy: what is stored locally, what never is, and the scrub tester.](../assets/walk-observer-node/shots/30-privacy.png)

The **You** page shows this machine and your consents. In a terminal, `observer privacy`{{idx:observer privacy}} prints every listening socket and every outbound path, with its on or off state for your configuration.

## What can make a network call

Outside the proxy that forwards your own requests unchanged to your provider, the default install makes three requests of its own. Two carry none of your data: a daily download of the public model price table from superbased.app, and a bare connection warm-up when the proxy starts. The third is usage telemetry, described next, which carries counts only. Turn the price download off with `[pricing.feed] enabled = false`. Everything else is off until you turn it on, for example cloud sign-in, `observer enroll`, the email digest and the OpenTelemetry exporter.

## Usage telemetry

Usage telemetry{{idx:telemetry}} means counts about how the program is used, as opposed to your session content. Observer sends it to SuperBased Cloud by default, at the `baseline` level. There are four telemetry levels{{idx:telemetry levels}}:

| Level | What leaves the machine | How it is chosen |
|---|---|---|
| **off** | Nothing | The switch in Settings, Account, `observer telemetry consent off`, `OBSERVER_TELEMETRY=off`, or `[telemetry] enabled = false` |
| **baseline** | Counts, sizes and timings only: daily activity, sessions and how long they ran, tool-use counts, token totals, error classes, the Observer version and operating system, and for each prompt the model family, the sizes, the cache share and the time taken. No prompt or output text, file paths, project names or commands | On by default |
| **enrichment** | Reserved for sharing you opt in to. Today it sends what `baseline` sends | `observer telemetry consent enrichment` |
| **deep** | `baseline` plus shortened, scrubbed command lines and tool arguments, which the server keeps for at most 90 days | `observer telemetry consent deep`, which shows its own disclosure first |

The first time Observer starts it prints a telemetry notice{{idx:telemetry notice}} that says what is sent, where it goes, and how to see it, delete it or turn it off. The dashboard shows the same notice as a banner until you dismiss it. The first batch leaves about 15 minutes after that start, and one follows about every 15 minutes while Observer runs.

| Command | What it does |
|---|---|
| `observer telemetry show` | Shows, as the running Observer sees them, the level, whether the collector is on, whether it sends, the address it sends to, and whether the kill switch is set |
| `observer telemetry consent <level>` | Prints what each level sends, then saves the choice |
| `observer telemetry data` | Shows what SuperBased Cloud holds for this machine; `--full` lists every event |
| `observer telemetry delete --yes` | Deletes what SuperBased Cloud holds for this machine |
| `observer telemetry disable` / `enable` | Stops or starts the sending loop without changing the level |
| `observer telemetry register --code <code>` | Points this machine at a telemetry server your organisation runs |
| `observer telemetry link` | Shows this machine's linked machines; `new`, `join <code>`, `leave` and `remove <install-id>` manage them |
| `observer telemetry view-token` | Lists this machine's view tokens; `create [--group] [--ttl 7d] [--open]` makes one that opens your own telemetry in a browser, `revoke <id>` or `--all` ends them |
| `observer telemetry reset-id --yes` | Starts a new install ID; earlier history can no longer be reached |

```console
$ observer telemetry show
consent tier:  baseline
collector:     enabled
state:         on by default at the content-free baseline tier; turn it off with observer telemetry consent off or the switch in Settings, Account
source:        the running daemon
endpoint:      https://cloud.superbased.app (default)
batch:         every 900s ±10%, cap 262144 bytes compressed
```

When Observer is not running, or `show` cannot reach it, the `source` line says `this shell` and `show` ends by saying it cannot tell what is being sent.

The install is identified by an ID derived from a key that Observer creates on your machine. It needs no account and is not derived from your hardware.

### Turning usage telemetry off and on

1. To stop, turn off the switch on the Usage telemetry card in the dashboard (Settings, Account), or run `observer telemetry consent off`. It takes effect at once, also in an Observer that is already running, and events prepared but not yet sent are dropped.

   ```console
   $ observer telemetry consent off
   ...
   consent tier set to off.
   ```

2. To stop everything without changing the setting, start Observer with `OBSERVER_TELEMETRY=off`{{idx:kill switch}}. `observer telemetry show` then shows `kill switch:   ENGAGED in the running daemon (it was started with OBSERVER_TELEMETRY set): nothing is emitted or sent`. The variable works only in the environment Observer starts in: setting it in another shell and running `show` there stops nothing, and `show` says the running daemon was started without it.
3. To turn it back on, turn the switch on again, or run `observer telemetry consent baseline`. A running Observer starts sending within a minute, with no restart. This works even when SuperBased Cloud cannot be reached at that moment.

### Seeing your machines together

You can link your machines and see their usage on the telemetry server's web page from any device. cloud.superbased.app offers it, and `observer telemetry link` says whether your telemetry server does. To link machines{{idx:link code}}, make a link code on one of them and paste it on the others:

1. On the first machine, open Settings, Account and choose **Make a link code** on the Usage telemetry card, or run `observer telemetry link new`. Choose **Copy**.
2. On each other machine, paste the code in the same card and choose **Link with code**, or run `observer telemetry link join <code>`.
3. The card lists the linked machines with their last 30 days of sessions, prompts, tool calls and tokens. **Open on the web** opens the same view in a browser; on another device, open `/machines` on the telemetry server and paste the code.

Anyone who has the code can see those usage counts and join from a machine of their own. A machine that joins is linked like yours: it can replace the code, remove machines and make a view token for the linked machines (below). So give the code only to people who may see your usage, and treat it like a share link: **New code** replaces it, **Remove** takes a machine out and replaces the code too, so the removed machine cannot come back with the old one, and `observer telemetry link leave` unlinks this machine.

### Seeing your own telemetry{{idx:view token}}

You can look at everything this machine sent on the telemetry server's own page. cloud.superbased.app offers it, and the card and `observer telemetry view-token create` say whether your telemetry server does (`observer telemetry data` shows what it holds). The page shows your machines, the models and tools you used, errors, your raw events, and reports that compare two periods or your machines and export your events as CSV or JSON.

1. Open Settings, Account, and on the Usage telemetry card under **See your own telemetry** choose **This machine** or **My linked machines**.
2. Choose **Open my telemetry**. The telemetry server's `/me/telemetry/` page opens in a new tab, already signed in.

From a terminal, `observer telemetry view-token create` prints a token and the page to paste it into (`--group` for the machines linked with this one when the token is made, `--ttl 24h` up to `30d`, default `7d`, `--open` to open the page). Only this machine can make a view token: it proves itself with the key it makes only for usage telemetry (version 1.49.1 used its device key). A view token is read-only and expires. It shows only this machine, or, made with `--group` or **My linked machines**, the machines that were linked with this one when it was made, while this one stays linked; a machine that joins later is not in it. **Revoke** on the card, `observer telemetry view-token revoke <id>`, or **Revoke and sign out** on the page ends it at once (the page ends only the token in use), and `observer telemetry reset-id` or `delete` ends every one. Anyone with a token can see that telemetry until it ends, so do not share it. The token never appears in a web address that is sent to a server.

Observer counts only activity from after telemetry was last turned on. Time when it was off is never counted later, and on a new install nothing from before the first start is counted.

> **Note** Usage telemetry that is on by default arrives with version 1.49.1. In this fork it is on by default on every machine, signed in to SuperBased Cloud or not, with a one-time notice that does not hold the first batch back (owner rulings of 14 and 15 December 2026); `enrichment` and `deep` still need the developer's consent. In releases before it, the Enterprise build has usage telemetry off until a developer turns it on, and the individual build has no `observer telemetry` command.

{{if:edition=public}}
> **Note** We tested the default level, the notice and the consent commands on the build of 14 November 2026. Sending to SuperBased Cloud, `observer telemetry data` and `observer telemetry delete` were not tested, because its telemetry service was not yet running. They are on the replication checklist.
{{else}}
> **Note** We tested the default level, the notice and the consent commands on the build of 14 November 2026, and registration with a code and a first batch against a telemetry server of our own. Sending to SuperBased Cloud, `observer telemetry data` and `observer telemetry delete` were not tested, because its telemetry service was not yet running.
{{endif}}

## Cloud Intelligence (optional)

Cloud Intelligence{{idx:Cloud Intelligence}} is a separate, signed-in service that names and tags your finished sessions in the background. The header shows "Cloud: not signed in" until you sign in. The `observer cloud` commands (`login`, `enable`, `disable`, `logout`, `delete-account`) are the only code that talks to the hosted service, and nothing is uploaded without a consent you gave. Use `observer cloud login` and then `observer cloud enable`, or the buttons under Settings, Cloud Intelligence.

In the web portal{{idx:portal}} you sign in with **Continue with your SuperBased account**. Signing in uploads nothing from your machine.

![The portal sign-in page: one button, and no upload at sign-in.](../assets/walk-observer-node/shots/31-portal-signed-out.png)

After your first sign-in you choose what the service may do. "Name and tag my sessions" is required. "Community cohort benchmarking" and "Short excerpts of my prompts and outputs" are optional and off. Choose **Continue** to save.

![First-run consent: one required purpose and two optional ones that start off.](../assets/walk-observer-node/shots/32-portal-consent-setup.png)

The portal then offers Overview, Sessions, Usage, Community, Billing and Privacy & devices. **Privacy & devices** has tabs for Devices (with **Revoke**), Consents, Export and Delete my data.

![Privacy & devices: change consents, revoke a device, export or delete your hosted data.](../assets/walk-observer-node/shots/39-portal-privacy.png)

# Uninstall

To remove Observer's hooks, MCP entries and proxy route from your tools, run `observer uninstall`{{idx:observer uninstall}}. Add `--dry-run` first to see the changes without writing files. Add `--purge` to delete `~/.observer/` too, which removes your database and configuration. To remove everything, run:

```console
$ observer uninstall --all --purge
```

To remove the program itself, use the channel you installed it with.

# Troubleshooting

| What you see | What to do |
|---|---|
| `observer doctor` warns `no hook_checksums.json yet` or `no MCP registrations found` | Run `observer init`. |
| `scan complete: files_processed=0` and `no adapters detected - nothing to do` | No supported tool has left session files yet. Use a tool once, then run `observer scan`. |
| Compression shows zero savings and a banner | No tool is routed through the proxy. Follow [Route a tool through the proxy](#route-a-tool-through-the-proxy). |
| Plans & limits says "No plans yet" | Nothing is tracked yet. Choose **Add account**. |
| Terminals says starting a fresh agent is off | Enable it under Terminals > Settings. |
| Sandboxes says "No node is connected" | Run `observer sandbox connect`. See [the SandHold guide](guide:sandhold). |
| Policies or Egress say they are not in this build | They are for organizations. Ignore them. |
| `observer config set` says no running daemon was detected | The change applies the next time you start Observer. |
| The dashboard does not open on port 8081 | Another program may hold that port. Start with `observer start --dashboard-addr 127.0.0.1:8092` or another free port. |

# Reference

## Commands

| Command | What it does |
|---|---|
| `observer start` | Runs the proxy, watcher and dashboard. Options: `--port`, `--dashboard-addr`, `--no-open`. |
| `observer scan` | Reads session files once. |
| `observer init` | Registers hooks, MCP and proxy route. |
| `observer doctor` | Health checks. |
| `observer cost` | Spend per model, last 30 days. |
| `observer digest send` | Composes the personal cost digest email; `--dry-run` prints it. |
| `observer config set <key> <value>` | Edits `config.toml`. |
| `observer guard status` | Guard mode and audit-chain state. |
| `observer privacy` | Lists sockets and outbound paths. |
| `observer cloud …` | Cloud Intelligence sign-in and control. |
| `observer sandbox …` | Sandbox backends and SandHold connect. |
| `observer uninstall` | Removes registrations; `--purge` deletes your data. |

`observer --help` lists every command.

Almost every command has a twin in the dashboard. The dashboard page calls the same route as the command, with the same checks. Some examples: hold or release a session on **Sessions**; stop a run on **Terminals**; read the retrieval log, archive status, code index and held sessions on **Settings**; turn telemetry on or off on **Settings > Usage telemetry**. The commands with no twin are the ones that need your terminal, start or stop the dashboard itself, or read local files. `docs/cli-web-parity.md` lists them with the reason.

## Limits

- Observer shows history only for tools that save it, and exact token counts only for traffic that goes through the proxy.
- `observer doctor` reports the database size against a 2048 MB figure (the `db.size` line).
- The sample data in the pictures includes future-dated days, so some pages show "future" as a time. Real data does not.
