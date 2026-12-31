# AGENTS.md

This file provides guidance to agents when working with code in this repository. See [TESTING.md](TESTING.md) for testing patterns and requirements.

## Project Overview

Goback is a PBS (Proxmox Backup Server) backup automation system written in Go. It orchestrates the backup workflow: powering on the PBS server via IPMI, backing up VMs/LXCs from Proxmox and file-based backups via SSH, then powering down PBS to save energy. It includes both a CLI tool for one-time runs and an HTTP server with web UI for monitoring and scheduling.

## Development Workflow

Every change follows this end-to-end lifecycle, isolated in its own worktree so
`master` always stays clean and releasable:

1. **Create a worktree** on its own branch off `origin/master`, e.g.
   `git worktree add ../goback-<topic> -b worktree-<topic> origin/master`. All
   build/test/run steps below happen inside that worktree.
2. **Verify the build:** `make build`, `make test`, and `make fmt`.
3. **Demo it:** `scripts/demo-start.sh` (the `goback-demo` skill) launches the
   web UI against safe demo config (`cfg/demo.yaml` + `cfg/demo-workflows.yaml`
   — no real infra) on an automatically chosen free port; inspect the change at
   the URL it prints, then `scripts/demo-stop.sh` to tear it down.
4. **Get the user's OK** on the demo before proposing a PR.
5. **Open a PR:** push the branch and `gh pr create`. Keep each PR scoped to a
   single change. Wait for the user's OK to merge.
6. **Merge and clean up** (after the user approves): `scripts/merge.sh` (the
   `goback-merge` skill) merges the PR, pulls `master`, and removes the
   worktree + branch.
7. **Release** (only when the user asks; merging does not build anything): start
   the Release workflow with `gh workflow run release.yml --ref master`. It
   tests `master` and publishes `goback-server` as the release `build-<commit>`.

The demo configs are safe by construction: `cfg/demo-workflows.yaml` uses fake
`.invalid` hosts and omits the `files:` section, so `config.LoadConfig`
validates without contacting any host or reading an SSH key, and only the
sleep-based `demo` workflow is meant to run against it. **Never point the demo
at the real `config.yaml`.**

## Build and Test Commands

```bash
# Build all binaries
make build  # Uses git tags for version

# Build individual binaries
go build -o build/goback ./cmd/cli
go build -o build/goback-server ./cmd/server
go build -o build/goback-poweroff ./cmd/power_off

# Run all tests (see TESTING.md for more details)
make test

# Format code
make fmt

# Clean build artifacts
make clean
```

## Running the Application

```bash
# CLI mode (one-time backup run)
./build/goback --config cfg/test.yaml

# Server mode with web UI (takes server config, not workflow config)
./build/goback-server --config cfg/test.yaml

# Demo mode (safe, no real infra): build + launch, then tear down.
# A free port is chosen automatically so concurrent demos don't collide.
scripts/demo-start.sh          # prints the URL
scripts/demo-start.sh --run    # also trigger the demo workflow
scripts/demo-stop.sh           # stop the server and remove demo-state

# Or run directly with go
go run ./cmd/server --config cfg/test.yaml

# Power-off utility (testing/manual)
./build/goback-poweroff --config cfg/test.yaml

# Validate configuration
./build/goback --config cfg/test.yaml --validate

# Show version
./build/goback --version
```

The server uses a separate config file that references the workflow config. See `cfg/test.yaml` for an example. Server config includes:
- `listener.addr` - HTTP listen address (default `:8080`)
- `listener.tls_cert` / `listener.tls_key` - Optional TLS
- `cron` - List of scheduled workflow triggers
- `state_dir` - Directory for run history persistence
- `log_level` - Server log level
- `workflow_config` - Path to the workflow config file

## Architecture

### Core Design Pattern: Activity Orchestration

The system uses a custom **orchestrator** pattern (in `orchestrator/` package) that manages dependency-resolved execution of activities. This is the heart of the application.

**Key concepts:**

1. **Activities** implement `Activity` interface with `Init()` and `Execute(ctx)` methods
2. **Dependency injection** happens automatically via struct fields:
   - Named fields (e.g., `PowerOnPBS *PowerOnPBS`) provide both ordering AND access
   - Unnamed fields (e.g., `_ *SomeActivity`) provide ordering only
3. **Configuration injection** via struct tags (e.g., `config:"pbs.host"`)
4. **Result tracking** is available immediately after `AddActivity()` and persists after `Execute()`

**State progression:** `NotStarted → Pending → Running → (Completed|Skipped)`

The orchestrator doc.go (orchestrator/doc.go:1) contains comprehensive documentation on this pattern.

### Two Execution Modes

1. **CLI Mode** (`cmd/cli/main.go`): Runs PowerOnPBS → BackupVMs → BackupDirs → PowerOffPBS once and exits
2. **Server Mode** (`cmd/server/main.go`): HTTP server with REST API and web UI for triggering runs, viewing status/history, optional cron scheduling

### Server Architecture

The server (server/server.go:1) maintains two dependency sets:

- **Server-level deps** (swapped atomically on reload): config, IPMI controller for `/ipmi` endpoint
- **Run-level deps** (created fresh per backup run): IPMI, PBS client, Proxmox client, metrics client

This separation ensures config changes take effect on next run without interrupting in-progress backups.

The **runner** (server/runner/) prevents concurrent runs, tracks current status, maintains history (default: last 100 runs).

### Key Packages

