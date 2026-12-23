// Package pbstask starts tasks on PBS and waits for them to finish, for the workflow
// activities that drive PBS jobs through its API.
package pbstask

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/pbsclient"
)

const (
	// taskPollInterval is how often a running PBS task's status is checked.
	taskPollInterval = 10 * time.Second

	// defaultUpdateInterval is how often the status line is refreshed with the
	// elapsed time or progress while a task runs, so a multi-hour GC doesn't look
	// stuck.
	defaultUpdateInterval = 30 * time.Second
)

// Option configures Run.
type Option func(*options)

type options struct {
	parseProgress  ParseProgress
	updateInterval time.Duration
}

// WithProgress shows the task's progress in the status line instead of the elapsed
// time, by following its log and picking out the lines parse recognises. The elapsed
// time is still shown until the task reports any progress.
func WithProgress(parse ParseProgress) Option {
	return func(o *options) {
		o.parseProgress = parse
	}
}

// WithUpdateInterval sets how often the status line is refreshed while the task runs.
func WithUpdateInterval(interval time.Duration) Option {
	return func(o *options) {
		o.updateInterval = interval
	}
}

// Run starts a PBS task with start and waits for it to finish, giving up after
// timeout. label names the task in status lines, logs and errors (e.g. "prune job
// goback-prune"). It returns the task's final status and how long it took. The
// error is non-nil when the task could not be started, did not finish in time, or
// finished unsuccessfully; a task that finished with warnings counts as success
// and is logged. Giving up on the wait does not stop the task on PBS.
func Run(
	ctx context.Context,
	client *pbsclient.Client,
	statusLine *activity.StatusLine,
	logger *slog.Logger,
	label string,
	timeout time.Duration,
	start func(context.Context) (pbsclient.TaskID, error),
	opts ...Option,
) (*pbsclient.TaskStatus, time.Duration, error) {
	o := options{updateInterval: defaultUpdateInterval}
	for _, opt := range opts {
		opt(&o)
	}

	statusLine.Set(fmt.Sprintf("starting %s", label))

	taskID, err := start(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to start %s: %w", label, err)
	}
	began := time.Now()
	logger.Info("PBS task started", "task", label, "upid", taskID, "timeout", timeout)
	statusLine.Set(fmt.Sprintf("%s running", label))

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var progress *Progress
	if o.parseProgress != nil {
		progress = NewProgress(client, logger, taskID, o.parseProgress)
	}

	// Keep the status line showing how far the task is or, when that isn't known, how
	// long it has been running. Cancelling updateCtx also aborts a log request that is
	// still in flight.
	updateCtx, stopUpdates := context.WithCancel(waitCtx)
	defer stopUpdates()
	updatesDone := make(chan struct{})
	go func() {
		defer close(updatesDone)
		ticker := time.NewTicker(o.updateInterval)
		defer ticker.Stop()
		for {
			select {
			case <-updateCtx.Done():
				return
			case <-ticker.C:
				status := fmt.Sprintf("%s running for %s", label, time.Since(began).Round(time.Second))
				if progress != nil {
					if current := progress.Update(updateCtx, time.Now()); current != "" {
						status = current
					}
				}
				if updateCtx.Err() != nil {
					return
				}
				statusLine.Set(status)
			}
		}
	}()

	status, err := client.WaitForTask(waitCtx, taskID, taskPollInterval)
	stopUpdates()
	<-updatesDone
	elapsed := time.Since(began)

	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, elapsed, fmt.Errorf("%s did not finish within %s; task %s keeps running on PBS", label, timeout, taskID)
		}
		return nil, elapsed, fmt.Errorf("waiting for %s (task %s): %w", label, taskID, err)
	}

	if !status.Succeeded() {
		return status, elapsed, fmt.Errorf("%s failed after %s: %s", label, elapsed.Round(time.Second), status.ExitStatus)
	}

	if status.HasWarnings() {
		logger.Warn("PBS task finished with warnings", "task", label, "upid", taskID, "exit_status", status.ExitStatus, "duration", elapsed)
	} else {
		logger.Info("PBS task finished", "task", label, "upid", taskID, "exit_status", status.ExitStatus, "duration", elapsed)
	}

	return status, elapsed, nil
}
