package backup

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/proxmoxclient"
	"github.com/nomis52/goback/metrics"
	"github.com/nomis52/goback/workflow"
)

const (
	testBackupUPID    = "UPID:pve6:00244B05:02965010:6B065F29:vzdump:106:backup@pve!goback:"
	testBackupTimeout = 10 * time.Second
	testPollInterval  = time.Millisecond
)

// Canned task-status responses. A poll either answers with a Proxmox task status
// or fails with an HTTP status code, the way a dropped proxied connection (596) or
// a pveproxy error (500) does.
var (
	pollRunning     = taskPoll{status: "running"}
	pollOK          = taskPoll{status: "stopped", exitStatus: "OK"}
	pollFailed      = taskPoll{status: "stopped", exitStatus: "command 'rsync' failed: exit code 23"}
	pollBrokenPipe  = taskPoll{httpStatus: 596}
	pollServerError = taskPoll{httpStatus: http.StatusInternalServerError}
)

// TestBackupVMsExecutePolling drives a single guest's backup through a fake
// Proxmox API and scripts the task-status polls. Transient poll failures must not
// fail the backup, because the vzdump task keeps running on the node regardless;
// only a run of them long enough to mean the API is really gone may.
func TestBackupVMsExecutePolling(t *testing.T) {
	tests := []struct {
		name      string
		polls     []taskPoll
		wantErr   string
		wantPolls int
	}{
		{
			name:      "task finishes ok",
			polls:     []taskPoll{pollRunning, pollRunning, pollOK},
			wantPolls: 3,
		},
		{
			name:      "task fails",
			polls:     []taskPoll{pollRunning, pollFailed},
			wantErr:   "1 backup(s) failed:\n  - backup failed for VMID 106: backup failed with exit status: command 'rsync' failed: exit code 23",
			wantPolls: 2,
		},
		{
			name:      "transient poll failures are retried",
			polls:     []taskPoll{pollRunning, pollBrokenPipe, pollServerError, pollRunning, pollOK},
			wantPolls: 5,
		},
		{
			name:      "a successful poll resets the failure count",
			polls:     append(append(repeatPoll(pollBrokenPipe, taskStatusMaxConsecutiveFailures-1), pollRunning), append(repeatPoll(pollBrokenPipe, taskStatusMaxConsecutiveFailures-1), pollOK)...),
			wantPolls: 2 * taskStatusMaxConsecutiveFailures,
		},
		{
			name:      "persistent poll failures give up",
			polls:     repeatPoll(pollBrokenPipe, taskStatusMaxConsecutiveFailures),
			wantErr:   "1 backup(s) failed:\n  - backup failed for VMID 106: task status unavailable after 30 consecutive polls: unexpected status code: 596 (status code 596)",
			wantPolls: taskStatusMaxConsecutiveFailures,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pve := &fakeProxmox{polls: tt.polls}
			ts := httptest.NewServer(pve)
			defer ts.Close()

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			client, err := proxmoxclient.New(ts.URL, proxmoxclient.WithLogger(logger))
			require.NoError(t, err)

			a := &BackupVMs{
				ProxmoxClient:       client,
				Logger:              logger,
				Registry:            newTestRegistry(t),
				StatusLine:          activity.NewStatusLine(workflow.ActivityID{Module: "backup", Type: "BackupVMs"}, logger, nil),
				BackupTimeout:       testBackupTimeout,
				Storage:             "pbs",
				MaxBackupAge:        time.Hour,
				Mode:                "snapshot",
				StatusCheckInterval: testPollInterval,
			}
			require.NoError(t, a.Init())

			err = a.Execute(context.Background())

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantErr, err.Error())
			} else {
				assert.NoError(t, err)
			}
			assert.Equal(t, 1, pve.backupsStarted(), "vzdump requests")
			assert.Equal(t, tt.wantPolls, pve.pollCount(), "status polls")
		})
	}
}