- `orchestrator/` - Dependency-resolved activity execution engine
- `workflows/backup/` - Backup activities (BackupVMs, BackupDirs)
- `workflows/poweroff/` - Power-off workflow and activity (PowerOffPBS)
- `workflows/maintenance/` - PBS maintenance activities (PrunePBS, GarbageCollectPBS, VerifyPBS)
- `workflows/offsite/` - Off-site sync and maintenance activities (OffsiteBackup, PruneOffsite, GarbageCollectOffsite)
- `workflows/runs/` - Defines the workflows: the scheduled `daily` and `weekly` runs and one for each part. The steps and their order are set here, the cron config only says when. The only place that adds PowerOnPBS
- `workflows/pbstask/` - Starts a PBS task and waits for it; shared by maintenance and offsite
- `config/` - YAML configuration loading and validation
- `clients/ipmiclient/` - IPMI controller for power management
- `clients/pbsclient/` - PBS API client
- `clients/proxmoxclient/` - Proxmox VE API client for backup operations
- `clients/sshclient/` - SSH client for file-based backups
- `metrics/` - VictoriaMetrics/Prometheus metric pushing
- `logging/` - Structured logging (slog) with configurable output
- `activity/` - Activity status reporting with CaptureError helper
- `server/` - HTTP server, handlers, runner, cron trigger
- `server/handlers/` - HTTP endpoint handlers (one file per endpoint)
- `server/runner/` - Backup run execution and state management
- `server/cron/` - Cron-based scheduling trigger
- `server/static/` - Embedded web UI (single-page HTML with inline CSS/JS)

## Code Style Requirements

**Follow the Uber Go Style Guide:** https://github.com/uber-go/guide/blob/master/style.md

### Critical Rules (from .cursor/INSTRUCTIONS.md)

1. **Time values must be constants** - Define all durations/timeouts as named constants
2. **Pre-size maps when size is known** - Use `make(map[K]V, size)` for better performance
3. **Program structure:**
   - `main()` only calls `run()` and handles errors
   - `run()` calls `parseArgs()` first, contains all logic
   - `parseArgs()` returns an `Args` struct with all parsed flags
4. **Do not use argument names in interface definitions** - Only the types should be specified (e.g., `Logs(string) []ActivityExecution`, not `Logs(id string) []ActivityExecution`).
5. **Directory name matches package name** - Exception: `main` package in `cmd/*/`
6. **All documentation in godoc comments** - Never create separate .md files for API docs (exception: READMEs for overview/setup)
7. **Client packages:**
   - Located in `clients/` directory
   - Named `fooclient` (e.g., `clients/pbsclient`, `clients/proxmoxclient`, `clients/ipmiclient`)
   - Main type is `Client`, constructor is `New()`
   - Separate `types.go` for return types (public types first, internal types at end)
8. **Use Options pattern** for constructors with multiple parameters (e.g., `WithTimeout()`, `WithLogger()`)
9. **Use standard library constants** instead of strings (e.g., `http.MethodPost` not `"POST"`)
10. **Exported methods precede unexported methods** - Within a file, all exported functions/methods should come before unexported ones

See [TESTING.md](TESTING.md) for testing-specific rules and patterns.

## Configuration

Configuration is in YAML format. See config.yaml for example. Key sections:

- `pbs` - PBS server host, IPMI credentials, timeouts, and the optional API token / prune job / datastore / verify job for the maintenance workflows
- `proxmox` - Proxmox host, API token, storage name, backup timeout
- `compute` - VM/LXC backup settings (max age, mode, compression)
- `files` - SSH-based file backup configuration
- `monitoring` - VictoriaMetrics URL and metric naming
- `logging` - Log level, format (json/text), output (stdout/stderr/file)

The config package (config/config.go:1) provides validation, defaults, and loading.


## Common Patterns

### Adding a New Activity

1. Create struct in appropriate workflow package (e.g., `workflows/backup/`) with dependencies and config tags
2. Implement `Init()` for structural validation (check required fields, validate config)
3. Implement `Execute(ctx)` for actual work (check runtime state of dependencies)
4. Dependencies are auto-injected via struct fields (pointer to other activity types)
5. Add it to the runs it belongs to in `workflows/runs/workflow.go`; if it needs PBS, give it a `_ *poweron.PowerOnPBS` field
6. Use `activity.CaptureError()` helper to wrap Execute logic for error status reporting

### Adding a New Client Package

1. Create directory in `clients/` matching package name (e.g., `clients/fooclient/`)
2. Create `client.go` with `Client` type and `New()` constructor
3. Create `types.go` for return types (public first, internal last)
4. Use Options pattern for constructor configuration
5. Document package, types, and methods with godoc comments

### Adding HTTP Endpoints

1. Create handler in `server/handlers/` (one file per endpoint)
2. Implement handler with proper error handling and JSON responses
3. Register route in `server/server.go` `registerRoutes()`
4. Add tests in `server/handlers/*_test.go`

## Dependencies

- Go 1.27+
- Prometheus client for metrics
- robfig/cron for scheduling
- testify for testing
- golang.org/x/crypto for SSH
- gopkg.in/yaml.v3 for config parsing

## Important Implementation Details

- **Concurrent backups:** BackupVMs runs backups concurrently using goroutines and wait groups
- **Retry logic:** PBS storage access retries with backoff (6 attempts, 5s interval) since PBS may not be ready immediately after power-on
- **Context handling:** All operations respect context cancellation for graceful shutdown
- **Thread safety:** Orchestrator methods and server operations are thread-safe via atomic operations
- **Static files:** Web UI embedded via `//go:embed` directive
- **Version injection:** Build sets version/commit/time via ldflags in Makefile
