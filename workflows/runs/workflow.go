// Package runs defines what goback runs: the scheduled daily and weekly runs, and smaller
// workflows for running one part by hand.
//
// daily and weekly are complete runs, from powering PBS on to powering it off, so a cron
// entry names just one of them. What a run does and in which order is decided here rather
// than in the server config; the config only says when each one runs. The weekly run does
// everything the daily one does, so schedule one or the other on any given day.
//
// newRun is the only place that adds PowerOnPBS, so every run has exactly one. The steps
// depend on it: if PBS can't be powered on, they are all skipped. Otherwise they run one at
// a time, and a failed step does not stop the ones after it. Powering PBS off does not
// depend on anything, so it happens however the rest went.
package runs

import (
	"fmt"

	"github.com/nomis52/goback/clients/ipmiclient"
	"github.com/nomis52/goback/clients/pbsclient"
	"github.com/nomis52/goback/clients/proxmoxclient"
	"github.com/nomis52/goback/workflow"
	"github.com/nomis52/goback/workflows"
	"github.com/nomis52/goback/workflows/backup"
	"github.com/nomis52/goback/workflows/maintenance"
	"github.com/nomis52/goback/workflows/offsite"
	"github.com/nomis52/goback/workflows/poweroff"
	"github.com/nomis52/goback/workflows/poweron"
)

// NewDailyWorkflow creates the "daily" workflow: back up the guests and then the
// directories, copy the backups off-site, and clean up the off-site copy.
// The workflow executes: PowerOnPBS → BackupVMs → BackupDirs → OffsiteBackup →
// PruneOffsite → GarbageCollectOffsite → PowerOffPBS.
func NewDailyWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, append(dailySteps(), &poweroff.PowerOffPBS{})...)
}

// NewWeeklyWorkflow creates the "weekly" workflow: the daily run plus maintenance of the
// local datastore. Prune and garbage collection go first, because they leave PBS's snapshot
// listing cached, which the guest backup needs and which is slow to read after a cold boot.
// The verify goes last because it takes hours, and nothing else has to wait for it.
// The workflow executes: PowerOnPBS → PrunePBS → GarbageCollectPBS → the daily steps →
// VerifyPBS → PowerOffPBS.
func NewWeeklyWorkflow(params workflows.Params) (workflow.Workflow, error) {
	steps := []workflow.Activity{
		&maintenance.PrunePBS{},
		&maintenance.GarbageCollectPBS{},
	}
	steps = append(steps, dailySteps()...)
	steps = append(steps, &maintenance.VerifyPBS{}, &poweroff.PowerOffPBS{})
	return newRun(params, steps...)
}

// NewBackupWorkflow creates the run used by the command-line tool: back up the guests and
// then the directories, with nothing off-site.
// The workflow executes: PowerOnPBS → BackupVMs → BackupDirs → PowerOffPBS.
func NewBackupWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, &backup.BackupVMs{}, &backup.BackupDirs{}, &poweroff.PowerOffPBS{})
}

// The workflows below do one part of a run. They power PBS on (a no-op if it is on already)
// and leave it on.

// NewPowerOnWorkflow creates the "power-on" workflow.
// The workflow executes: PowerOnPBS.
func NewPowerOnWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params)
}

// NewComputeWorkflow creates the "compute-backup" workflow.
// The workflow executes: PowerOnPBS → BackupVMs.
func NewComputeWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, &backup.BackupVMs{})
}

// NewDirsWorkflow creates the "dir-backup" workflow.
// The workflow executes: PowerOnPBS → BackupDirs.
func NewDirsWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, &backup.BackupDirs{})
}

// NewMaintenanceWorkflow creates the "pbs-maintenance" workflow.
// The workflow executes: PowerOnPBS → PrunePBS → GarbageCollectPBS.
func NewMaintenanceWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, &maintenance.PrunePBS{}, &maintenance.GarbageCollectPBS{})
}

// NewVerifyWorkflow creates the "pbs-verify" workflow.
// The workflow executes: PowerOnPBS → VerifyPBS.
func NewVerifyWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, &maintenance.VerifyPBS{})
}

// NewOffsiteSyncWorkflow creates the "offsite-sync" workflow.
// The workflow executes: PowerOnPBS → OffsiteBackup.
func NewOffsiteSyncWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, &offsite.OffsiteBackup{})
}

// NewOffsiteMaintenanceWorkflow creates the "offsite-maintenance" workflow.
// The workflow executes: PowerOnPBS → PruneOffsite → GarbageCollectOffsite.
func NewOffsiteMaintenanceWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newRun(params, &offsite.PruneOffsite{}, &offsite.GarbageCollectOffsite{})
}

// dailySteps returns the work both scheduled runs have in common, in execution order.
func dailySteps() []workflow.Activity {
	return []workflow.Activity{
		&backup.BackupVMs{},
		&backup.BackupDirs{},
		&offsite.OffsiteBackup{},
		&offsite.PruneOffsite{},
		&offsite.GarbageCollectOffsite{},
	}
}

// newRun builds a workflow that powers PBS on and then executes steps in order.
func newRun(params workflows.Params, steps ...workflow.Activity) (workflow.Workflow, error) {
	cfg := params.Config

	o := workflow.NewOrchestrator(
		workflow.WithConfig(cfg),
		workflow.WithLogger(params.Logger),
		workflow.WithSequentialExecution(),
	)

	ipmi := ipmiclient.NewIPMIController(
		cfg.PBS.IPMI.Host,
		ipmiclient.WithUsername(cfg.PBS.IPMI.Username),
		ipmiclient.WithPassword(cfg.PBS.IPMI.Password),
		ipmiclient.WithLogger(params.Logger),
	)

	pbs, err := pbsclient.New(cfg.PBS.Host,
		pbsclient.WithToken(cfg.PBS.Token),
		pbsclient.WithLogger(params.Logger),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create PBS client: %w", err)
	}

	proxmox, err := proxmoxclient.New(cfg.Proxmox.Host, proxmoxclient.WithToken(cfg.Proxmox.Token))
	if err != nil {
		return nil, fmt.Errorf("failed to create Proxmox client: %w", err)
	}

	workflow.Provide(o, workflow.Shared(ipmi))
	workflow.Provide(o, workflow.Shared(pbs))
	workflow.Provide(o, workflow.Shared(proxmox))

	// Inject common factories (logger, metrics registry, status line)
	params.InjectInto(o)

	if err := o.AddActivity(&poweron.PowerOnPBS{}); err != nil {
		return nil, fmt.Errorf("failed to add activities: %w", err)
	}
	if err := o.AddActivity(steps...); err != nil {
		return nil, fmt.Errorf("failed to add activities: %w", err)
	}
	return o, nil
}
