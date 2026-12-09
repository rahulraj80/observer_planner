---
title: Reading your AI coding tools in the Observer dashboard
kicker: SuperBased Observer, individual build · the local dashboard · step by step
out: web/public/guide
shots: web/public/guide/img
img_url: img/
twin: Same from a terminal
sources: README.md, ADDING_BRIEFING_PLANNER.md
home: /|← Back to the dashboard
---

**Current as of 2026-12-09, build b79b4b9d67.**

The dashboard, page by page: what each page is for, why you use it, what it looks like, and the same from a terminal. This is the individual build of Observer: one person, one machine, no account needed. It has the Daily Briefing and its tour; it has no organization console, and the AI Apps pages are not part of this edition. The pictures come from a test machine filled with sample data (`observer demoseed`); names, paths and numbers are examples. This page is built from `guide-site/dashboard.md` in the repo by `guide-site/build.py`.

> ### What Observer is
> A program on your own computer that watches the AI coding tools you already use (Claude Code, Codex, Cursor and many more) and records what they did and what it cost, in one database under `~/.observer/`. It never stores full file contents, full command output or credentials, and it scrubs secret-shaped strings before anything is written.

## 1. Start {#start}

Install once, start the daemon, and the dashboard opens at `http://127.0.0.1:8081`.

### Start Observer and open the dashboard
Page: http://127.0.0.1:8081
What: `observer start` runs the proxy (port 8820), the file watcher and this dashboard. `observer scan` reads the history your tools already left on disk; `observer doctor` checks the install.
Why: Everything below reads from the local database the daemon fills.
![Overview on a machine with sample data](02-overview.webp "test data")
```twin
observer start
observer scan
observer doctor
```

### This guide
Page: sidebar → Guide
What: The Guide link at the foot of the sidebar opens this page. The Briefing tour (Analyze group) is a separate page about the Daily Briefing loop.
Why: Help that ships with the build you run, so it describes what you have.
![The Guide link at the foot of the sidebar](23-guide-link.webp "test data")

## 2. Read the dashboard {#read}

The sidebar lists Overview, Briefing, Live, Sessions, Cost, Terminals, Security and Code security, an Advanced group with the rest, and Requests, You, Privacy and Settings at the bottom.

### Overview
Page: /
What: Spend, sessions, actions and proxy turns for the selected window (30 days by default), a getting-started card, tool coverage and daily charts. The filter row changes window, tool, project and model.
Why: The one page that answers "how much, on what, and is it going up".
![Overview: the headline numbers and the getting-started card](02-overview.webp "test data")
```twin
observer cost
```

### Live
Page: /live
What: One card per session with activity in the last 15 minutes; it refreshes every few seconds. Empty until a tool is working.
Why: See what your agents are doing right now.
![Live with no session running](03-live.webp "test data")

### Sessions
Page: /sessions
What: One row per AI coding session (tool, project, models, start, tokens, cost), with filters, favourites and a calendar view. Click a row for its detail: cost, actions, elapsed time and tokens, and tabs for messages, cost and limits, cache, tasks and MCP calls.
Why: Find any session and see exactly what it did and cost.
![Sessions: one row per session](04-sessions.webp "test data")
![Session detail](05-session-detail.webp "test data")
```twin
observer sessions calendar
observer briefing session <id>
```

## 3. Cost and limits {#cost}

What you spent, on which model, and how much of each plan is left.

### Cost
Page: /cost
What: Spend split into net input, cache read, cache write and output tokens, with tabs Overview, By model, Budgets and Statement (a monthly usage statement you can print or save as PDF).
Why: Know where the money goes.
![Cost: the token buckets and spend per day](06-cost.webp "test data")
```twin
observer cost
```

### Plans and limits
Page: /plans (Advanced)
What: How much of each coding plan or API balance is left. Empty at first ("No plans yet"); Add account starts tracking one, and the Track more list suggests the plans of the tools you use.
Why: Avoid running out of a plan mid-task.
![Plans & limits before any plan is added](07-plans.webp "test data")
```twin
observer plans
```

