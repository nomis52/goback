package runner

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/workflows/demo"
)

// TestRunRejectsSharedActivities checks that a run fails before doing anything if two of its
// workflows contain the same activity.
func TestRunRejectsSharedActivities(t *testing.T) {
	r := New(slog.New(slog.DiscardHandler), pauseTestConfigProvider{}, map[string]WorkflowFactory{
		"one": demo.NewWorkflow,
		"two": demo.NewWorkflow,
	})
	require.NoError(t, r.Run([]string{"one", "two"}))
	require.Eventually(t, func() bool { return !r.IsRunning() }, 5*time.Second, time.Millisecond)

	summary, executions := r.Status()
	assert.Contains(t, summary.Error, `workflows "one" and "two" can't be combined in one run: both contain demo.Step`)
	assert.Empty(t, executions)
}
