# Agent Scheduler

A lightweight, **zero-dependency** local service and Web UI for managing crontab-scheduled [`pi`](https://pi.dev) AI agent jobs — such as nightly reflection over your agent conversations to create or improve skills, prompts, and workflows.

Built entirely with the Go standard library (`net/http`, `embed`, `os/exec`) and vanilla HTML/CSS/JS — **0 third-party Go modules, 0 npm packages, 0 CDN scripts**.

## Features

- **Crontab Scheduling**: Standard 5-field crontab expressions (`min hour dom month dow`) with ranges, steps, lists, month/weekday names, IANA timezones, and descriptors (`@hourly`, `@daily`, `@weekly`, `@monthly`, `@yearly`, `@every 30m`).
- **Native Pi JSONL Runner**: Invokes `pi --mode json ... -- <prompt>` with process-group timeout & cancellation (`SIGTERM` → `SIGKILL`), model/thinking/skills/tools/`--approve`/`--no-session` options, and environment overrides.
- **Live Streaming Web UI**:
  - Create, edit, toggle, delete, and manually trigger jobs ("Run Now").
  - Live cron preview showing the next 5 scheduled run times.
  - Model autocomplete populated from `pi --list-models`.
  - Real-time SSE Run Inspector reconstructing streaming assistant output, collapsible thinking blocks, tool calls (args, output, duration, status), token/cost totals, and searchable raw JSONL.
  - Dark & light theme toggle.
- **Crash-Safe Local Storage**: Atomic JSON persistence (`jobs.json`, `runs/<id>.json`) and append-only NDJSON event logs (`runs/<id>.jsonl`), with automatic reconciliation of interrupted runs on daemon restart.

## Quick Start

```bash
# Build the single static binary
make build

# Run locally (binds to 127.0.0.1:8787 by default)
./bin/agent-scheduler
```

Open **http://127.0.0.1:8787** in your browser. On first launch, a **disabled** starter job (`Daily Agent Reflection & Skill Improvement`) is seeded as an example you can customize, test with **Run Now**, or enable.

### CLI Flags & Environment Variables

| Flag | Environment Variable | Default | Description |
|---|---|---|---|
| `-addr` | `AGENT_SCHEDULER_ADDR` | `127.0.0.1:8787` | HTTP listen address |
| `-data-dir` | `AGENT_SCHEDULER_DATA_DIR` | `~/.local/share/agent-scheduler` | Storage directory for `jobs.json` and `runs/` |
| `-pi-bin` | `AGENT_SCHEDULER_PI_BIN` | `pi` | Path or name of the `pi` executable |
| `-seed` | — | `true` | Seed starter reflection job if `jobs.json` does not exist |

## Running as a systemd User Service

```bash
make install-user
systemctl --user daemon-reload
systemctl --user enable --now agent-scheduler
systemctl --user status agent-scheduler
```

View logs:

```bash
journalctl --user -u agent-scheduler -f
```

## API Overview

| Method & Path | Description |
|---|---|
| `GET /api/status` | Service health, Pi version, job/run counters |
| `GET /api/pi/models` | Available models from `pi --list-models` (`?refresh=1` to bypass cache) |
| `POST /api/cron/preview` | Validate a cron expression & timezone and return the next N run times |
| `GET /api/jobs` | List all jobs with computed `nextRunAt`, `lastRun`, and `activeRuns` |
| `POST /api/jobs` | Create a new scheduled job |
| `PUT /api/jobs/{id}` | Update a job |
| `DELETE /api/jobs/{id}` | Delete a job (keeps historical runs) |
| `POST /api/jobs/{id}/toggle` | Enable or disable a job's schedule |
| `POST /api/jobs/{id}/run` | Trigger a manual run (`?force=1` bypasses `forbid` concurrency policy) |
| `GET /api/runs` | List runs (`?jobId=...&limit=...`) |
| `GET /api/runs/{id}` | Get run metadata |
| `DELETE /api/runs/{id}` | Delete a finished run and its event log |
| `POST /api/runs/{id}/cancel` | Cancel an active run |
| `GET /api/runs/{id}/events` | Fetch all recorded JSONL events for a run |
| `GET /api/runs/{id}/stream` | Live Server-Sent Events stream (`run`, `pi`, `done`) |

## Development

```bash
make vet
make test
```

## License

Licensed under the [MIT + NO CLAUDE License (MITNC-1.0)](LICENSE).
