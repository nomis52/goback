// Package offsite provides the workflows that copy PBS backups off-site and clean up
// the off-site copy.
//
// The copy itself is a sync job configured on PBS; the workflow starts it through the
// PBS API and waits for it to finish. It powers PBS neither on nor off, so compose it
// with workflows that do (e.g. combined-backup → offsite-sync → power-off).
//
// The maintenance workflow prunes and garbage-collects the off-site datastore, the same
// way workflows/maintenance does for the local one. It does not power PBS on or off either.
package offsite

import (
	"fmt"

	"github.com/nomis52/goback/clients/pbsclient"
	"github.com/nomis52/goback/workflow"
	"github.com/nomis52/goback/workflows"
)

// NewWorkflow creates the "offsite-sync" workflow: run the configured PBS sync job and
// wait for it to finish.
// The workflow executes: OffsiteBackup.
func NewWorkflow(params workflows.Params) (workflow.Workflow, error) {
	return newWorkflow(params, &OffsiteBackup{})
}

// NewMaintenanceWorkflow creates the "offsite-maintenance" workflow: prune the off-site
// datastore, then garbage-collect it. GC still runs when the prune fails (per Compose's
// continue-on-failure semantics), as in pbs-maintenance.
// The workflow executes: PruneOffsite then GarbageCollectOffsite.
func NewMaintenanceWorkflow(params workflows.Params) (workflow.Workflow, error) {
	prune, err := newWorkflow(params, &PruneOffsite{})
	if err != nil {
		return nil, err
	}

	gc, err := newWorkflow(params, &GarbageCollectOffsite{})
	if err != nil {
		return nil, err
	}

	return workflow.Compose(prune, gc), nil
}

// newWorkflow builds a workflow with a single activity and a token-authenticated PBS client.
func newWorkflow(params workflows.Params, a workflow.Activity) (workflow.Workflow, error) {
	cfg := params.Config
	logger := params.Logger

	o := workflow.NewOrchestrator(
		workflow.WithConfig(cfg),
		workflow.WithLogger(logger),
	)

	pbsClient, err := pbsclient.New(cfg.PBS.Host,
		pbsclient.WithToken(cfg.PBS.Token),
		pbsclient.WithLogger(logger),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create PBS client: %w", err)
	}

	workflow.Provide(o, workflow.Shared(pbsClient))

	// Inject common factories (logger, metrics registry, status line)
	params.InjectInto(o)

	if err := o.AddActivity(a); err != nil {
		return nil, fmt.Errorf("failed to add activity: %w", err)
	}

	return o, nil
}
