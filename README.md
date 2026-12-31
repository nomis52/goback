# Goback

PBS (Proxmox Backup Server) backup automation that powers on the PBS server, runs backups, and shuts it down to save energy.

## What It Does

Goback automates the complete backup workflow for a homelab setup:

1. **Power on PBS** - Wakes the PBS server via IPMI
2. **Wait for PBS** - Waits until PBS services are available
3. **Backup VMs/LXCs** - Triggers Proxmox VE to backup virtual machines and containers to PBS
4. **Backup files** - Runs file-based backups via SSH using `proxmox-backup-client`
5. **Power off PBS** - Shuts down the PBS server to save power

This is useful when you want backups to run on a schedule but don't want the PBS server running 24/7.

## Installation

### Build from source

```bash
git clone https://github.com/nomis52/goback.git
cd goback
make build
```

Binaries are built to the `build/` directory:
- `goback` - CLI tool for one-time backup runs
- `goback-server` - HTTP server with web UI and optional scheduling
- `goback-poweroff` - Utility to manually power off PBS

### Prebuilt server binary

Prebuilt `goback-server` binaries for linux/amd64 are published as
[releases](https://github.com/nomis52/goback/releases) named `build-<commit>`.
The Release workflow builds them from `master` when it is started by hand.

### Systemd service

A systemd service file is provided in `systemd/` for running the server as a service.

## Configuration

Create a `config.yaml` file:

```yaml
pbs:
  host: "https://pbs.example.com:8007"
  ipmi:
    host: pbs-bmc.example.com
    username: ADMIN
    password: ADMIN
  boot_timeout: "5m"
  service_wait_time: "30s"
  shutdown_timeout: "2m"
  # Optional: PBS prune + garbage collection (see "PBS maintenance" below)
  token: "goback@pbs!maintenance:your-pbs-token"
  prune_job: goback-prune         # a prune job configured (and disabled) on PBS
  datastore: storage              # the datastore to garbage-collect
  task_timeout: "4h"              # how long to wait for each task
  # Optional: PBS verify job (see "PBS verify" below); also uses token
  verify_job: v-1234              # a verify job configured on PBS, without a schedule
  verify_timeout: "6h"            # how long to wait for the verify
  # Optional: PBS sync job (see "Off-site sync" below); also uses token
  sync_job: offsite               # a sync job configured on PBS, without a schedule
  sync_timeout: "3h"              # how long to wait for the sync
  # Optional: prune + GC of the off-site copy (see "Off-site maintenance" below)
  offsite_prune_job: offsite-prune  # a prune job configured (and disabled) on PBS
  offsite_datastore: offsite      # the datastore that holds the off-site copy

proxmox:
  host: "https://pve.example.com:8006/"
  token: "backup@pve!goback=your-api-token"
  storage: pbs
  backup_timeout: "45m"

compute:
  max_backup_age: "24h"  # Skip VMs/LXCs backed up within this period
  # Back up VMs/LXCs that stay stopped only this often (default 720h = 30 days).
  # The token needs Sys.Audit on /nodes to see whether they were started in the
  # meantime; without it they are backed up as often as running ones.
  max_stopped_backup_age: "720h"

files:
  host: pve.example.com
  user: root
  private_key_path: /path/to/ssh/key
  token: proxmox-backup-client-token
  target: user@pbs!datastore@pbs-server:storage
  # Optional: legacy, data or metadata (default: the client's own default, legacy).
  # metadata skips reading files whose size, mtime and other metadata are unchanged
  # since the last backup. The first run after a switch still reads everything.
  change_detection_mode: metadata
  # Optional: encrypt the backups with this key. The path is on `host`, not on the
  # goback machine; goback never reads the key. Without the key the backups can't be
  # restored, so keep a copy elsewhere. The first encrypted run uploads everything again.
  keyfile: /root/.config/proxmox-backup/my-key.json
  sources:
    - name.pxar:/path/to/backup

monitoring:
  victoriametrics_url: "https://metrics.example.com:443"
  metrics_prefix: "goback"

logging:
  level: "info"      # debug, info, warn, error
  format: "json"     # json, text
  output: "stdout"   # stdout, stderr, or file path
```

### Configuration sections

| Section | Description |
|---------|-------------|
| `pbs` | PBS server address and IPMI credentials for power management, plus the optional API token, prune job and datastore for [PBS maintenance](#pbs-maintenance-prune-and-garbage-collection) |
| `proxmox` | Proxmox VE API connection for triggering VM/LXC backups |
| `compute` | Settings for VM/LXC backups (skip if recent backup exists) |
| `files` | SSH-based file backups using `proxmox-backup-client` |
| `monitoring` | Optional metrics push to VictoriaMetrics/Prometheus |
| `logging` | Log level, format, and output destination |

### Daily and weekly runs

Two workflows are complete runs, from powering PBS on to powering it off, and are the
ones to schedule:

| Workflow | Steps, in order |
|----------|-----------------|
| `daily` | power on, back up guests, back up directories, off-site sync, off-site prune, off-site garbage collection, power off |
| `weekly` | power on, prune, garbage collection, all the backup and off-site steps of `daily`, verify, power off |

The steps are defined in code (`workflows/routine`); the server config only says when each
run starts. The weekly run includes the daily one, so schedule one or the other on any
given day:

```yaml
cron:
  - workflows: ["daily"]
    schedule: "5 12 * * 0-3,5,6"
  - workflows: ["weekly"]
    schedule: "5 12 * * 4"
```

A failed step doesn't stop the ones after it, except that nothing but the power-off runs if
PBS can't be powered on. A step whose settings are missing counts as failed, so both runs
need the PBS jobs described below to be set up.

The sections below describe the individual parts. Each is also a workflow of its own that
can be started by hand from the UI.

### PBS maintenance (prune and garbage collection)

PBS can schedule pruning and garbage collection itself, but on a server that is
only powered on for the backup run those schedules all fire as missed-job
catch-ups right after boot, on top of the backup. The `pbs-maintenance` workflow
(prune, then GC) runs the same jobs through the PBS API at a point you choose
instead. The `weekly` run does the same before its backups.

Setup on PBS:

1. Create a prune job on the datastore with the retention you want and **leave it
   disabled**. The disable flag only stops the PBS scheduler; goback starts the
   job with the API's manual-run call, which ignores it. Retention stays visible
   and editable in the PBS UI, and the job's last-run status shows there too.
2. Create an API token with `Datastore.Modify` on the datastore (needed both to
   run the prune job and to start GC) and put it in `pbs.token` as
   `user@realm!tokenname:secret`. Set `pbs.prune_job` and `pbs.datastore`.

The workflow powers PBS on first (a no-op when it is already on), then runs the
prune job and garbage collection in turn, waiting for each task to finish and
updating its status line with the elapsed time. For GC it shows the progress from the
PBS task log instead, e.g. `phase 1/2, marked 91% (133 of 146)`. GC still runs
if the prune fails.
A task that does not finish within `pbs.task_timeout` (default 4h) fails
the workflow but keeps running on PBS. Metrics: `prune_last_success`,
`prune_last_duration_seconds`, `prune_failure` (label `job`) and `gc_last_success`,
`gc_last_duration_seconds`, `gc_failure` (label `datastore`), under the configured
prefix. The first prune and GC on a datastore that has never been pruned can take
hours, so start the workflow by hand from the UI on a day with time to spare
before scheduling the `weekly` run.

### PBS verify

The `pbs-verify` workflow runs a verify job that is configured on PBS and waits for it
to finish. Verifying reads the backups back from disk to check that they are intact, so
it can take hours. It only has to run now and then, but it needs PBS to stay on until it
is done: a snapshot whose check is cut off by a power-off still counts as unverified. It is
the last step of the `weekly` run before the power-off.

Setup on PBS:

1. Create the verify job without a schedule and set `pbs.verify_job` to its ID (e.g.
   `v-ab12cd34-ef56`). Which snapshots are checked, and after how many days they are
   checked again, are settings of the job.
2. Give the user and token in `pbs.token` `Datastore.Verify` on the datastore.

Like `pbs-maintenance`, the workflow powers PBS on first and does not power it off. The
status line shows the progress, e.g. `verified 92% (23 of 25 groups)`. PBS counts
snapshots rather than bytes, so it can stay the same for a long time while a large
snapshot is read.

The workflow fails if any snapshot turns out to be corrupt; the PBS task log says which.
A verify that does not finish within `pbs.verify_timeout` (default 6h) also fails the
workflow, but keeps running on PBS until it finishes or PBS is powered off. Metrics:
`verify_last_success`, `verify_last_duration_seconds` and `verify_failure` (label `job`).

### Off-site sync

The `offsite-sync` workflow runs a sync job that is configured on PBS and waits for
it to finish. It does **not** power PBS on or off, so PBS has to be on already when you
start it by hand. The `daily` and `weekly` runs sync right after the backups.

Setup on PBS:

1. Create the sync job without a schedule and set `pbs.sync_job` to its ID.
2. Give the user and token in `pbs.token` the privileges to run it. For a push job
   that is `Datastore.Read` and `Datastore.Audit` on the source datastore, and
   `RemoteSyncPushOperator` on `/remote/{remote}/{remote-store}`.

While it runs, the status line shows how many backup groups are done, e.g.
`synced 83% (20 of 24 groups)`, or the elapsed time until the first one is.

A sync that does not finish within `pbs.sync_timeout` (default 3h) fails the
workflow but keeps running on PBS until it finishes or PBS is powered off. Run the
first, full sync outside goback. Metrics: `sync_last_success`,
`sync_last_duration_seconds` and `sync_failure` (label `job`).

### Off-site maintenance

The `offsite-maintenance` workflow prunes the off-site datastore and then
garbage-collects it, for an off-site copy that is itself a PBS datastore (such as one
backed by S3). It works like `pbs-maintenance`, with two differences: it uses
`pbs.offsite_prune_job` and `pbs.offsite_datastore`, and like `offsite-sync` it does
**not** power PBS on or off. The `daily` and `weekly` runs do it right after the sync.

Create the prune job disabled, and give the user and token in `pbs.token`
`Datastore.Modify` on the off-site datastore. Both tasks use `pbs.task_timeout` and the
same metrics as `pbs-maintenance`, told apart by their `job` and `datastore` labels.

## Usage

### CLI mode

Run a one-time backup:

```bash
./goback --config cfg/test.yaml
```

Validate configuration without running:

```bash
./goback --config cfg/test.yaml --validate
```

### Server mode

The server uses a separate config file that references the workflow config.

See `cfg/test.yaml` for an example server config:

```yaml
listener:
  addr: ":8080"
  # tls_cert: /path/to/cert.pem  # Optional TLS
  # tls_key: /path/to/key.pem

cron:
  - workflows: ["daily"]
    schedule: "5 4 * * 0-3,5,6"
  - workflows: ["weekly"]
    schedule: "5 4 * * 4"

state_dir: "./state"  # location to use for history
log_level: "info"
workflow_config: "./config.yaml"
```

Start the server:

```bash
./goback-server --config cfg/test.yaml
```

### Web UI

Access the dashboard at `http://localhost:8080/` (or your configured address).

The dashboard shows:
- PBS server power state
- Current backup status and progress
- Next scheduled run time
- Schedule of all cron triggers
- History of completed runs

**Pause 24h** stops any workflow from starting, scheduled or manual, for 24 hours.
A run already in progress carries on. Scheduled runs that fall inside the pause are
skipped, not caught up. **Resume** ends the pause early. The pause is only held in
memory, so restarting the server also clears it.

### HTTP API

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/` | GET | Web UI dashboard |
| `/health` | GET | Health check |
| `/api/status` | GET | Current status (PBS state, run status, next run) |
| `/api/history` | GET | Completed run history |
| `/api/schedule` | GET | Cron triggers and when each next runs |
| `/config` | GET | Current configuration |
| `/reload` | POST | Reload configuration from disk |
| `/run` | POST | Trigger a backup run |
| `/pause` | POST | Pause all workflows for 24 hours |
| `/resume` | POST | End the pause early |

### Manual power off

Power off PBS without running a backup:

```bash
./goback-poweroff --config cfg/test.yaml
```

## Requirements

- Go 1.27+ (for building)
- `ipmitool` installed on the system running goback
- Proxmox VE with API token for backup operations
- PBS server with IPMI-capable BMC
- SSH access for file-based backups (optional)
