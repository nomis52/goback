package offsite

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/config"
	"github.com/nomis52/goback/workflows"
)

// TestNewWorkflow checks that the workflow only syncs: it must not power PBS on or off.
func TestNewWorkflow(t *testing.T) {
	tests := []struct {
		name    string
		host    string
		wantErr string
	}{
		{name: "valid config builds a sync-only workflow", host: "https://pbs.test"},
		{
			name:    "invalid PBS host fails",
			host:    "pbs-without-scheme",
			wantErr: "failed to create PBS client: host URL must include scheme (http:// or https://): pbs-without-scheme",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf, err := NewWorkflow(workflows.Params{
				Config: &config.Config{PBS: config.PBSConfig{Host: tt.host, Token: "goback@pbs!maint:secret", SyncJob: "offsite"}},
				Logger: slog.Default(),
			})

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantErr, err.Error())
				assert.Nil(t, wf)
				return
			}
			require.NoError(t, err)
			var activities []string
			for id := range wf.GetAllResults() {
				activities = append(activities, id.ShortString())
			}
			assert.Equal(t, []string{"offsite.OffsiteBackup"}, activities)
		})
	}
}