### Analysis
Page: /analysis (Advanced)
What: Spending insights for the window: month to date, dollars per output, cache efficiency, burn rate, top model, waste and budget, with tabs for the spend trend, when and cache, what changed, top sessions, routing, output and tasks.
Why: The reasons behind the Cost page's numbers.
![Analysis: the headline tiles](08-analysis.webp "test data")
```twin
observer analysis headline
observer analysis top-sessions
```

## 4. The Daily Briefing {#briefing}

Yesterday in one page, with suggestions you can apply and undo. This page is what the individual build adds to the stock Observer.

### Read the briefing
Page: /briefing
What: A short story of the day, open questions, tiles for spend, sessions, turns, active hours, cache hit rate and error turns, and actions with the saving each one claims. A date field picks another day; Sections chooses which blocks show.
Why: Five minutes a day to see what changed and what could be cheaper.
![Briefing: one day in one page](09-briefing.webp "test data")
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
![Ask and analyze at the foot of the Briefing: ask about this day, ask about past sessions, coaching and failure diagnosis](24-briefing-ask-analyze.webp "test data")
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
What: The six-step loop the briefing runs (sense, learn, surface, act, measure, reinforce), how to run the seeded demo, and what this build added to the stock Observer.
Why: The why behind the briefing, on one page.
![The Briefing tour](10-briefing-tour.webp "test data")
```twin
observer demoseed --days 5
```

## 5. What your tools did {#tools}

Every action, per tool and per project, and search across them.

### Actions, Tools and Projects
Page: /actions, /tools, /projects (Advanced)
What: Actions is a flat log of every recorded tool call, filtered by type. Tools shows activity and success rate per AI tool (its Coverage tab lists the tools found on this machine). Projects lists sessions, actions, spend and commits per project folder.
Why: Compare tools and projects, and look up any single action.
![Actions: every tool call across sessions](11-actions.webp "test data")
![Tools: activity and success rate per tool](12-tools.webp "test data")
![Projects: spend and activity per project](13-projects.webp "test data")
```twin
observer actions list
observer tools breakdown
observer projects list
observer adapters
```

### Search
Page: /search (Cmd+K or Ctrl+K)
What: Full-text search over captured command output, test failures and error messages, built from short excerpts; a result opens the session it came from.
Why: Find the past error you half remember.
![Search before a query](14-search.webp "test data")
```twin
observer search "connection refused"
```

### Compression and Routing
Page: /compression, /routing (Advanced)
What: Compression shows what the proxy saved by trimming request context (zero until a tool is routed through the proxy; Configure now). Routing shows the model-routing decisions, what a cheaper-model policy would have saved (Preview savings replays your own turns and changes nothing) and a health board per model.
Why: Both pages turn cost into decisions; neither changes anything until you choose.
![Compression before any tool is routed through the proxy](15-compression.webp "test data")
![Routing: decisions and would-have savings in advise mode](16-routing.webp "test data")
```twin
observer claude          (starts Claude Code with its traffic through the proxy)
observer routing savings
observer routing simulate
```

### Terminals
Page: /terminals
What: A grid of live terminals for your agents, with tabs for sandboxes, settings and the arena. Fresh launches are off until you turn them on in Terminals → Settings; the Sandboxes tab connects a SandHold node.
Why: Run and watch agents from one place.
![Terminals with no terminal open](20-terminals.webp "test data")
```twin
observer terminals
observer sandbox connect
```

## 6. Security {#security}

The guard and the code scanners.

### Security guard
Page: /security
What: Rules applied to every action an agent takes (destructive commands, secrets leaving the machine and more); the posture (off, observe, enforce), verdicts in the last 24 hours and 7 days, and whether the audit chain is intact. It starts in observe: it records and warns, it does not block.
Why: Know whether anything risky happened and whether the record of it can be trusted.
![Security: posture, verdicts and audit chain](18-security.webp "test data")
```twin
observer guard status
```

