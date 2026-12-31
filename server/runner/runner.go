// Package runner manages backup run execution for the goback server.
//
// The runner handles:
//   - Starting backup runs in the background
//   - Preventing concurrent runs
//   - Tracking current run status
//   - Maintaining history of completed runs
//   - Pausing, which blocks new runs until a deadline (held in memory only)
//
// Each run creates fresh dependencies from the current configuration,
// ensuring config changes take effect on the next run.
//
// # Example
//
//	r := runner.New(logger, configProvider)
//
//	// Start a run
//	if err := r.Run(); err != nil {
//	    if errors.Is(err, runner.ErrRunInProgress) {
//	        // Handle concurrent run attempt
//	    }
//	}
//
//	// Check status with live activity executions and logs
//	status := r.Status()
//	if status.State == runner.RunStateRunning {
//	    // Run in progress - status includes real-time activity executions with logs
//	    for _, exec := range status.ActivityExecutions {
//	        fmt.Printf("%s [%s]: %s\n", exec.Type, exec.State, exec.Status)
//	        for _, log := range exec.Logs {
//	            fmt.Printf("  [%s] %s\n", log.Level, log.Message)
//	        }
//	    }
//	}
//
//	// Get history
//	history := r.History() // Most recent first
package runner

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/config"
	"github.com/nomis52/goback/logging"
	"github.com/nomis52/goback/metrics"
	"github.com/nomis52/goback/workflow"
	"github.com/nomis52/goback/workflows"
)

const defaultMaxHistorySize = 100

// ErrRunInProgress is returned when attempting to start a run while one is already running.
var ErrRunInProgress = errors.New("backup run already in progress")

// ErrPaused is returned when attempting to start a run while workflows are paused.
var ErrPaused = errors.New("workflows are paused")

// Runner manages backup run execution.
type Runner struct {
	logger         *slog.Logger
	configProvider ConfigProvider
	factories      map[string]WorkflowFactory
	store          StateStore
	now            func() time.Time

	mu               sync.Mutex
	pausedUntil      time.Time // Zero if not paused. Never persisted, so a restart clears it.
	runStatus        RunSummary
	workflow         workflow.Workflow       // Current or last run's workflow
	statusCollection *activity.StatusHandler // Current run's status collection
	logCollector     *logging.LogCollector   // Captures logs during workflow execution

	// Metrics
	registry                           metrics.Registry
	workflowLastRunTimestamp           metrics.GaugeVec
	workflowLastRunDuration            metrics.GaugeVec
	workflowLastRunSuccess             metrics.GaugeVec
	workflowLastSuccessfulRunTimestamp metrics.GaugeVec
}

// ConfigProvider provides access to the current configuration.
type ConfigProvider interface {
	Config() *config.Config
}

// Option configures a Runner.
type Option func(*Runner)

// WithStateStore configures the runner to use the provided store for persistence.
func WithStateStore(store StateStore) Option {
	return func(r *Runner) {
		r.store = store
	}
}

// WithMetricsRegistry configures the runner to report workflow metrics.
func WithMetricsRegistry(registry metrics.Registry) Option {
	return func(r *Runner) {
		r.registry = registry
	}
}

// WithClock configures the function the runner uses to get the current time when
// evaluating pauses. Defaults to time.Now.
func WithClock(now func() time.Time) Option {
	return func(r *Runner) {
		r.now = now
	}
}

// New creates a new Runner.
func New(logger *slog.Logger, provider ConfigProvider, factories map[string]WorkflowFactory, opts ...Option) *Runner {
	r := &Runner{
		logger:         logger,
		configProvider: provider,
		factories:      factories,
		store:          NewMemoryStore(),
		now:            time.Now,
		runStatus:      RunSummary{State: RunStateIdle},
	}

	// Apply options
	for _, opt := range opts {
		opt(r)
	}

	// Initialize workflow metrics if registry is provided
	if r.registry != nil {
		var err error
		r.workflowLastRunTimestamp, err = r.registry.NewGaugeVec(prometheus.GaugeOpts{
			Name: "workflow_last_run_timestamp_seconds",
			Help: "Unix timestamp of the last workflow run",
		}, []string{"workflow"})
		if err != nil {
			r.logger.Error("failed to create workflow_last_run_timestamp_seconds metric", "error", err)
		}

		r.workflowLastRunDuration, err = r.registry.NewGaugeVec(prometheus.GaugeOpts{
			Name: "workflow_last_run_duration_seconds",
			Help: "Duration of the last workflow run in seconds",
		}, []string{"workflow"})
		if err != nil {
			r.logger.Error("failed to create workflow_last_run_duration_seconds metric", "error", err)
		}

		r.workflowLastRunSuccess, err = r.registry.NewGaugeVec(prometheus.GaugeOpts{
			Name: "workflow_last_run_success",
			Help: "Whether the last workflow run succeeded (1) or failed (0)",
		}, []string{"workflow"})
		if err != nil {
			r.logger.Error("failed to create workflow_last_run_success metric", "error", err)
		}

		r.workflowLastSuccessfulRunTimestamp, err = r.registry.NewGaugeVec(prometheus.GaugeOpts{
			Name: "workflow_last_successful_run_timestamp_seconds",
			Help: "Unix timestamp of the last successful workflow run",
		}, []string{"workflow"})
		if err != nil {
			r.logger.Error("failed to create workflow_last_successful_run_timestamp_seconds metric", "error", err)
		}
	}

	return r
}

