---
title: Reading your AI coding tools in the Observer dashboard
kicker: SuperBased Observer · the local dashboard · step by step
out: web/public/guide
shots: web/public/guide/img
img_url: img/
twin: Same from a terminal
sources: docs/user-guides/observer-individual/guide.md
home: /|← Back to the dashboard
---

**Current as of 2026-12-09, build 3f6420e0fd.**

The dashboard, page by page: what each page is for, why you use it, what it looks like, and the same from a terminal. The pictures were taken on 2026-12-09 from a test machine with a temporary home folder filled with made-up sample activity (dates run a few weeks ahead, so some rows say "future"); addresses, names and numbers are examples, and no real data is shown. The Search picture and three card pictures (cloud agent setup, framework coverage, handoffs) are from 2026-12-08; those pages have not changed since. This page is built from `docs/guide-site/dashboard.md` in the Observer repo by `docs/guide-site/build.py`; the full user guide is `docs/user-guides/observer-individual/guide.md`.

> ### What Observer is
> A program on your own computer that watches the AI coding tools you already use (Claude Code, Codex, Cursor and about 50 more) and records what they did and what it cost, in one database under `~/.observer/`. It needs no account. It never stores full file contents, full command output or credentials, and it scrubs secret-shaped strings before anything is written.

## 1. Start {#start}

Install once, start the daemon, and the dashboard opens at `http://127.0.0.1:8081`.

### Start Observer and open the dashboard
Page: http://127.0.0.1:8081
What: `observer start` runs the proxy, the file watcher and this dashboard. The Overview opens with a Get started card (what Observer found on this machine, sign in or continue without an account, your AI tools); its Take the 60-second tour button walks the five main pages, and Skip tour closes it.
Why: Everything below reads from the local database the daemon fills; `observer scan` reads history already on disk once.
![The Overview's Get started card with the tour's first step](01-welcome-tour.webp)
```twin
npm install -g @superbased/observer   (or: uv tool install superbased-observer)
observer start
observer scan
observer doctor
```

### This guide
Page: sidebar → Guide
What: The Guide link at the foot of the sidebar opens this page. The Briefing tour (Advanced, Insights) is a separate page about the Daily Briefing loop.
Why: Help that ships with the build you run, so it describes what you have.
![The Guide link at the foot of the sidebar](brief-23-guide-link.webp "test data")

## 2. Read the dashboard {#read}

The sidebar lists the pages: Overview, Briefing, Live, Sessions, Cost, Terminals, Security and Code security, a folded Advanced group (Actions, Tools, Projects, Plans, Search, Compression, Routing and more), and Requests, You, Privacy, Settings and this Guide at the bottom.

### Overview
Page: /
What: Spend, sessions, actions and API turns for the selected window (30 days by default), tool coverage and daily charts. The filter row changes window, tool, project and model.
Why: The one page that answers "how much, on what, and is it going up".
![Overview: the Get started card above the headline numbers](02-overview.webp)
```twin
observer cost
```

### Live
Page: /live
What: One card per session active in the last 15 minutes, with cost, tokens and latest actions; refreshes every 5 seconds. Open in Sessions jumps to the session.
Why: See what your agents are doing right now.
![Live: one card per active session](03-live.webp)

### Sessions
Page: /sessions
What: One row per AI-coding session (tool, project, models, start, elapsed, actions). Filter by text, Client and Ran. Click a row for its detail: cost, tokens, action breakdown, and a Messages tab with every model call and its tool calls.
Why: Find any session and see exactly what it did and cost.
![Sessions: one row per session](04-sessions.webp)
![Session detail: cost, token buckets and the action breakdown](05-session-detail.webp)
![Messages tab: the timeline of one session](06-session-messages.webp)

## 3. Cost and limits {#cost}

What you spent, on which model, and a statement you can send.