### Code security
Page: /code-security
What: Scanner findings, whether any commit is blocked, and which scanners need attention; Scan… starts a scan. Tabs list findings, projects, coverage, scanners, exceptions and baselines.
Why: Catch what an agent wrote before it ships.
![Code security with no open issue](19-code-security.webp "test data")
```twin
observer security scan
```

## 7. Settings and privacy {#settings}

Your configuration and what stays on your machine.

### Settings
Page: /settings
What: Edits the live `config.toml`; each section is tagged hot (at once), soft (new sessions) or restart, and the prior file is kept as `.bak`. Components lists what runs on this machine.
Why: Every option in one place, with the same effect as the command line.
![Settings: every config.toml option](21-settings.webp "test data")
```twin
observer config set --yes routing.mode advise
```

### LLM analysis connections
Page: /settings → LLM analysis
What: The model connections the briefing's questions use. Find local model servers adds a keyless connection for an Ollama, vLLM or llama.cpp server running on this machine; the list under it shows each connection in use (enabled, roles, inert until Allow remote is on); Remove takes one out of `config.toml`. A key for a remote provider goes to the OS keychain and is never shown back.
Why: Point the briefing at a model you choose, local first.
![Settings, LLM analysis: Find local model servers and Add a connection (none saved yet)](25-llm-connections.webp "test data")
```twin
observer llm list
observer llm setup
observer llm remove <id>
```

### Reports, turn kinds and demo data
Page: /settings → Health, Backfill and Storage
What: Health has Latency, errors and cache by model: response-time percentiles, error rates with the most common errors, and cache savings per model over 7, 30 or 90 days. Backfill has Turn kinds: how many turns are chat, agentic and so on, with Preview and Fill missing kinds for turns the router did not classify. Storage has Load demo data, which asks twice and then writes made-up activity from synthetic users into this database (a new load replaces the previous demo rows, not your own).
Why: Check model speed and errors, fill in turn kinds after an upgrade, or give a demo without real data.
![Settings, Health: latency, errors and cache by model (the sample data has no timed turns)](26-health-reports.webp "test data")
![Settings, Backfill: Turn kinds with Preview and Fill missing kinds](27-backfill-turn-kinds.webp "test data")
![Settings, Storage: Load demo data (past days, future days, users)](28-storage-demo-data.webp "test data")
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
What: What is stored locally, what is never stored, what may leave the machine and how to turn it off, plus the Scrub tester (paste text and see what the scrubber would redact; nothing is stored).
Why: See for yourself what Observer keeps and sends.
![Privacy and the scrub tester](22-privacy.webp "test data")
```twin
observer privacy
```

### Usage telemetry
Page: /settings → Account → Usage telemetry
What: This build sends content-free usage counts, sizes and timings unless you turn it off; the card switches it off or picks a level, and links your machines. `OBSERVER_TELEMETRY=off` in the daemon's environment keeps it off whatever the setting says.
Why: You decide what leaves the machine.
```twin
observer telemetry consent off
```

### See your own telemetry
Page: /settings → Account → Usage telemetry → See your own telemetry
What: Choose **This machine** or **My linked machines**, then **Open my telemetry**. Observer asks the telemetry server for a one-day, read-only view token (only this machine can make one, with its device key) and opens the server's `/me/telemetry/` page in a new tab, already signed in: your machines, models and tools, errors, your raw events, and reports (compare two periods, per machine, CSV or JSON export). The token goes to the page after `#` in the address, which a browser never sends to a server, and the page removes it at once. The table lists this machine's view tokens with **Revoke**; **Revoke all** ends every one. A change made by an AI agent is refused.
Why: Look at exactly what this machine sent, and only that, from any browser.
![See your own telemetry: scope, Open my telemetry and this machine's view tokens; the red line is the agent block](dash-telemetry-view.webp "test data")
```twin
observer telemetry view-token create --open
observer telemetry view-token ls
observer telemetry view-token revoke --all
```
