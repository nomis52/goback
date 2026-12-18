package proxmoxclient

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVersion(t *testing.T) {
	tests := []struct {
		name           string
		serverResponse string
		status         int
		wantErr        string
		verifyFn       func(t *testing.T, resp string)
	}{
		{
			name:           "success",
			serverResponse: `{"data":{"version":"7.1-10","release":"2021-11-23"}}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, resp string) {
				assert.Equal(t, `{"data":{"version":"7.1-10","release":"2021-11-23"}}`, resp)
			},
		},
		{
			name:           "http error",
			serverResponse: "internal server error",
			status:         http.StatusInternalServerError,
			wantErr:        "unexpected status code: 500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api2/json/version", r.URL.Path)
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.serverResponse))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)
			resp, err := client.Version()

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
				if tt.verifyFn != nil {
					tt.verifyFn(t, resp)
				}
			}
		})
	}
}

func TestListComputeResources(t *testing.T) {
	tests := []struct {
		name           string
		serverResponse string
		status         int
		wantErr        string
		verifyFn       func(t *testing.T, resources []Resource)
	}{
		{
			name: "success",
			serverResponse: `{
				"data": [
					{
						"vmid": 100,
						"name": "web-server",
						"node": "pve-node1",
						"status": "running",
						"template": 0,
						"type": "qemu",
						"maxmem": 2147483648,
						"maxdisk": 34359738368,
						"cpu": 0.123,
						"mem": 1073741824,
						"uptime": 12345
					},
					{
						"vmid": 101,
						"name": "database",
						"node": "pve-node2",
						"status": "stopped",
						"template": 0,
						"type": "qemu",
						"maxmem": 4294967296,
						"maxdisk": 68719476736,
						"cpu": 0.0,
						"mem": 0,
						"uptime": 0
					}
				]
			}`,
			status: http.StatusOK,
			verifyFn: func(t *testing.T, resources []Resource) {
				require.Len(t, resources, 2)
				assert.Equal(t, VMID(100), resources[0].VMID)
				assert.Equal(t, "web-server", resources[0].Name)
			},
		},
		{
			name:           "empty response",
			serverResponse: `{"data": []}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, resources []Resource) {
				assert.Empty(t, resources)
			},
		},
		{
			name:           "invalid json",
			serverResponse: `invalid json`,
			status:         http.StatusOK,
			wantErr:        "failed to unmarshal response",
		},
		{
			name:           "http error",
			serverResponse: "",
			status:         http.StatusInternalServerError,
			wantErr:        "unexpected status code: 500",
		},
		{
			name:           "partially invalid data",
			serverResponse: `{"data": [{"vmid": 100, "name": "web-server"}, "invalid"]}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, resources []Resource) {
				assert.Len(t, resources, 1)
				assert.Equal(t, VMID(100), resources[0].VMID)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api2/json/cluster/resources", r.URL.Path)
				assert.Equal(t, "vm", r.URL.Query().Get("type"))

				w.WriteHeader(tt.status)
				w.Write([]byte(tt.serverResponse))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)

			resources, err := client.ListComputeResources(context.Background())

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
				if tt.verifyFn != nil {
					tt.verifyFn(t, resources)
				}
			}
		})
	}
}

func TestListBackups(t *testing.T) {
	tests := []struct {
		name           string
		node           string
		storage        string
		serverResponse string
		status         int
		wantErr        string
		verifyFn       func(t *testing.T, backups []Backup)
	}{
		{
			name:    "success",
			node:    "pve2",
			storage: "pbs",
			serverResponse: `{
				"data": [
					{
						"content": "backup",
						"ctime": 1640995200,
						"format": "pbs-vm",
						"size": 1073741824,
						"volid": "pbs:backup/vm/100/2022-01-01T00:00:00Z",
						"vmid": 100
					}
				]
			}`,
			status: http.StatusOK,
			verifyFn: func(t *testing.T, backups []Backup) {
				assert.Len(t, backups, 1)
			},
		},
		{
			name:           "http error",
			node:           "pve2",
			storage:        "pbs",
			serverResponse: "",
			status:         http.StatusInternalServerError,
			wantErr:        "unexpected status code: 500",
		},
		{
			name:           "invalid json",
			node:           "pve2",
			storage:        "pbs",
			serverResponse: "invalid json",
			status:         http.StatusOK,
			wantErr:        "failed to unmarshal response",
		},
		{
			name:           "partially invalid data",
			node:           "pve2",
			storage:        "pbs",
			serverResponse: `{"data": [{"volid": "valid"}, "invalid"]}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, backups []Backup) {
				assert.Len(t, backups, 1)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expectedPath := "/api2/json/nodes/" + tt.node + "/storage/" + tt.storage + "/content"
				assert.Equal(t, expectedPath, r.URL.Path)
				assert.Equal(t, "backup", r.URL.Query().Get("content"))

				w.WriteHeader(tt.status)
				w.Write([]byte(tt.serverResponse))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)

			backups, err := client.ListBackups(context.Background(), tt.node, tt.storage)

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
				if tt.verifyFn != nil {
					tt.verifyFn(t, backups)
				}
			}
		})
	}
}