// Run starts a backup run in the background with the specified workflows.
// Returns ErrRunInProgress if a run is already in progress.
// Returns an error wrapping ErrPaused if workflows are paused.
// Returns an error if workflows is empty or contains unknown workflow names.
func (r *Runner) Run(workflows []string) error {
	if len(workflows) == 0 {
		return errors.New("no workflows specified")
	}

	// Validate all workflow names exist
	for _, name := range workflows {
		if _, ok := r.factories[name]; !ok {
			available := make([]string, 0, len(r.factories))
			for k := range r.factories {
				available = append(available, k)
			}
			sort.Strings(available)
			return fmt.Errorf("unknown workflow %q (available: %v)", name, available)
		}
	}

	if err := r.tryStart(workflows); err != nil {
		return err
	}

	r.logger.Info("starting backup run", "workflows", workflows)

	go func() {
		err := r.executeRun(context.Background(), workflows)
		r.finish(err)
	}()

	return nil
}

// Pause blocks new runs for the given duration and returns the time the pause ends.
// It replaces any existing pause. A run that is already in progress is not affected.
func (r *Runner) Pause(d time.Duration) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.pausedUntil = r.now().Add(d)
	r.logger.Info("workflows paused", "until", r.pausedUntil)
	return r.pausedUntil
}

// Resume ends the current pause, if any, allowing runs to start again.
func (r *Runner) Resume() {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.pausedUntil = time.Time{}
	r.logger.Info("workflows resumed")
}

// PausedUntil returns the time the current pause ends, or nil if workflows are not paused.
func (r *Runner) PausedUntil() *time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()

	if !r.isPaused() {
		return nil
	}
	until := r.pausedUntil
	return &until
}

// Status returns the current run summary and activity executions.
// If a run is in progress, includes real-time activity executions with captured logs and status messages.
// If idle, returns the last completed run summary and executions.
func (r *Runner) Status() (RunSummary, []ActivityExecution) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Make a copy of the base summary
	summary := r.runStatus
	var executions []ActivityExecution

	// Build activity executions with current/latest logs and status messages if workflow is available
	if r.workflow != nil && r.logCollector != nil {
		executions = r.buildActivityExecutions()
	}

	return summary, executions
}

// IsRunning returns true if a backup run is in progress.
func (r *Runner) IsRunning() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runStatus.State == RunStateRunning
}

// History returns the history of completed runs, most recent first.
func (r *Runner) History() []RunSummary {
	return r.store.History()
}

// GetLogs returns the activity executions for a specific run.
func (r *Runner) GetLogs(id string) ([]ActivityExecution, error) {
	// First check if it's the current run
	summary, logs := r.Status()
	if summary.ID == id {
		return logs, nil
	}

	// Then check history
	logs = r.store.Logs(id)
	if logs != nil {
		return logs, nil
	}

	return nil, fmt.Errorf("run not found: %s", id)
}

// AvailableWorkflows returns a map of all available workflow names.
// The map keys are workflow names, values are always true.
func (r *Runner) AvailableWorkflows() map[string]bool {
	available := make(map[string]bool, len(r.factories))
	for name := range r.factories {
		available[name] = true
	}
	return available
}

// GetResults returns the activity results from the current or last run.
// Returns nil if no run has been executed yet.
func (r *Runner) GetResults() map[workflow.ActivityID]*workflow.Result {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.workflow == nil {
		return nil
	}
	return r.workflow.GetAllResults()
}

// CurrentStatuses returns the current activity statuses during a run.
// Returns nil if no run is currently in progress.
func (r *Runner) CurrentStatuses() map[workflow.ActivityID]string {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.statusCollection == nil {
		return nil
	}
	return r.statusCollection.All()
}

// isPaused returns true if a pause is in effect. The caller must hold r.mu.
func (r *Runner) isPaused() bool {
	return r.now().Before(r.pausedUntil)
}

// tryStart attempts to transition from idle to running.
// Returns ErrRunInProgress if already running, or an error wrapping ErrPaused if paused.
func (r *Runner) tryStart(workflows []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.runStatus.State == RunStateRunning {
		return ErrRunInProgress
	}
	if r.isPaused() {
		return fmt.Errorf("%w until %s", ErrPaused, r.pausedUntil.Format(time.RFC3339))
	}

	now := time.Now()
	r.runStatus = RunSummary{
		State:     RunStateRunning,
		Workflows: workflows,
		StartedAt: &now,
	}
	r.runStatus.ID = r.runStatus.CalculateID()
	return nil
}

