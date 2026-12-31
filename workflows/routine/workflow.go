// Package routine defines the two workflows that run on a schedule: daily and weekly.
//
// Each is a complete run, from powering PBS on to powering it off, so a cron entry names
// just one of them. What a run does and in which order is decided here rather than in the
// server config; the config only says when each one runs. The weekly run does everything
// the daily one does, so schedule one or the other on any given day.
//
// PBS is powered on once, as the first step. If that fails, everything up to the power-off
// is left out, since it all needs PBS. After that the steps run one at a time, and a failed
// step does not stop the ones after it. PBS is always powered off at the end.
//
// The smaller workflows (compute-backup, pbs-verify and so on) remain available for running
// one part by hand.
package routine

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
	return newRun(params, dailySteps())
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
	steps = append(steps, &maintenance.VerifyPBS{})
	return newRun(params, steps)
}

// dailySteps returns the activities both runs have in common, in execution order.
func dailySteps() []workflow.Activity {
	return []workflow.Activity{
		&backup.BackupVMs{},
		&backup.BackupDirs{},
		&offsite.OffsiteBackup{},
		&offsite.PruneOffsite{},
		&offsite.GarbageCollectOffsite{},
	}
}

// newRun builds a run that powers PBS on, executes steps in order and powers PBS off.
func newRun(params workflows.Params, steps []workflow.Activity) (workflow.Workflow, error) {
	c, err := newClients(params)
	if err != nil {
		return nil, err
	}

	powerOn, err := newStep(params, c, &poweron.PowerOnPBS{})
	if err != nil {
		return nil, err
	}

	work := make([]workflow.Workflow, 0, len(steps))
	for _, a := range steps {
		step, err := newStep(params, c, a)
		if err != nil {
			return nil, err
		}
		work = append(work, step)
	}

	powerOff, err := newStep(params, c, &poweroff.PowerOffPBS{})
	if err != nil {
		return nil, err
	}

	return workflow.Compose(
		workflow.Gate(powerOn, workflow.Compose(work...)),
		powerOff,
	), nil
}

// newStep wraps a single activity in its own orchestrator, so that a failure, including a
// missing setting found by Init, stays with that activity. Several of the activities declare
// a dependency on PowerOnPBS; it has no effect here, as newRun does the ordering.
func newStep(params workflows.Params, c *clients, a workflow.Activity) (workflow.Workflow, error) {
	o := workflow.NewOrchestrator(
		workflow.WithConfig(params.Config),
		workflow.WithLogger(params.Logger),
	)

	workflow.Provide(o, workflow.Shared(c.ipmi))
	workflow.Provide(o, workflow.Shared(c.pbs))
	workflow.Provide(o, workflow.Shared(c.proxmox))

	// Inject common factories (logger, metrics registry, status line)
	params.InjectInto(o)

	if err := o.AddActivity(a); err != nil {
		return nil, fmt.Errorf("failed to add activity: %w", err)
	}
	return o, nil
}

// clients holds the API clients shared by all steps of a run.
type clients struct {
	ipmi    *ipmiclient.IPMIController
	pbs     *pbsclient.Client
	proxmox *proxmoxclient.Client
}

func newClients(params workflows.Params) (*clients, error) {
	cfg := params.Config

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

	return &clients{ipmi: ipmi, pbs: pbs, proxmox: proxmox}, nil
}
