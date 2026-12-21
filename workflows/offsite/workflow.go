// Package offsite provides the workflow that copies PBS backups off-site.
//
// The copy itself is a sync job configured on PBS; the workflow starts it through the
// PBS API and waits for it to finish. It powers PBS neither on nor off, so compose it
// with workflows that do (e.g. combined-backup → offsite-sync → power-off).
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

	if err := o.AddActivity(&OffsiteBackup{}); err != nil {
		return nil, fmt.Errorf("failed to add activities: %w", err)
	}

	return o, nil
}