// finish transitions from running to idle and records the result.
func (r *Runner) finish(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	endTime := time.Now()
	duration := endTime.Sub(*r.runStatus.StartedAt)

	r.runStatus.State = RunStateIdle
	r.runStatus.EndedAt = &endTime

	if err != nil {
		r.runStatus.Error = err.Error()
		r.logger.Error("backup run failed", "error", err, "duration", duration)
	} else {
		r.runStatus.Error = ""
		r.logger.Info("backup run completed", "duration", duration)
	}

	// Update workflow metrics - emit one metric per workflow name
	if r.workflowLastRunTimestamp != nil {
		for _, workflowName := range r.runStatus.Workflows {
			labels := prometheus.Labels{"workflow": workflowName}

			r.workflowLastRunTimestamp.With(labels).Set(float64(endTime.Unix()))
			r.workflowLastRunDuration.With(labels).Set(duration.Seconds())

			if err != nil {
				r.workflowLastRunSuccess.With(labels).Set(0)
			} else {
				r.workflowLastRunSuccess.With(labels).Set(1)
				r.workflowLastSuccessfulRunTimestamp.With(labels).Set(float64(endTime.Unix()))
			}
		}
	}

	// Build activity executions with logs and status messages
	var executions []ActivityExecution
	if r.workflow != nil && r.logCollector != nil {
		executions = r.buildActivityExecutions()
	}

	// Save to store
	if err := r.store.Save(r.runStatus, executions); err != nil {
		r.logger.Error("failed to save run to store", "error", err)
	}
}

// buildActivityExecutions combines workflow results, logs, and status messages into ActivityExecution structs.
func (r *Runner) buildActivityExecutions() []ActivityExecution {
	results := r.workflow.GetAllResults()
	logs := r.logCollector.GetAllLogs()

	// Get current status messages if collection is available
	var statuses map[workflow.ActivityID]string
	if r.statusCollection != nil {
		statuses = r.statusCollection.All()
	}

	executions := make([]ActivityExecution, 0, len(results))

	for id, result := range results {
		exec := ActivityExecution{
			Module:    id.Module,
			Type:      id.Type,
			State:     result.State.String(),
			StartTime: &result.StartTime,
			EndTime:   &result.EndTime,
		}

		if result.Error != nil {
			exec.Error = result.Error.Error()
		}

		// Add status message for this activity
		if statuses != nil {
			if statusMsg, exists := statuses[id]; exists {
				exec.Status = statusMsg
			}
		}

		// Add logs for this activity
		if activityLogs, exists := logs[id.String()]; exists {
			exec.Logs = activityLogs
		}

		executions = append(executions, exec)
	}

	// Sort by type for stable ordering
	sort.Slice(executions, func(i, j int) bool {
		return executions[i].Type < executions[j].Type
	})

	return executions
}

func (r *Runner) executeRun(ctx context.Context, workflowNames []string) error {
	cfg := r.configProvider.Config()
	if cfg == nil {
		return errors.New("no configuration available")
	}

	// Create status collection for this run
	statusCollection := activity.NewStatusHandler()

	// Create log collector for this run
	logCollector := logging.NewLogCollector()

	// Create logger factory that captures logs per activity. Configured secrets are
	// redacted from captured entries so they can never reach state files or the API.
	redact := logging.WithRedactedValues(cfg.SensitiveValues())
	loggerFactory := func(id workflow.ActivityID) *slog.Logger {
		handler := logging.NewCapturingHandler(r.logger.Handler(), logCollector, id.String(), redact)
		return slog.New(handler)
	}

	// Create workflows using factories
	wfs := make([]workflow.Workflow, 0, len(workflowNames))
	params := workflows.Params{
		Config:           cfg,
		Logger:           r.logger,
		StatusCollection: statusCollection,
		LoggerFactory:    loggerFactory,
		Registry:         r.registry,
	}
	for _, name := range workflowNames {
		factory := r.factories[name] // Already validated in Run()
		wf, err := factory(params)
		if err != nil {
			return fmt.Errorf("failed to create workflow %q: %w", name, err)
		}
		wfs = append(wfs, wf)
	}

	if err := checkNoSharedActivities(workflowNames, wfs); err != nil {
		return err
	}

	// Compose all workflows
	composedWorkflow := workflow.Compose(wfs...)

	// Store workflow, status collection, and log collector references for result/status/log access
	r.mu.Lock()
	r.workflow = composedWorkflow
	r.statusCollection = statusCollection
	r.logCollector = logCollector
	r.mu.Unlock()

	// Execute composed workflow
	if err := composedWorkflow.Execute(ctx); err != nil {
		return fmt.Errorf("workflow execution failed: %w", err)
	}

	return nil
}

// checkNoSharedActivities returns an error if two workflows contain the same activity, such as
// powering PBS on. Results, status and logs are kept per activity, so the second would
// overwrite the first. names and wfs correspond by index.
func checkNoSharedActivities(names []string, wfs []workflow.Workflow) error {
	owner := make(map[workflow.ActivityID]string)
	for i, wf := range wfs {
		for id := range wf.GetAllResults() {
			if other, ok := owner[id]; ok {
				return fmt.Errorf("workflows %q and %q can't be combined in one run: both contain %s", other, names[i], id.ShortString())
			}
			owner[id] = names[i]
		}
	}
	return nil
}
