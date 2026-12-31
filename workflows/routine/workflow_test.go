package routine

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/config"
	"github.com/nomis52/goback/metrics"
	"github.com/nomis52/goback/workflow"
	"github.com/nomis52/goback/workflows"
)

const (
	// ipmiPoweredOn reports the host as on. The graceful shutdown is refused so that
	// PowerOffPBS goes straight to the hard power-off instead of polling.
	ipmiPoweredOn = `case "$*" in
*status*) echo "System Power : on" ;;
*soft*) exit 1 ;;
esac`
	// ipmiUnreachable fails every command.
	ipmiUnreachable = `exit 1`
)

// TestExecutionOrder runs the real workflows against servers on which every backup and PBS
// task fails, which also shows that a failed step doesn't stop the later ones.
func TestExecutionOrder(t *testing.T) {
	tests := []struct {
		name  string
		build func(workflows.Params) (workflow.Workflow, error)
		ipmi  string
		// wantRun lists the activities that ran, in order.
		wantRun []string
		// wantNotRun lists the activities that never started, sorted.
		wantNotRun []string
	}{
		{
			name:  "daily",
			build: NewDailyWorkflow,
			ipmi:  ipmiPoweredOn,
			wantRun: []string{
				"poweron.PowerOnPBS",
				"backup.BackupVMs",
				"backup.BackupDirs",
				"offsite.OffsiteBackup",
				"offsite.PruneOffsite",
				"offsite.GarbageCollectOffsite",
				"poweroff.PowerOffPBS",
			},
		},
		{
			name:  "weekly",
			build: NewWeeklyWorkflow,
			ipmi:  ipmiPoweredOn,
			wantRun: []string{
				"poweron.PowerOnPBS",
				"maintenance.PrunePBS",
				"maintenance.GarbageCollectPBS",
				"backup.BackupVMs",
				"backup.BackupDirs",
				"offsite.OffsiteBackup",
				"offsite.PruneOffsite",
				"offsite.GarbageCollectOffsite",
				"maintenance.VerifyPBS",
				"poweroff.PowerOffPBS",
			},
		},
		{
			name:    "daily only powers off if PBS can't be powered on",
			build:   NewDailyWorkflow,
			ipmi:    ipmiUnreachable,
			wantRun: []string{"poweron.PowerOnPBS", "poweroff.PowerOffPBS"},
			wantNotRun: []string{
				"backup.BackupDirs",
				"backup.BackupVMs",
				"offsite.GarbageCollectOffsite",
				"offsite.OffsiteBackup",
				"offsite.PruneOffsite",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeIPMITool(t, tt.ipmi)
			registry, err := metrics.NewScrapeRegistry()
			require.NoError(t, err)

			wf, err := tt.build(workflows.Params{
				Config:   testConfig(failingServer(t), failingServer(t)),
				Logger:   slog.New(slog.DiscardHandler),
				Registry: registry,
			})
			require.NoError(t, err)
			require.Error(t, wf.Execute(context.Background()))

			run, notRun := splitByExecution(wf.GetAllResults())
			assert.Equal(t, tt.wantRun, run)
			assert.Equal(t, tt.wantNotRun, notRun)
		})
	}
}

func TestInvalidPBSHost(t *testing.T) {
	wf, err := NewDailyWorkflow(workflows.Params{
		Config: testConfig("pbs-without-scheme", "https://proxmox.test"),
		Logger: slog.New(slog.DiscardHandler),
	})
	require.Error(t, err)
	assert.Equal(t, "failed to create PBS client: host URL must include scheme (http:// or https://): pbs-without-scheme", err.Error())
	assert.Nil(t, wf)
}

func testConfig(pbsHost, proxmoxHost string) *config.Config {
	return &config.Config{
		Proxmox: config.ProxmoxConfig{Host: proxmoxHost},
		PBS: config.PBSConfig{
			Host:             pbsHost,
			IPMI:             config.IPMIConfig{Host: "ipmi.test"},
			Token:            "goback@pbs!maint:secret",
			PruneJob:         "local-retention",
			Datastore:        "tank",
			VerifyJob:        "v-test",
			SyncJob:          "offsite",
			OffsitePruneJob:  "offsite-retention",
			OffsiteDatastore: "b2",
			TaskTimeout:      time.Minute,
			VerifyTimeout:    time.Minute,
			SyncTimeout:      time.Minute,
		},
	}
}

// failingServer answers the ping that PowerOnPBS waits for and refuses everything else.
func failingServer(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && filepath.Base(r.URL.Path) == "ping" {
			_, _ = w.Write([]byte(`{"data":{"pong":true}}`))
			return
		}
		http.Error(w, "refused", http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// fakeIPMITool puts an ipmitool with the given shell script body first in PATH.
func fakeIPMITool(t *testing.T, body string) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ipmitool"), []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// splitByExecution returns the activities that ran, in start order, and those that didn't,
// sorted by name.
func splitByExecution(results map[workflow.ActivityID]*workflow.Result) (run, notRun []string) {
	started := make(map[string]time.Time, len(results))
	for id, result := range results {
		name := id.ShortString()
		if result.StartTime.IsZero() {
			notRun = append(notRun, name)
			continue
		}
		run = append(run, name)
		started[name] = result.StartTime
	}
	sort.Slice(run, func(i, j int) bool { return started[run[i]].Before(started[run[j]]) })
	sort.Strings(notRun)
	return run, notRun
}
