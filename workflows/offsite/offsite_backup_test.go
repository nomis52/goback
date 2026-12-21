package offsite

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/pbsclient"
	"github.com/nomis52/goback/metrics"
	"github.com/nomis52/goback/workflow"
)

const (
	testSyncUPID = "UPID:pbs:00001234:0000ABCD:00000003:6900A1B2:syncjob:offsite:root@pam:"
	testTimeout  = time.Minute
	// testShortTimeout makes the wait give up on its first poll without sleeping
	// in the test: the task is reported as running and the deadline is already past.
	testShortTimeout = time.Nanosecond
)

func TestOffsiteBackupInit(t *testing.T) {
	tests := []struct {
		name     string
		activity OffsiteBackup
		wantErr  string
	}{
		{
			name:     "valid",
			activity: OffsiteBackup{Token: "t", SyncJob: "offsite", SyncTimeout: testTimeout},
		},
		{
			name:     "missing sync job",
			activity: OffsiteBackup{Token: "t", SyncTimeout: testTimeout},
			wantErr:  "missing PBS config: sync_job is not set",
		},
		{
			name:     "missing token",
			activity: OffsiteBackup{SyncJob: "offsite", SyncTimeout: testTimeout},
			wantErr:  "missing PBS config: token is not set",
		},
		{
			name:     "non-positive timeout",
			activity: OffsiteBackup{Token: "t", SyncJob: "offsite"},
			wantErr:  "PBS sync_timeout must be positive, got 0s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.activity.Registry = newTestRegistry(t)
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

func TestOffsiteBackupExecute(t *testing.T) {
	tests := []struct {
		name    string
		server  *fakePBS
		timeout time.Duration
		wantErr string
	}{
		{
			name:    "sync job finishes ok",
			server:  &fakePBS{runStatus: http.StatusOK, taskExit: "OK"},
			timeout: testTimeout,
		},
		{
			name:    "sync job finishes with warnings",
			server:  &fakePBS{runStatus: http.StatusOK, taskExit: "WARNINGS: 1"},
			timeout: testTimeout,
		},
		{
			name:    "sync job fails",
			server:  &fakePBS{runStatus: http.StatusOK, taskExit: "sync failed with some errors."},
			timeout: testTimeout,
			wantErr: "sync job offsite failed after ",
		},
		{
			name:    "sync job cannot be started",
			server:  &fakePBS{runStatus: http.StatusForbidden},
			timeout: testTimeout,
			wantErr: "failed to start sync job offsite: unexpected status code: 403 (Forbidden)",
		},
		{
			name:    "sync job does not finish in time",
			server:  &fakePBS{runStatus: http.StatusOK, taskRunning: true},
			timeout: testShortTimeout,
			wantErr: "sync job offsite did not finish within 1ns; task " + testSyncUPID + " keeps running on PBS",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.server.upid = testSyncUPID
			ts := httptest.NewServer(tt.server)
			defer ts.Close()

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			client, err := pbsclient.New(ts.URL, pbsclient.WithToken("goback@pbs!maint:secret"), pbsclient.WithLogger(logger))
			require.NoError(t, err)

			a := &OffsiteBackup{
				PBSClient:   client,
				Logger:      logger,
				StatusLine:  activity.NewStatusLine(workflow.ActivityID{Module: "offsite", Type: "OffsiteBackup"}, logger, nil),
				Registry:    newTestRegistry(t),
				Token:       "goback@pbs!maint:secret",
				SyncJob:     "offsite",
				SyncTimeout: tt.timeout,
			}
			require.NoError(t, a.Init())

			err = a.Execute(context.Background())

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, "/api2/json/admin/sync/offsite/run", tt.server.runPath)
			assert.Equal(t, "PBSAPIToken=goback@pbs!maint:secret", tt.server.auth)
		})
	}
}

// Test helper types

// fakePBS is a minimal PBS API: one endpoint that starts a task (any POST) and the
// task status endpoint. It records the POST path and Authorization header.
type fakePBS struct {
	upid        string
	runStatus   int    // HTTP status for the start request
	runBody     string // optional body for a non-200 start response
	taskExit    string // exit status reported once the task has stopped
	taskRunning bool   // report the task as still running on every status call

	runPath string
	auth    string
}

func (f *fakePBS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		f.runPath = r.URL.Path
		f.auth = r.Header.Get("Authorization")
		w.WriteHeader(f.runStatus)
		if f.runStatus != http.StatusOK {
			w.Write([]byte(f.runBody))
			return
		}
		w.Write([]byte(`{"data":"` + f.upid + `"}`))
	case http.MethodGet:
		if f.taskRunning {
			w.Write([]byte(`{"data":{"upid":"` + f.upid + `","status":"running"}}`))
			return
		}
		w.Write([]byte(`{"data":{"upid":"` + f.upid + `","status":"stopped","exitstatus":"` + f.taskExit + `"}}`))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// newTestRegistry returns a fresh metrics registry so each test can register the
// activity's metrics without colliding with another test's.
func newTestRegistry(t *testing.T) metrics.Registry {
	t.Helper()
	registry, err := metrics.NewScrapeRegistry()
	require.NoError(t, err)
	return registry
}
