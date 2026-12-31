package offsite

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/pbsclient"
	"github.com/nomis52/goback/workflow"
)

func TestOffsiteMaintenanceInit(t *testing.T) {
	tests := []struct {
		name     string
		activity workflow.Activity
		wantErr  string
	}{
		{name: "prune valid", activity: &PruneOffsite{Registry: newTestRegistry(t), Token: "t", PruneJob: "p", TaskTimeout: testTimeout}},
		{name: "prune missing job", activity: &PruneOffsite{Token: "t", TaskTimeout: testTimeout}, wantErr: "missing PBS config: offsite_prune_job is not set"},
		{name: "prune missing token", activity: &PruneOffsite{Registry: newTestRegistry(t), PruneJob: "p", TaskTimeout: testTimeout}, wantErr: "missing PBS config: token is not set"},
		{name: "gc valid", activity: &GarbageCollectOffsite{Registry: newTestRegistry(t), Token: "t", Datastore: "d", TaskTimeout: testTimeout}},
		{name: "gc missing datastore", activity: &GarbageCollectOffsite{Token: "t", TaskTimeout: testTimeout}, wantErr: "missing PBS config: offsite_datastore is not set"},
		{name: "gc missing token", activity: &GarbageCollectOffsite{Registry: newTestRegistry(t), Datastore: "d", TaskTimeout: testTimeout}, wantErr: "missing PBS config: token is not set"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.activity.Init()
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantErr, err.Error())
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestOffsiteMaintenanceExecute checks that each activity acts on the off-site job or
// datastore and reports a failure to start.
func TestOffsiteMaintenanceExecute(t *testing.T) {
	const (
		prunePath = "/api2/json/admin/prune/offsite-retention/run"
		gcPath    = "/api2/json/admin/datastore/b2/gc"
	)
	tests := []struct {
		name      string
		gc        bool
		runStatus int
		wantPath  string
		wantErr   string
	}{
		{name: "prune ok", runStatus: http.StatusOK, wantPath: prunePath},
		{name: "prune forbidden", runStatus: http.StatusForbidden, wantPath: prunePath, wantErr: "failed to start prune job offsite-retention"},
		{name: "gc ok", gc: true, runStatus: http.StatusOK, wantPath: gcPath},
		{name: "gc forbidden", gc: true, runStatus: http.StatusForbidden, wantPath: gcPath, wantErr: "failed to start garbage collection on b2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := &fakePBS{runStatus: tt.runStatus, taskExit: "OK", upid: "UPID:pbs:00001234:0000ABCD:00000003:6900A1B2:task:x:root@pam:"}
			ts := httptest.NewServer(server)
			defer ts.Close()

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			client, err := pbsclient.New(ts.URL, pbsclient.WithToken("goback@pbs!maint:secret"), pbsclient.WithLogger(logger))
			require.NoError(t, err)

			var a workflow.Activity
			if tt.gc {
				a = &GarbageCollectOffsite{
					PBSClient: client, Logger: logger, Registry: newTestRegistry(t), Token: "goback@pbs!maint:secret",
					StatusLine: activity.NewStatusLine(workflow.ActivityID{Module: "offsite", Type: "GarbageCollectOffsite"}, logger, nil),
					Datastore:  "b2", TaskTimeout: testTimeout,
				}
			} else {
				a = &PruneOffsite{
					PBSClient: client, Logger: logger, Registry: newTestRegistry(t), Token: "goback@pbs!maint:secret",
					StatusLine: activity.NewStatusLine(workflow.ActivityID{Module: "offsite", Type: "PruneOffsite"}, logger, nil),
					PruneJob:   "offsite-retention", TaskTimeout: testTimeout,
				}
			}
			require.NoError(t, a.Init())

			err = a.Execute(context.Background())

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.wantPath, server.runPath)
		})
	}
}