### Cost and the monthly statement
Page: /cost → Statement
What: Spend split into net input, cache read, cache write and output tokens; tabs Overview, By model, Budgets and Statement. Statement makes an "AI usage statement" for one month and project; Print / save as PDF.
Why: Know where the money goes and hand a client or employer a clean monthly record.
![Cost, Statement tab](07-cost-statement.webp)
```twin
observer cost
```

### Plans and limits
Page: /plans (Advanced)
What: How much of each coding plan or API balance is left. Empty at first ("No plans yet"); Add account starts tracking one.
Why: Avoid running out of a plan mid-task.
![Plans & limits before any plan is added](08-plans.webp)

### Analysis
Page: /analysis (Advanced, Insights)
What: Spending insights for the window: month to date, dollars per output, cache efficiency, burn rate, top model, waste and budget, with tabs for the spend trend, when and cache, what changed, top sessions, routing, output and tasks.
Why: The reasons behind the Cost page's numbers.
![Analysis: the headline tiles](brief-08-analysis.webp "test data")
```twin
observer analysis headline
observer analysis top-sessions
```

## 4. The Daily Briefing {#briefing}

Yesterday in one page, with suggestions you can apply and undo.

### Read the briefing
Page: /briefing
What: A short story of the day, open questions, tiles for spend, sessions, turns, active hours, cache hit rate and error turns, and actions with the saving each one claims. A date field picks another day; Sections chooses which blocks show.
Why: Five minutes a day to see what changed and what could be cheaper.
![Briefing: one day in one page](brief-09-briefing.webp "test data")
```twin
observer briefing opportunities
observer briefing justify
```

### Apply, pause and revert
Page: /briefing → an action → Apply
What: Apply writes the planned change to `config.toml` (for example `routing.mode advise → enforce`) after showing the plan; the action then offers pause, resume and revert, and every step is kept in the action ledger.
Why: A change is one click to make and one click to undo, and you can see afterwards what was applied when.
```twin
observer briefing plan <key>
observer briefing apply <key>
observer briefing ledger
observer briefing revert --key <key>
```

### Ask the briefing
Page: /briefing → Ask and analyze (at the foot of the page)
What: With a model connection set up (Settings → LLM analysis), the briefing can write its open questions with a model, answer a question about the day or about past sessions (from your own session summaries, never transcripts), write a coaching note and diagnose recurring failures. Opportunities in priority order lists the day's opportunities and can have the model reorder and group them; Session detail opens one of the day's top sessions; Changes the briefing made is the action ledger. Each model answer is one call; without a connection the briefing stays deterministic and these cards say where to add one.
Why: Questions about your own history, answered from it.
![Ask and analyze at the foot of the Briefing: ask about this day, ask about past sessions, coaching and failure diagnosis](brief-24-briefing-ask-analyze.webp "test data")
```twin
observer briefing ask "why did spend go up?"
observer briefing ask-past "when did I last fix the flaky test?"
observer briefing coaching
observer briefing diagnose
observer briefing triage
observer briefing session <id>
observer briefing ledger
```

### The Briefing tour
Page: /briefing-tour (Analyze → Briefing tour, or Tour on the Briefing page)
What: The six-step loop the briefing runs (sense, learn, surface, act, measure, reinforce), how to run the seeded demo, and what the briefing adds to the rest of the dashboard.
Why: The why behind the briefing, on one page.
![The Briefing tour](brief-10-briefing-tour.webp "test data")
```twin
observer demoseed --days 5
```

## 5. What your tools did {#tools}

Every action, per tool and per project, and search across them.

### Actions, Tools and Projects
Page: /actions, /tools, /projects
What: Actions is a flat log of every recorded tool call, filtered by type. Tools shows activity and success rate per AI tool (its Coverage tab lists the tools found). Projects lists sessions, actions and spend per project.
Why: Compare tools and projects, and look up any single action.
![Actions: every tool call across sessions](14-actions.webp)
![Tools: activity and success rate per tool](15-tools.webp)
![Projects: spend and activity per project](22-projects.webp)
```twin
observer adapters
```

