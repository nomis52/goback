package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/nomis52/goback/server/cron"
)

func TestScheduleHandler(t *testing.T) {
	tests := []struct {
		name     string
		triggers []cron.ScheduledTrigger
		want     string
	}{
		{
			name: "no triggers",
			want: `[]`,
		},
		{
			name: "two triggers",
			triggers: []cron.ScheduledTrigger{
				{
					Workflows: []string{"combined-backup", "power-off"},
					Schedule:  "5 12 * * *",
					NextRun:   time.Date(2026, time.January, 2, 12, 5, 0, 0, time.UTC),
				},
				{
					Workflows: []string{"demo"},
					Schedule:  "0 0 * * *",
					NextRun:   time.Date(2026, time.January, 3, 0, 0, 0, 0, time.UTC),
				},
			},
			want: `[
				{"workflows":["combined-backup","power-off"],"schedule":"5 12 * * *","next_run":"2026-01-02T12:05:00Z"},
				{"workflows":["demo"],"schedule":"0 0 * * *","next_run":"2026-01-03T00:00:00Z"}
			]`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/schedule", nil)

			NewScheduleHandler(fakeScheduleProvider(tt.triggers)).ServeHTTP(w, req)

			assert.Equal(t, http.StatusOK, w.Code)
			assert.JSONEq(t, tt.want, w.Body.String())
		})
	}
}

type fakeScheduleProvider []cron.ScheduledTrigger

func (f fakeScheduleProvider) Schedule() []cron.ScheduledTrigger {
	return f
}
