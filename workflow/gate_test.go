package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGate(t *testing.T) {
	tests := []struct {
		name     string
		firstErr error
		nextErr  error
		wantRuns []string
		wantErr  string
	}{
		{name: "runs both in order", wantRuns: []string{"first", "next"}},
		{
			name:     "first failing stops next",
			firstErr: errors.New("no power"),
			wantRuns: []string{"first"},
			wantErr:  "remaining steps not run: no power",
		},
		{
			name:     "next failing is reported",
			nextErr:  errors.New("disk full"),
			wantRuns: []string{"first", "next"},
			wantErr:  "disk full",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var runs []string
			first := &gateStub{name: "first", err: tt.firstErr, runs: &runs}
			next := &gateStub{name: "next", err: tt.nextErr, runs: &runs}

			g := Gate(first, next)
			err := g.Execute(context.Background())

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantErr, err.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantRuns, runs)
			assert.Len(t, g.GetAllResults(), 2, "results of both workflows are visible even if next never ran")
		})
	}
}

// gateStub is a Workflow that records that it ran and returns err.
type gateStub struct {
	name string
	err  error
	runs *[]string
}

func (s *gateStub) Execute(context.Context) error {
	*s.runs = append(*s.runs, s.name)
	return s.err
}

func (s *gateStub) GetAllResults() map[ActivityID]*Result {
	return map[ActivityID]*Result{{Module: "stub", Type: s.name}: {State: NotStarted}}
}