// TestBackupVMsExecuteStoppedGuest checks when a stopped guest is skipped. It must
// be backed up whenever it may have changed since its last backup, including when
// the API cannot show whether it did.
func TestBackupVMsExecuteStoppedGuest(t *testing.T) {
	const (
		day     = 24 * time.Hour
		audit   = `{"Sys.Audit":1,"VM.Audit":1}`
		noAudit = `{"VM.Audit":1}`
	)

	tests := []struct {
		name        string
		status      string
		backupAge   time.Duration // zero means never backed up
		privileges  string
		taskNode    string // node whose log holds the guest's task
		taskType    string // empty means no task
		taskAge     time.Duration
		tasksStatus int
		wantBackups int
	}{
		{name: "no state change on record", status: "stopped", backupAge: 2 * day, privileges: audit},
		{name: "stopped before last backup", status: "stopped", backupAge: 2 * day, privileges: audit, taskNode: "pve2", taskType: "vzstop", taskAge: 3 * day},
		{name: "stopped since last backup", status: "stopped", backupAge: 2 * day, privileges: audit, taskNode: "pve2", taskType: "vzstop", taskAge: day, wantBackups: 1},
		{name: "started since last backup", status: "stopped", backupAge: 2 * day, privileges: audit, taskNode: "pve2", taskType: "vzstart", taskAge: day, wantBackups: 1},
		{name: "started on another node since last backup", status: "stopped", backupAge: 2 * day, privileges: audit, taskNode: "pve3", taskType: "vzstart", taskAge: day, wantBackups: 1},
		{name: "last backup older than stopped limit", status: "stopped", backupAge: 31 * day, privileges: audit, wantBackups: 1},
		{name: "never backed up", status: "stopped", privileges: audit, wantBackups: 1},
		{name: "token cannot see other users' tasks", status: "stopped", backupAge: 2 * day, privileges: noAudit, wantBackups: 1},
		{name: "task log unavailable", status: "stopped", backupAge: 2 * day, privileges: audit, tasksStatus: http.StatusInternalServerError, wantBackups: 1},
		{name: "running guest", status: "running", backupAge: 2 * day, privileges: audit, wantBackups: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now()
			backups := `[]`
			if tt.backupAge > 0 {
				backups = fmt.Sprintf(`[{"content":"backup","subtype":"lxc","vmid":100,"volid":"pbs:backup/ct/100/x","ctime":%d}]`, now.Add(-tt.backupAge).Unix())
			}
			var started atomic.Int32

			mux := http.NewServeMux()
			reply := func(pattern, data string) {
				mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"data":%s}`, data)
				})
			}
			reply("GET /api2/json/version", `{"release":"9.3","version":"9.3.1"}`)
			// vmid 101 was backed up just now and only adds a second node.
			reply("GET /api2/json/cluster/resources", fmt.Sprintf(`[
				{"vmid":100,"name":"claude","node":"pve2","status":%q,"type":"lxc"},
				{"vmid":101,"name":"other","node":"pve3","status":"running","type":"lxc"}]`, tt.status))
			mux.HandleFunc("GET /api2/json/nodes/{node}/storage/pbs/content", func(w http.ResponseWriter, _ *http.Request) {
				other := fmt.Sprintf(`{"content":"backup","subtype":"lxc","vmid":101,"volid":"pbs:backup/ct/101/x","ctime":%d}`, now.Unix())
				list := strings.Replace(strings.TrimSuffix(backups, "]")+","+other+"]", "[,", "[", 1)
				fmt.Fprintf(w, `{"data":%s}`, list)
			})
			mux.HandleFunc("GET /api2/json/access/permissions", func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"data":{%q:%s}}`, r.URL.Query().Get("path"), tt.privileges)
			})
			mux.HandleFunc("GET /api2/json/nodes/{node}/tasks", func(w http.ResponseWriter, r *http.Request) {
				if tt.tasksStatus != 0 {
					w.WriteHeader(tt.tasksStatus)
					return
				}
				if tt.taskType == "" || r.PathValue("node") != tt.taskNode {
					fmt.Fprint(w, `{"data":[]}`)
					return
				}
				at := now.Add(-tt.taskAge).Unix()
				fmt.Fprintf(w, `{"data":[{"type":%q,"id":"100","status":"OK","starttime":%d,"endtime":%d}]}`, tt.taskType, at, at)
			})
			mux.HandleFunc("POST /api2/json/nodes/pve2/vzdump", func(w http.ResponseWriter, _ *http.Request) {
				started.Add(1)
				fmt.Fprintf(w, `{"data":%q}`, testBackupUPID)
			})
			reply("GET /api2/json/nodes/pve2/tasks/{upid}/status", `{"status":"stopped","exitstatus":"OK"}`)
			ts := httptest.NewServer(mux)
			defer ts.Close()

			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			client, err := proxmoxclient.New(ts.URL, proxmoxclient.WithLogger(logger))
			require.NoError(t, err)

			a := &BackupVMs{
				ProxmoxClient:       client,
				Logger:              logger,
				Registry:            newTestRegistry(t),
				StatusLine:          activity.NewStatusLine(workflow.ActivityID{Module: "backup", Type: "BackupVMs"}, logger, nil),
				BackupTimeout:       testBackupTimeout,
				Storage:             "pbs",
				MaxBackupAge:        time.Hour,
				MaxStoppedBackupAge: 30 * day,
				Mode:                "snapshot",
				StatusCheckInterval: testPollInterval,
			}
			require.NoError(t, a.Init())
			require.NoError(t, a.Execute(context.Background()))
			assert.Equal(t, tt.wantBackups, int(started.Load()), "vzdump requests")
		})
	}
}