func TestTaskStatus(t *testing.T) {
	tests := []struct {
		name           string
		node           string
		taskID         TaskID
		serverResponse string
		status         int
		wantErr        string
		verifyFn       func(t *testing.T, status *TaskStatus)
	}{
		{
			name:           "success",
			node:           "pve2",
			taskID:         "UPID:pve2:00000001:00000002:12345678:vzdump:100:user@host:1234567890",
			serverResponse: `{"data": {"upid": "UPID:...", "status": "stopped", "exitstatus": "OK"}}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, status *TaskStatus) {
				require.NotNil(t, status)
				assert.Equal(t, "stopped", status.Status)
			},
		},
		{
			name:           "http error",
			node:           "pve2",
			taskID:         "UPID:...",
			serverResponse: "",
			status:         http.StatusNotFound,
			wantErr:        "unexpected status code: 404",
		},
		{
			name:           "invalid json",
			node:           "pve2",
			taskID:         "UPID:...",
			serverResponse: "invalid",
			status:         http.StatusOK,
			wantErr:        "failed to unmarshal response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expectedPath := "/api2/json/nodes/" + tt.node + "/tasks/" + string(tt.taskID) + "/status"
				assert.Equal(t, expectedPath, r.URL.Path)

				w.WriteHeader(tt.status)
				w.Write([]byte(tt.serverResponse))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)

			status, err := client.TaskStatus(context.Background(), tt.node, tt.taskID)

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
				if tt.verifyFn != nil {
					tt.verifyFn(t, status)
				}
			}
		})
	}
}

func TestLastStateChange(t *testing.T) {
	tests := []struct {
		name           string
		node           string
		vmid           VMID
		serverResponse string
		status         int
		wantErr        string
		wantFound      bool
		wantUnix       int64
	}{
		{
			name:   "picks most recent state change",
			node:   "pve2",
			vmid:   101,
			status: http.StatusOK,
			serverResponse: `{"data": [
				{"upid": "UPID:...", "type": "qmshutdown", "id": "101", "status": "OK", "starttime": 1700000000, "endtime": 1700000030},
				{"upid": "UPID:...", "type": "qmstop", "id": "101", "status": "OK", "starttime": 1700009000, "endtime": 1700009005},
				{"upid": "UPID:...", "type": "vzdump", "id": "101", "status": "OK", "starttime": 1700010000, "endtime": 1700010500}
			]}`,
			wantFound: true,
			wantUnix:  1700009005,
		},
		{
			name:   "counts start tasks and ignores other types",
			node:   "pve2",
			vmid:   100,
			status: http.StatusOK,
			serverResponse: `{"data": [
				{"upid": "UPID:...", "type": "vzstop", "id": "100", "status": "OK", "starttime": 1700001000, "endtime": 1700001010},
				{"upid": "UPID:...", "type": "vzstart", "id": "100", "status": "OK", "starttime": 1700002000, "endtime": 1700002005},
				{"upid": "UPID:...", "type": "vzdump", "id": "100", "status": "OK", "starttime": 1700003000, "endtime": 1700003500}
			]}`,
			wantFound: true,
			wantUnix:  1700002005,
		},
		{
			name:   "counts failed tasks",
			node:   "pve2",
			vmid:   100,
			status: http.StatusOK,
			serverResponse: `{"data": [
				{"upid": "UPID:...", "type": "qmstart", "id": "100", "status": "some error", "starttime": 1700003000, "endtime": 1700003005}
			]}`,
			wantFound: true,
			wantUnix:  1700003005,
		},
		{
			name:   "uses start time when there is no end time",
			node:   "pve2",
			vmid:   100,
			status: http.StatusOK,
			serverResponse: `{"data": [
				{"upid": "UPID:...", "type": "qmstop", "id": "100", "status": "", "starttime": 1700002000, "endtime": 0}
			]}`,
			wantFound: true,
			wantUnix:  1700002000,
		},
		{
			name:           "no matching tasks",
			node:           "pve2",
			vmid:           102,
			status:         http.StatusOK,
			serverResponse: `{"data": [{"upid": "UPID:...", "type": "vzdump", "id": "102", "status": "OK", "starttime": 1700000000, "endtime": 1700000500}]}`,
			wantFound:      false,
		},
		{
			name:           "empty response",
			node:           "pve2",
			vmid:           103,
			status:         http.StatusOK,
			serverResponse: `{"data": []}`,
			wantFound:      false,
		},
		{
			name:           "skips invalid entries",
			node:           "pve2",
			vmid:           104,
			status:         http.StatusOK,
			serverResponse: `{"data": ["invalid", {"upid": "UPID:...", "type": "qmstop", "id": "104", "status": "OK", "starttime": 1700005000, "endtime": 1700005005}]}`,
			wantFound:      true,
			wantUnix:       1700005005,
		},
		{
			name:           "http error",
			node:           "pve2",
			vmid:           100,
			status:         http.StatusInternalServerError,
			serverResponse: "",
			wantErr:        "unexpected status code: 500",
		},
		{
			name:           "invalid json",
			node:           "pve2",
			vmid:           100,
			status:         http.StatusOK,
			serverResponse: "invalid json",
			wantErr:        "failed to unmarshal response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api2/json/nodes/"+tt.node+"/tasks", r.URL.Path)
				assert.Equal(t, fmt.Sprintf("%d", tt.vmid), r.URL.Query().Get("vmid"))
				assert.Equal(t, "archive", r.URL.Query().Get("source"))

				w.WriteHeader(tt.status)
				w.Write([]byte(tt.serverResponse))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)

			changed, found, err := client.LastStateChange(context.Background(), tt.node, tt.vmid)

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantFound, found)
			if tt.wantFound {
				assert.Equal(t, tt.wantUnix, changed.Unix())
			} else {
				assert.True(t, changed.IsZero())
			}
		})
	}
}

func TestCanAuditTasks(t *testing.T) {
	tests := []struct {
		name           string
		serverResponse string
		status         int
		want           bool
		wantErr        string
	}{
		{
			name:           "granted",
			serverResponse: `{"data":{"/nodes/pve2":{"Sys.Audit":1,"VM.Audit":1}}}`,
			status:         http.StatusOK,
			want:           true,
		},
		{
			name:           "granted without propagation",
			serverResponse: `{"data":{"/nodes/pve2":{"Sys.Audit":0}}}`,
			status:         http.StatusOK,
			want:           true,
		},
		{
			name:           "not granted",
			serverResponse: `{"data":{"/nodes/pve2":{"VM.Audit":1,"VM.Backup":1}}}`,
			status:         http.StatusOK,
		},
		{
			name:           "no permissions",
			serverResponse: `{"data":{}}`,
			status:         http.StatusOK,
		},
		{
			name:    "http error",
			status:  http.StatusInternalServerError,
			wantErr: "unexpected status code: 500",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api2/json/access/permissions", r.URL.Path)
				assert.Equal(t, "/nodes/pve2", r.URL.Query().Get("path"))
				w.WriteHeader(tt.status)
				w.Write([]byte(tt.serverResponse))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)

			got, err := client.CanAuditTasks(context.Background(), "pve2")
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestNewAndOptions(t *testing.T) {
	t.Run("New with valid URL", func(t *testing.T) {
		client, err := New("https://pve.test")
		require.NoError(t, err)
		assert.Equal(t, "pve", client.Host())
	})

	t.Run("New with invalid URL", func(t *testing.T) {
		client, err := New("::invalid")
		assert.Error(t, err)
		assert.Nil(t, client)
	})

	t.Run("WithToken", func(t *testing.T) {
		token := "user@pve!token=uuid"
		// Verify it's used in request
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "PVEAPIToken="+token, r.Header.Get("Authorization"))
			w.Write([]byte(`{"data":{"version":"1.0"}}`))
		}))
		defer ts.Close()

		client, err := New(ts.URL, WithToken(token))
		require.NoError(t, err)
		_, err = client.Version()
		require.NoError(t, err)
	})

	t.Run("WithLogger", func(t *testing.T) {
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		_, err := New("https://pve.test", WithLogger(logger))
		require.NoError(t, err)
	})

	t.Run("Host", func(t *testing.T) {
		client, _ := New("https://pve2.test:8006")
		assert.Equal(t, "pve2", client.Host())
	})
}

func TestBackup(t *testing.T) {
	tests := []struct {
		name           string
		node           string
		vmid           VMID
		storage        string
		opts           []BackupOption
		expectedParams map[string]string
		serverResponse string
		status         int
		wantErr        string
		verifyFn       func(t *testing.T, taskID TaskID)
	}{
		{
			name:    "basic success",
			node:    "pve2",
			vmid:    100,
			storage: "pbs",
			expectedParams: map[string]string{
				"vmid":    "100",
				"storage": "pbs",
			},
			serverResponse: `{"data":"UPID:..."}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, taskID TaskID) {
				assert.NotEmpty(t, taskID)
			},
		},
		{
			name:    "with options",
			node:    "pve2",
			vmid:    101,
			storage: "local",
			opts: []BackupOption{
				WithMode("snapshot"),
				WithCompress("zstd"),
				WithNotificationMode("auto"),
			},
			expectedParams: map[string]string{
				"vmid":              "101",
				"storage":           "local",
				"mode":              "snapshot",
				"compress":          "zstd",
				"notification-mode": "auto",
			},
			serverResponse: `{"data":"UPID:..."}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, taskID TaskID) {
				assert.NotEmpty(t, taskID)
			},
		},
		{
			name:    "WithCompress as first option",
			node:    "pve2",
			vmid:    100,
			storage: "pbs",
			opts: []BackupOption{
				WithCompress("gzip"),
			},
			expectedParams: map[string]string{
				"vmid":     "100",
				"storage":  "pbs",
				"compress": "gzip",
			},
			serverResponse: `{"data":"UPID:..."}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, taskID TaskID) {
				assert.NotEmpty(t, taskID)
			},
		},
		{
			name:    "WithNotificationMode as first option",
			node:    "pve2",
			vmid:    100,
			storage: "pbs",
			opts: []BackupOption{
				WithNotificationMode("legacy-sendmail"),
			},
			expectedParams: map[string]string{
				"vmid":              "100",
				"storage":           "pbs",
				"notification-mode": "legacy-sendmail",
			},
			serverResponse: `{"data":"UPID:..."}`,
			status:         http.StatusOK,
			verifyFn: func(t *testing.T, taskID TaskID) {
				assert.NotEmpty(t, taskID)
			},
		},
		{
			name:           "http error",
			node:           "pve2",
			vmid:           100,
			storage:        "pbs",
			serverResponse: "",
			status:         http.StatusInternalServerError,
			wantErr:        "unexpected status code: 500",
		},
		{
			name:           "invalid json",
			node:           "pve2",
			vmid:           100,
			storage:        "pbs",
			serverResponse: "invalid",
			status:         http.StatusOK,
			wantErr:        "failed to unmarshal response",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/api2/json/nodes/"+tt.node+"/vzdump", r.URL.Path)
				assert.Equal(t, http.MethodPost, r.Method)

				for k, v := range tt.expectedParams {
					assert.Equal(t, v, r.URL.Query().Get(k), "Parameter %s", k)
				}

				w.WriteHeader(tt.status)
				w.Write([]byte(tt.serverResponse))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)

			taskID, err := client.Backup(context.Background(), tt.node, tt.vmid, tt.storage, tt.opts...)

			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				require.NoError(t, err)
				if tt.verifyFn != nil {
					tt.verifyFn(t, taskID)
				}
			}
		})
	}
}

func TestStatusErrorIncludesDetail(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    string
		notWant string
	}{
		{
			name: "body detail is surfaced",
			body: "storage 'pbs' is not online",
			want: "storage 'pbs' is not online",
		},
		{
			name:    "empty proxmox envelope is omitted",
			body:    `{"data":null}`,
			notWant: `{"data":null}`,
		},
		{
			name: "long body is truncated",
			body: strings.Repeat("x", maxErrorBodyBytes*2),
			want: strings.Repeat("x", maxErrorBodyBytes),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				w.Write([]byte(tt.body))
			}))
			defer ts.Close()

			client, err := New(ts.URL)
			require.NoError(t, err)

			_, err = client.ListBackups(context.Background(), "pve2", "pbs")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "unexpected status code: 500")
			if tt.want != "" {
				assert.Contains(t, err.Error(), tt.want)
			}
			if tt.notWant != "" {
				assert.NotContains(t, err.Error(), tt.notWant)
			}
			assert.Less(t, len(err.Error()), maxErrorBodyBytes*2)
		})
	}
}
