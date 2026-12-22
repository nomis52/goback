package handlers

import (
	"net/http"
	"time"

	"github.com/nomis52/goback/server/cron"
)

// ScheduleEntry is one cron trigger in the response for /api/schedule.
type ScheduleEntry struct {
	Workflows []string  `json:"workflows"`
	Schedule  string    `json:"schedule"` // Cron spec
	NextRun   time.Time `json:"next_run"`
}

// ScheduleProvider provides access to the configured cron triggers.
type ScheduleProvider interface {
	Schedule() []cron.ScheduledTrigger
}

// ScheduleHandler handles requests for the workflow schedule.
type ScheduleHandler struct {
	provider ScheduleProvider
}

// NewScheduleHandler creates a new ScheduleHandler.
func NewScheduleHandler(provider ScheduleProvider) *ScheduleHandler {
	return &ScheduleHandler{
		provider: provider,
	}
}

// ServeHTTP implements http.Handler.
func (h *ScheduleHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	triggers := h.provider.Schedule()
	entries := make([]ScheduleEntry, 0, len(triggers))
	for _, trigger := range triggers {
		entries = append(entries, ScheduleEntry{
			Workflows: trigger.Workflows,
			Schedule:  trigger.Schedule,
			NextRun:   trigger.NextRun,
		})
	}
	writeJSON(w, http.StatusOK, entries)
}
