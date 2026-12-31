package runs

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

// TestScheduledRuns runs the real workflows against servers on which every backup and PBS
// task fails, which also shows that a failed step doesn't stop the later ones.
func TestScheduledRuns(t *testing.T) {
	tests := []struct {
		name  string
		build func(workflows.Params) (workflow.Workflow, error)
		ipmi  string
		// wantRun lists the activities that ran, in order.
		wantRun []string
		// wantSkipped lists the activities that were skipped, sorted.
		wantSkipped []string
		// wantTasks lists the tasks PBS was asked to start, in order.
		wantTasks []string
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
			wantTasks: []string{
				"/api2/json/admin/sync/offsite/run",
				"/api2/json/admin/prune/offsite-retention/run",
				"/api2/json/admin/datastore/b2/gc",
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
			wantTasks: []string{
				"/api2/json/admin/prune/local-retention/run",
				"/api2/json/admin/datastore/tank/gc",
				"/api2/json/admin/sync/offsite/run",
				"/api2/json/admin/prune/offsite-retention/run",
				"/api2/json/admin/datastore/b2/gc",
				"/api2/json/admin/verify/v-test/run",
			},
		},
		{
			name:    "daily skips to the power-off if PBS can't be powered on",
			build:   NewDailyWorkflow,
			ipmi:    ipmiUnreachable,
			wantRun: []string{"poweron.PowerOnPBS", "poweroff.PowerOffPBS"},
			wantSkipped: []string{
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
			pbs, proxmox := newFailingServer(t), newFailingServer(t)

			wf, err := tt.build(workflows.Params{
				Config:   testConfig(pbs.URL, proxmox.URL),
				Logger:   slog.New(slog.DiscardHandler),
				Registry: registry,
			})
			require.NoError(t, err)
			require.Error(t, wf.Execute(context.Background()))

			run, skipped := splitByExecution(t, wf.GetAllResults())
			assert.Equal(t, tt.wantRun, run)
			assert.Equal(t, tt.wantSkipped, skipped)
			assert.Equal(t, tt.wantTasks, pbs.tasks)
		})
	}
}

// TestActivities checks what each of the smaller workflows contains. All of them power PBS
// on; only the command-line backup powers it off.
func TestActivities(t *testing.T) {
	tests := []struct {
		name  string
		build func(workflows.Params) (workflow.Workflow, error)
		want  []string // besides PowerOnPBS
	}{
		{name: "command-line backup", build: NewBackupWorkflow, want: []string{"backup.BackupVMs", "backup.BackupDirs", "poweroff.PowerOffPBS"}},
		{name: "power-on", build: NewPowerOnWorkflow},
		{name: "compute-backup", build: NewComputeWorkflow, want: []string{"backup.BackupVMs"}},
		{name: "dir-backup", build: NewDirsWorkflow, want: []string{"backup.BackupDirs"}},
		{name: "pbs-maintenance", build: NewMaintenanceWorkflow, want: []string{"maintenance.PrunePBS", "maintenance.GarbageCollectPBS"}},
		{name: "pbs-verify", build: NewVerifyWorkflow, want: []string{"maintenance.VerifyPBS"}},
		{name: "offsite-sync", build: NewOffsiteSyncWorkflow, want: []string{"offsite.OffsiteBackup"}},
		{name: "offsite-maintenance", build: NewOffsiteMaintenanceWorkflow, want: []string{"offsite.PruneOffsite", "offsite.GarbageCollectOffsite"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wf, err := tt.build(workflows.Params{
				Config: testConfig("https://pbs.test", "https://proxmox.test"),
				Logger: slog.New(slog.DiscardHandler),
			})
			require.NoError(t, err)

			var got []string
			for id := range wf.GetAllResults() {
				got = append(got, id.ShortString())
			}
			assert.ElementsMatch(t, append([]string{"poweron.PowerOnPBS"}, tt.want...), got)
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

// failingServer answers the ping that PowerOnPBS waits for and refuses everything else. It
// records the tasks it was asked to start.
type failingServer struct {
	*httptest.Server
	tasks []string // The steps run one at a time, so this needs no lock.
}

func newFailingServer(t *testing.T) *failingServer {
	s := &failingServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api2/json/ping" {
			_, _ = w.Write([]byte(`{"data":{"pong":true}}`))
			return
		}
		if r.Method == http.MethodPost {
			s.tasks = append(s.tasks, r.URL.Path)
		}
		http.Error(w, "refused", http.StatusForbidden)
	}))
	t.Cleanup(s.Close)
	return s
}

// fakeIPMITool puts an ipmitool with the given shell script body first in PATH.
func fakeIPMITool(t *testing.T, body string) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ipmitool"), []byte("#!/bin/sh\n"+body+"\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// splitByExecution returns the activities that ran, in start order, and those that were
// skipped, sorted by name. Any other final state fails the test.
func splitByExecution(t *testing.T, results map[workflow.ActivityID]*workflow.Result) (run, skipped []string) {
	started := make(map[string]time.Time, len(results))
	for id, result := range results {
		name := id.ShortString()
		if result.State == workflow.Skipped {
			skipped = append(skipped, name)
			continue
		}
		require.Equal(t, workflow.Completed, result.State, name)
		run = append(run, name)
		started[name] = result.StartTime
	}
	sort.Slice(run, func(i, j int) bool { return started[run[i]].Before(started[run[j]]) })
	sort.Strings(skipped)
	return run, skipped
}
