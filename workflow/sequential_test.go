package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSequentialExecution(t *testing.T) {
	tests := []struct {
		name       string
		provider   seqProvider
		other      seqOther
		wantRuns   []string
		wantStates map[string]ActivityState
		wantErrs   []string
	}{
		{
			name:       "runs in the order added",
			wantRuns:   []string{"provider", "other", "dependent"},
			wantStates: map[string]ActivityState{"seqProvider": Completed, "seqOther": Completed, "seqDependent": Completed},
		},
		{
			name:       "failure only skips dependents",
			provider:   seqProvider{execErr: errors.New("no power")},
			wantRuns:   []string{"provider", "other"},
			wantStates: map[string]ActivityState{"seqProvider": Completed, "seqOther": Completed, "seqDependent": Skipped},
			wantErrs:   []string{"seqProvider failed: no power", "seqDependent skipped due to dependency failure"},
		},
		{
			name:       "unrelated failure skips nothing",
			other:      seqOther{execErr: errors.New("disk full")},
			wantRuns:   []string{"provider", "other", "dependent"},
			wantStates: map[string]ActivityState{"seqProvider": Completed, "seqOther": Completed, "seqDependent": Completed},
			wantErrs:   []string{"seqOther failed: disk full"},
		},
		{
			name:       "failed Init counts as that activity failing",
			other:      seqOther{initErr: errors.New("not configured")},
			wantRuns:   []string{"provider", "dependent"},
			wantStates: map[string]ActivityState{"seqProvider": Completed, "seqOther": Completed, "seqDependent": Completed},
			wantErrs:   []string{"seqOther failed: initialization failed: not configured"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var runs []string
			tt.provider.runs, tt.other.runs = &runs, &runs

			o := NewOrchestrator(WithSequentialExecution())
			require.NoError(t, o.AddActivity(&tt.provider, &tt.other, &seqDependent{runs: &runs}))
			err := o.Execute(context.Background())

			if len(tt.wantErrs) == 0 {
				require.NoError(t, err)
			}
			for _, want := range tt.wantErrs {
				assert.ErrorContains(t, err, want)
			}
			assert.Equal(t, tt.wantRuns, runs)

			states := make(map[string]ActivityState)
			for id, result := range o.GetAllResults() {
				states[id.Type] = result.State
			}
			assert.Equal(t, tt.wantStates, states)
		})
	}
}

func TestDependencyProviderErrors(t *testing.T) {
	const pkg = "github.com/nomis52/goback/workflow."

	t.Run("missing", func(t *testing.T) {
		var runs []string
		o := NewOrchestrator()
		require.NoError(t, o.AddActivity(&seqOther{runs: &runs}, &seqDependent{runs: &runs}))
		err := o.Execute(context.Background())
		require.Error(t, err)
		assert.Equal(t, "dependency analysis failed: activity "+pkg+"seqDependent depends on workflow.seqProvider, which was not added", err.Error())
		assert.Empty(t, runs, "nothing runs")
	})

	t.Run("duplicate", func(t *testing.T) {
		o := NewOrchestrator()
		err := o.AddActivity(&seqProvider{}, &seqProvider{})
		require.Error(t, err)
		assert.Equal(t, "activity of type "+pkg+"seqProvider already exists", err.Error())
	})

	t.Run("added after its dependent in a sequential run", func(t *testing.T) {
		var runs []string
		o := NewOrchestrator(WithSequentialExecution())
		require.NoError(t, o.AddActivity(&seqDependent{runs: &runs}, &seqProvider{runs: &runs}))
		err := o.Execute(context.Background())
		require.Error(t, err)
		assert.Equal(t, "dependency analysis failed: activity "+pkg+"seqDependent must be added after "+pkg+"seqProvider, which it depends on", err.Error())
		assert.Empty(t, runs, "nothing runs")
	})
}

type seqProvider struct {
	execErr error
	runs    *[]string
}

func (a *seqProvider) Init() error { return nil }

func (a *seqProvider) Execute(context.Context) error {
	*a.runs = append(*a.runs, "provider")
	return a.execErr
}

type seqOther struct {
	initErr error
	execErr error
	runs    *[]string
}

func (a *seqOther) Init() error { return a.initErr }

func (a *seqOther) Execute(context.Context) error {
	*a.runs = append(*a.runs, "other")
	return a.execErr
}

type seqDependent struct {
	_    *seqProvider
	runs *[]string
}

func (a *seqDependent) Init() error { return nil }

func (a *seqDependent) Execute(context.Context) error {
	*a.runs = append(*a.runs, "dependent")
	return nil
}
