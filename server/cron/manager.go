package cron

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nomis52/goback/server/config"
)

// Runnable is implemented by anything that can be triggered by the cron scheduler.
type Runnable interface {
	Run(workflows []string) error
}

// CronTriggerManager manages multiple CronTrigger instances with different workflows and schedules.
type CronTriggerManager struct {
	triggers  []*CronTrigger
	workflows [][]string // workflows[i] corresponds to triggers[i]
	logger    *slog.Logger
}

// NewCronTriggerManager creates a new CronTriggerManager from a list of trigger configurations.
func NewCronTriggerManager(triggers []config.CronTrigger, runnable Runnable, logger *slog.Logger) (*CronTriggerManager, error) {
	// Create a CronTrigger for each config
	managedTriggers := make([]*CronTrigger, 0, len(triggers))
	workflows := make([][]string, 0, len(triggers))

	for i, cfg := range triggers {
		// Validate workflows
		if len(cfg.Workflows) == 0 {
			return nil, fmt.Errorf("trigger %d: no workflows specified", i)
		}

		// Create a closure that captures the workflows and runnable
		workflowsCopy := make([]string, len(cfg.Workflows))
		copy(workflowsCopy, cfg.Workflows)

		callback := func() error {
			return runnable.Run(workflowsCopy)
		}

		trigger, err := NewCronTrigger(cfg.Schedule, callback, logger)
		if err != nil {
			return nil, fmt.Errorf("creating trigger %d for '%s': %w",
				i, cfg.Schedule, err)
		}
		managedTriggers = append(managedTriggers, trigger)
		workflows = append(workflows, workflowsCopy)
	}

	// Log details for each trigger
	for i, trigger := range managedTriggers {
		logger.Info("trigger registered",
			"index", i,
			"workflows", workflows[i],
			"schedule", triggers[i].Schedule,
			"next_run", trigger.NextRun(),
		)
	}

	return &CronTriggerManager{
		triggers:  managedTriggers,
		workflows: workflows,
		logger:    logger,
	}, nil
}

// Start launches all triggers. Each trigger runs in its own goroutine.
// Returns immediately. All goroutines exit when ctx is cancelled.
func (m *CronTriggerManager) Start(ctx context.Context) {
	for _, trigger := range m.triggers {
		trigger.Start(ctx)
	}
}

// NextRun returns the earliest scheduled run time across all triggers.
// Returns zero time if there are no triggers.
func (m *CronTriggerManager) NextRun() time.Time {
	if len(m.triggers) == 0 {
		return time.Time{}
	}

	earliest := m.triggers[0].NextRun()
	for i := 1; i < len(m.triggers); i++ {
		next := m.triggers[i].NextRun()
		if next.Before(earliest) {
			earliest = next
		}
	}

	return earliest
}

// NextTriggerInfo contains information about the next scheduled trigger.
type NextTriggerInfo struct {
	Time      time.Time
	Workflows []string
}

// NextTrigger returns information about the next scheduled trigger.
// Returns the earliest scheduled run time and its associated workflows.
// Returns zero time and nil workflows if there are no triggers.
func (m *CronTriggerManager) NextTrigger() NextTriggerInfo {
	return m.NextTriggerAfter(time.Now())
}

// NextTriggerAfter is like NextTrigger, but returns the first trigger after t.
func (m *CronTriggerManager) NextTriggerAfter(t time.Time) NextTriggerInfo {
	if len(m.triggers) == 0 {
		return NextTriggerInfo{}
	}

	earliest := m.triggers[0].NextRunAfter(t)
	earliestIdx := 0

	for i := 1; i < len(m.triggers); i++ {
		next := m.triggers[i].NextRunAfter(t)
		if next.Before(earliest) {
			earliest = next
			earliestIdx = i
		}
	}

	return NextTriggerInfo{
		Time:      earliest,
		Workflows: m.workflows[earliestIdx],
	}
}

// ScheduledTrigger describes a configured trigger and when it next fires.
type ScheduledTrigger struct {
	// Workflows are the workflows to run, in execution order.
	Workflows []string
	// Schedule is the cron spec.
	Schedule string
	// NextRun is zero if the schedule never fires, e.g. "0 0 30 2 *".
	NextRun time.Time
}

// ScheduleAfter returns every trigger with its first run after t, soonest first.
// Triggers that never fire are last.
func (m *CronTriggerManager) ScheduleAfter(t time.Time) []ScheduledTrigger {
	schedule := make([]ScheduledTrigger, 0, len(m.triggers))
	for i, trigger := range m.triggers {
		schedule = append(schedule, ScheduledTrigger{
			Workflows: m.workflows[i],
			Schedule:  trigger.spec,
			NextRun:   trigger.NextRunAfter(t),
		})
	}

	slices.SortStableFunc(schedule, func(a, b ScheduledTrigger) int {
		if a.NextRun.IsZero() != b.NextRun.IsZero() {
			if a.NextRun.IsZero() {
				return 1
			}
			return -1
		}
		return a.NextRun.Compare(b.NextRun)
	})
	return schedule
}

// formatWorkflowList formats a workflow list for error messages.
func formatWorkflowList(workflows []string) string {
	result := ""
	for i, w := range workflows {
		if i > 0 {
			result += ","
		}
		result += w
	}
	return result
}