### Search
Page: /search (Cmd+K or Ctrl+K)
What: Finds text in captured command output, test failures and error messages; Session → opens where it came from.
Why: Find the past error you half remember.
![Search for "retry"](23-search.webp)

### Compression and Routing
Page: /compression, /routing
What: Compression shows what the proxy saved by trimming request context (zero until a tool is routed through the proxy; Configure now). Routing shows model-routing decisions, what a cheaper-model policy would have saved (Preview savings replays your own turns and changes nothing), and a health board per model.
Why: Both pages turn cost into decisions; neither changes anything until you choose.
![Compression before any tool is routed through the proxy](16-compression.webp)
![Routing: advice and decisions in advise mode](17-routing.webp)
```twin
observer claude   (starts Claude Code with its traffic through the proxy, default port 8820)
```

### Terminals and sandboxes
Page: /terminals
What: Tabs Workspace (a grid of live terminals for your agents), Sandboxes, Settings and Arena. Sandboxes shows this machine's sandbox backends and a SandHold node card: Use SandHold starts free on the public SandHold node, Connect or Another node joins one, and From the command line gives the same as `observer sandbox connect`.
Why: Run and watch agents, including in isolated sandboxes, from one place.
![Terminals, Sandboxes tab with no node connected yet](25-terminals-sandboxes.webp)
```twin
observer sandbox connect
```

## 6. Security {#security}

The guard and the code scanners.

### Security guard
Page: /security
What: Built-in rules (destructive commands, secrets leaving the machine) applied to every action; the posture (Off, Observe, Enforce), verdicts in the last 24 hours and 7 days, and whether the audit chain is intact. It starts in Observe: it records and warns, never blocks.
Why: Know whether anything risky happened and whether the record of it can be trusted.
![Security: posture, verdicts and audit chain](18-security.webp)
```twin
observer guard status
```

### Code security
Page: /code-security
What: Tabs Overview, Findings, Projects, Coverage, Scanners, Exceptions and Baselines: whether any commit is blocked, open critical and high issues, scanners needing attention; Scan… starts a scan. Framework coverage maps findings to security frameworks.
Why: Catch what an agent wrote before it ships.
![Code security, Overview: nothing blocked, no open issue](20-code-security.webp)
![Code security, Framework coverage: the web twin of the framework report](dash-framework-coverage.webp)

## 7. Settings and privacy {#settings}

Your configuration, what stays on your machine, and what may leave it.

### Settings
Page: /settings
What: Edits the live `config.toml` (a `.bak` of the previous version is kept); each section in the rail is tagged hot (at once), soft (new sessions) or restart, with About this section on the right.
Why: Every option in one place, with the same effect as the command line.
![Settings: every config.toml option](27-settings.webp)
```twin
observer config set --yes routing.mode advise
observer init --dry-run
```

### LLM analysis connections
Page: /settings → LLM analysis
What: The model connections the briefing's questions use. Find local model servers adds a keyless connection for an Ollama, vLLM or llama.cpp server running on this machine; the list under it shows each connection in use (enabled, roles, inert until Allow remote is on); Remove takes one out of `config.toml`. A key for a remote provider goes to the OS keychain and is never shown back.
Why: Point the briefing at a model you choose, local first.
![Settings, LLM analysis: Find local model servers and Add a connection (none saved yet)](brief-25-llm-connections.webp "test data")
```twin
observer llm list
observer llm setup
observer llm remove <id>
```

