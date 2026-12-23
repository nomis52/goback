package pbsclient

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTaskLog(t *testing.T) {
	// PBS escapes the "-" in a datastore name, so real task IDs contain a backslash.
	const taskID = TaskID(`UPID:pbs:00000562:000005DC:00000034:6B2B5093:garbage_collection:b2\x2doffsite:goback@pbs!maintenance:`)

	tests := []struct {
		name    string
		status  int
		body    string
		want    []TaskLogLine
		wantErr string
	}{
		{
			name:   "success",
			status: http.StatusOK,
			body:   `{"data":[{"n":90,"t":"first"},{"n":91,"t":"second"}],"total":91}`,
			want:   []TaskLogLine{{Number: 90, Text: "first"}, {Number: 91, Text: "second"}},
		},
		{
			name:    "permission denied",
			status:  http.StatusForbidden,
			wantErr: "unexpected status code: 403 (Forbidden)",
		},
		{
			name:    "invalid JSON",
			status:  http.StatusOK,
			body:    `{`,
			wantErr: "failed to unmarshal response: unexpected end of JSON input",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api2/json/nodes/localhost/tasks/"+string(taskID)+"/log", r.URL.Path)
				assert.Equal(t, "90", r.URL.Query().Get("start"))
				assert.Equal(t, "50", r.URL.Query().Get("limit"))
				assert.Equal(t, "PBSAPIToken=user@pbs!token:secret", r.Header.Get("Authorization"))
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			}))
			defer ts.Close()

			client, err := New(ts.URL, WithLogger(slog.New(slog.DiscardHandler)), WithToken("user@pbs!token:secret"))
			require.NoError(t, err)

			lines, err := client.TaskLog(t.Context(), taskID, 90, 50)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Equal(t, tt.wantErr, err.Error())
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, lines)
		})
	}
}

func TestTaskLogLineMessage(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "timestamp removed", text: "2026-12-23T12:47:17+08:00: marked 91% (133 of 146 index files)", want: "marked 91% (133 of 146 index files)"},
		{name: "other colons kept", text: "2026-12-22T12:16:03+08:00: Removed chunks: 16862", want: "Removed chunks: 16862"},
		{name: "no timestamp", text: "Removed chunks: 16862", want: "Removed chunks: 16862"},
		{name: "no colon", text: "TASK OK", want: "TASK OK"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, TaskLogLine{Text: tt.text}.Message())
		})
	}
}
