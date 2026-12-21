package runner

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/config"
	"github.com/nomis52/goback/workflow"
	"github.com/nomis52/goback/workflows"
)

func TestRunner_Pause(t *testing.T) {
	const pause = 24 * time.Hour
	start := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	until := start.Add(pause)

	tests := []struct {
		name            string
		pause           bool
		resume          bool
		elapsed         time.Duration
		wantPausedUntil *time.Time
		wantErr         string
	}{
		{
			name: "never paused",
		},
		{
			name:            "paused",
			pause:           true,
			wantPausedUntil: &until,
			wantErr:         "workflows are paused until 2026-01-03T03:04:05Z",
		},
		{
			name:            "just before expiry",
			pause:           true,
			elapsed:         pause - time.Nanosecond,
			wantPausedUntil: &until,
			wantErr:         "workflows are paused until 2026-01-03T03:04:05Z",
		},
		{
			name:    "expired",
			pause:   true,
			elapsed: pause,
		},
		{
			name:   "resumed",
			pause:  true,
			resume: true,
		},
		{
			name:   "resume without a pause",
			resume: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := start
			r := newPauseTestRunner(WithClock(func() time.Time { return now }))

			if tt.pause {
				assert.Equal(t, until, r.Pause(pause))
			}
			if tt.resume {
				r.Resume()
			}
			now = now.Add(tt.elapsed)

			assert.Equal(t, tt.wantPausedUntil, r.PausedUntil())

			err := r.Run([]string{"noop"})
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrPaused)
			assert.Equal(t, tt.wantErr, err.Error())
			assert.False(t, r.IsRunning())
		})
	}
}

type pauseTestConfigProvider struct{}

func (pauseTestConfigProvider) Config() *config.Config {
	return &config.Config{}
}

func newPauseTestRunner(opts ...Option) *Runner {
	factories := map[string]WorkflowFactory{
		"noop": func(workflows.Params) (workflow.Workflow, error) {
			return workflow.Compose(), nil
		},
	}
	return New(slog.New(slog.DiscardHandler), pauseTestConfigProvider{}, factories, opts...)
}
