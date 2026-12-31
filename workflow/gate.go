package workflow

import (
	"context"
	"fmt"
)

// Gate creates a composite workflow that executes next only if first succeeds.
// If first fails, next is not executed at all: its activities stay in the NotStarted
// state, and Execute returns first's error. Use it where Compose's continue-on-failure
// would be pointless, e.g. running backups when the backup server did not power on.
// Results from both workflows are aggregated and accessible via GetAllResults().
func Gate(first, next Workflow) Workflow {
	return &gatedWorkflow{
		first: first,
		next:  next,
		// Only used to merge results; Execute has its own semantics.
		all: Compose(first, next),
	}
}

// gatedWorkflow executes a workflow only if the one before it succeeded.
type gatedWorkflow struct {
	first Workflow
	next  Workflow
	all   Workflow
}

// Execute runs first and then, if it succeeded, next.
func (g *gatedWorkflow) Execute(ctx context.Context) error {
	if err := g.first.Execute(ctx); err != nil {
		return fmt.Errorf("remaining steps not run: %w", err)
	}
	return g.next.Execute(ctx)
}

// GetAllResults returns the activity results of both workflows in real-time.
func (g *gatedWorkflow) GetAllResults() map[ActivityID]*Result {
	return g.all.GetAllResults()
}