### Reports, turn kinds and demo data
Page: /settings → Health, Backfill and Storage
What: Health has Latency, errors and cache by model: response-time percentiles, error rates with the most common errors, and cache savings per model over 7, 30 or 90 days. Backfill has Turn kinds: how many turns are chat, agentic and so on, with Preview and Fill missing kinds for turns the router did not classify. Storage has Load demo data, which asks twice and then writes made-up activity from synthetic users into this database (a new load replaces the previous demo rows, not your own).
Why: Check model speed and errors, fill in turn kinds after an upgrade, or give a demo without real data.
![Settings, Health: latency, errors and cache by model (the sample data has no timed turns)](brief-26-health-reports.webp "test data")
![Settings, Backfill: Turn kinds with Preview and Fill missing kinds](brief-27-backfill-turn-kinds.webp "test data")
![Settings, Storage: Load demo data (past days, future days, users)](brief-28-storage-demo-data.webp "test data")
```twin
observer report latency
observer report errors
observer report cache
observer kinds stats
observer kinds backfill --dry-run
observer demoseed --days 5
```

### Privacy
Page: /privacy
What: What is stored locally, what is never stored, the network posture (what may leave this machine and how to turn it off), plus the Scrub tester (paste text, test scrub; nothing is stored).
Why: See for yourself what Observer keeps.
![Privacy and the scrub tester](30-privacy.webp)
```twin
observer privacy
```

### Usage telemetry
Page: /settings → Account → Usage telemetry
What: Turn usage telemetry (content-free counts, sizes and timings, sent with an install id) on or off, see and delete what was sent, reset the install id. A change made by an AI agent is refused ("Only a person does that").
Why: Telemetry is yours to control, and an agent cannot change it for you.
![Usage telemetry controls; the red line is the agent block](dash-telemetry-controls.webp)
```twin
observer telemetry disable
observer telemetry show
```

### See your own telemetry
Page: /settings → Account → Usage telemetry → See your own telemetry
What: Where the telemetry server offers it (the card says whether it does; cloud.superbased.app does), choose **This machine** or **My linked machines** (the machines linked with this one when the token is made), then **Open my telemetry**. Observer asks the telemetry server for a one-day, read-only view token (only this machine can make one, with the key it makes only for usage telemetry) and opens the server's `/me/telemetry/` page in a new tab, already signed in: your machines, models and tools, errors, your raw events, and reports (compare two periods, per machine, CSV or JSON export). The token goes to the page after `#` in the address, which a browser never sends to a server, and the page removes it at once. The table lists this machine's view tokens with **Revoke**; **Revoke all** ends every one. A change made by an AI agent is refused.
Why: Look at exactly what this machine sent, and only that, from any browser.
![See your own telemetry: scope, Open my telemetry and this machine's view tokens; the red line is the agent block](dash-telemetry-view.webp "test data")
```twin
observer telemetry view-token create --open
observer telemetry view-token ls
observer telemetry view-token revoke --all
```

### Storage: cold storage, held sessions, raw export
Page: /settings → Storage
What: Vacuum, Cold storage status and Restore, held sessions and their release, the MCP retrieval log (file, symbol, relation and stash lookups an AI tool made, and why a call was denied) with a confirmed Delete, Export raw rows, and Backups & restore.
Why: Manage how much is kept and take your data with you.
![Cold storage and held sessions](dash-held-sessions.webp)
![MCP retrieval log](dash-mcp-retrieval-log.webp)
![Export raw rows](dash-raw-export.webp)
```twin
observer archive status
observer sessions holds
observer mcp-audit list
observer export
```

### Cloud agent setup
Page: /settings → Connected tools → Cloud agent setup
What: Prepare a repository for cloud coding agents: preview the files first, then write them.
Why: The same as the command, with a preview before anything is written.
![Cloud agent setup](dash-cloud-agent-setup.webp)
```twin
observer cloud-session init
```

### Handoffs and the model value report
Page: /sessions (Handoffs), /routing (Model value report)
What: Handoffs lists sessions handed from one agent to another; the model value report compares what each model cost against what it did.
Why: Two more command-line reports, on the web.
![Sessions: Handoffs card](dash-handoffs.webp)
![Routing: Model value report](dash-model-value.webp)
```twin
observer handoff list
observer model-value
```

## On a phone {#phone}

Remote (under Advanced) opens the dashboard on your phone over Tailscale, read-only. It is off by default.