// repeatPoll returns n copies of p.
func repeatPoll(p taskPoll, n int) []taskPoll {
	polls := make([]taskPoll, 0, n)
	for i := 0; i < n; i++ {
		polls = append(polls, p)
	}
	return polls
}

// newTestRegistry returns a fresh metrics registry so each test can register the
// activity's metrics without colliding with another test's.
func newTestRegistry(t *testing.T) metrics.Registry {
	t.Helper()
	registry, err := metrics.NewScrapeRegistry()
	require.NoError(t, err)
	return registry
}

// taskPoll is one scripted answer to a task-status poll. A non-zero httpStatus
// fails the request with that code; otherwise the task status is returned.
type taskPoll struct {
	httpStatus int
	status     string
	exitStatus string
}

// fakeProxmox serves just enough of the PVE API for BackupVMs to back up one
// running container (vmid 106 on pve6) that has never been backed up: version,
// cluster resources, an empty backup listing, the vzdump call, and a scripted
// sequence of task-status answers. Once the script runs out the last answer
// repeats, so a test cannot hang on an exhausted script.
type fakeProxmox struct {
	polls []taskPoll

	mu      sync.Mutex
	backups int
	polled  int
}

func (f *fakeProxmox) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api2/json/version":
		w.Write([]byte(`{"data":{"release":"9.2","version":"9.2.28"}}`))
	case r.Method == http.MethodGet && r.URL.Path == "/api2/json/cluster/resources":
		w.Write([]byte(`{"data":[{"vmid":106,"name":"victoriametrics","node":"pve6","status":"running","type":"lxc"}]}`))
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/storage/pbs/content"):
		w.Write([]byte(`{"data":[]}`))
	case r.Method == http.MethodPost && r.URL.Path == "/api2/json/nodes/pve6/vzdump":
		f.mu.Lock()
		f.backups++
		f.mu.Unlock()
		w.Write([]byte(`{"data":"` + testBackupUPID + `"}`))
	case r.Method == http.MethodGet && r.URL.Path == "/api2/json/nodes/pve6/tasks/"+testBackupUPID+"/status":
		f.mu.Lock()
		poll := f.polls[min(f.polled, len(f.polls)-1)]
		f.polled++
		f.mu.Unlock()
		if poll.httpStatus != 0 {
			w.WriteHeader(poll.httpStatus)
			return
		}
		w.Write([]byte(`{"data":{"upid":"` + testBackupUPID + `","status":"` + poll.status + `","exitstatus":"` + poll.exitStatus + `"}}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// backupsStarted returns how many vzdump requests were made.
func (f *fakeProxmox) backupsStarted() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.backups
}

// pollCount returns how many task-status polls were answered.
func (f *fakeProxmox) pollCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.polled
}
