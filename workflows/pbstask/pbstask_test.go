package pbstask

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nomis52/goback/activity"
	"github.com/nomis52/goback/clients/pbsclient"
	"github.com/nomis52/goback/workflow"
)

const (
	testTaskID         = pbsclient.TaskID("UPID:pbs:1:2:3:4:garbage_collection:tank:goback@pbs!token:")
	testUpdateInterval = time.Millisecond
	testTimeout        = 5 * time.Second
	logTimestamp       = "2026-12-23T12:47:17+08:00: "
)

func TestGCProgress(t *testing.T) {
	tests := []struct {
		text   string
		want   string
		wantOK bool
	}{
		{text: "Start GC phase1 (mark used chunks)", want: "phase 1/2, marking", wantOK: true},
		{text: "marked 91% (133 of 146 index files)", want: "phase 1/2, marked 91% (133 of 146)", wantOK: true},
		{text: "Start GC phase2 (sweep unused chunks)", want: "phase 2/2, sweeping", wantOK: true},
		{text: "Start GC phase2 (sweep unused chunk markers)", want: "phase 2/2, sweeping", wantOK: true},
		{text: "processed 85% (402374 chunks)", want: "phase 2/2, processed 85% (402374 chunks)", wantOK: true},
		{text: "processed 140099 total chunks", want: "phase 2/2, processed 140099 total chunks", wantOK: true},
		{text: "starting garbage collection on store tank"},
		{text: "Removed chunks: 16862"},
		{text: "TASK OK"},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, ok := GCProgress(tt.text)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestSyncProgress(t *testing.T) {
	tests := []struct {
		text   string
		want   string
		wantOK bool
	}{
		{text: "[ct/105]: group sync done: percentage done: 4.17% (1/24 groups)", want: "synced 4% (1 of 24 groups)", wantOK: true},
		{text: "[host/pve2]: group sync done: percentage done: 83.33% (20/24 groups)", want: "synced 83% (20 of 24 groups)", wantOK: true},
		{text: "[vm/102]: group sync done: percentage done: 100.00% (24/24 groups)", want: "synced 100% (24 of 24 groups)", wantOK: true},
		{text: "[host/pve2]: group sync done: percentage done: 100.00% (1/1 snapshots)", want: "synced 100% (1 of 1 snapshots)", wantOK: true},
		{text: "[ct/110]: group sync done: percentage done: 0.00% (0/24 groups)"},
		{text: "[ct/105]: snapshot 1/1 within ct/105 is done, 0/24 groups done"},
		{text: "Found 24 groups to sync (out of 25 total)"},
		{text: "TASK OK"},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, ok := SyncProgress(tt.text)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestVerifyProgress(t *testing.T) {
	tests := []struct {
		text   string
		want   string
		wantOK bool
	}{
		{text: "percentage done: 0.09% (0/25 groups, 1/44 snapshots in group #1)", want: "verified 0% (0 of 25 groups)", wantOK: true},
		{text: "percentage done: 92.00% (23/25 groups)", want: "verified 92% (23 of 25 groups)", wantOK: true},
		{text: "percentage done: 100.00% (25/25 groups)", want: "verified 100% (25 of 25 groups)", wantOK: true},
		{text: "SKIPPED: verify tank:ct/125/2026-12-18T05:49:00Z (recently verified)"},
		{text: "verify group tank:host/pve2 (58 snapshots)"},
		{text: "  verified 269.33/719.15 MiB in 120.53 seconds, speed 2.23/5.97 MiB/s (0 errors)"},
		{text: "TASK OK"},
	}

	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			got, ok := VerifyProgress(tt.text)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestProgressUpdate(t *testing.T) {
	began := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	// Each step appends to the log (or breaks it) and then calls Update.
	type step struct {
		after   time.Duration
		append  []string
		failing bool
		want    string
	}

	tests := []struct {
		name  string
		steps []step
	}{
		{
			name: "follows both phases",
			steps: []step{
				{append: []string{"starting garbage collection on store tank"}, want: ""},
				{after: 30 * time.Second, append: []string{"Start GC phase1 (mark used chunks)", "marked 1% (1 of 100 index files)", "marked 2% (2 of 100 index files)"}, want: "phase 1/2, marked 2% (2 of 100)"},
				{after: 60 * time.Second, append: []string{"marked 100% (100 of 100 index files)", "Start GC phase2 (sweep unused chunks)"}, want: "phase 2/2, sweeping"},
				{after: 90 * time.Second, append: []string{"processed 1% (10 chunks)", "Removed chunks: 1"}, want: "phase 2/2, processed 1% (10 chunks)"},
			},
		},
		{
			name: "points out stalled progress until it moves again",
			steps: []step{
				{append: []string{"marked 91% (133 of 146 index files)"}, want: "phase 1/2, marked 91% (133 of 146)"},
				{after: time.Minute, want: "phase 1/2, marked 91% (133 of 146)"},
				{after: 15 * time.Minute, want: "phase 1/2, marked 91% (133 of 146), unchanged for 15m0s"},
				{after: 16 * time.Minute, append: []string{"marked 92% (135 of 146 index files)"}, want: "phase 1/2, marked 92% (135 of 146)"},
			},
		},
		{
			name: "keeps the last progress while the log can't be read",
			steps: []step{
				{failing: true, want: ""},
				{append: []string{"marked 5% (5 of 100 index files)"}, want: "phase 1/2, marked 5% (5 of 100)"},
				{after: 30 * time.Second, failing: true, want: "phase 1/2, marked 5% (5 of 100)"},
				{after: 60 * time.Second, append: []string{"marked 6% (6 of 100 index files)"}, want: "phase 1/2, marked 6% (6 of 100)"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pbs := newFakePBS(t)
			progress := NewProgress(pbs.client(t), slog.New(slog.DiscardHandler), testTaskID, GCProgress)

			for _, s := range tt.steps {
				pbs.setLog(s.failing, s.append...)
				assert.Equal(t, s.want, progress.Update(t.Context(), began.Add(s.after)))
			}
		})
	}
}

func TestRunShowsProgress(t *testing.T) {
	tests := []struct {
		name    string
		failing bool
		opts    []Option
		want    string
	}{
		{
			name: "with progress",
			opts: []Option{WithProgress(GCProgress)},
			want: "phase 1/2, marked 91% (133 of 146)",
		},
		{
			name:    "unreadable log falls back to the elapsed time",
			failing: true,
			opts:    []Option{WithProgress(GCProgress)},
			want:    "GC running for 0s",
		},
		{
			name: "without progress",
			want: "GC running for 0s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pbs := newFakePBS(t)
			pbs.setLog(tt.failing, "marked 91% (133 of 146 index files)")

			// The task finishes once the status line shows what the test waits for.
			seen := &messageWaiter{want: tt.want, found: make(chan struct{})}
			pbs.finished = seen.found

			ctx, cancel := context.WithTimeout(t.Context(), testTimeout)
			defer cancel()

			statusLine := activity.NewStatusLine(workflow.ActivityID{}, slog.New(seen), nil)
			status, _, err := Run(ctx, pbs.client(t), statusLine, slog.New(slog.DiscardHandler), "GC", testTimeout,
				func(context.Context) (pbsclient.TaskID, error) { return testTaskID, nil },
				append(tt.opts, WithUpdateInterval(testUpdateInterval))...)

			require.NoError(t, err)
			assert.Equal(t, "OK", status.ExitStatus)
		})
	}
}

// fakePBS serves the status and log of one task. The status request blocks until
// finished is closed.
type fakePBS struct {
	server   *httptest.Server
	finished chan struct{}

	mu      sync.Mutex
	failing bool
	log     []pbsclient.TaskLogLine
}

func newFakePBS(t *testing.T) *fakePBS {
	f := &fakePBS{}
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

func (f *fakePBS) client(t *testing.T) *pbsclient.Client {
	client, err := pbsclient.New(f.server.URL, pbsclient.WithLogger(slog.New(slog.DiscardHandler)))
	require.NoError(t, err)
	return client
}

func (f *fakePBS) setLog(failing bool, lines ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failing = failing
	for _, line := range lines {
		f.log = append(f.log, pbsclient.TaskLogLine{Number: len(f.log) + 1, Text: logTimestamp + line})
	}
}

func (f *fakePBS) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasSuffix(r.URL.Path, "/status") {
		select {
		case <-f.finished:
		case <-r.Context().Done():
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]string{"status": "stopped", "exitstatus": "OK"}})
		return
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failing {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	// Like PBS, start counts from 1 and 0 means the same as 1.
	start, _ := strconv.Atoi(r.URL.Query().Get("start"))
	_ = json.NewEncoder(w).Encode(map[string]any{"data": f.log[min(max(start-1, 0), len(f.log)):]})
}

// messageWaiter is a slog.Handler that closes found when want is logged.
type messageWaiter struct {
	want  string
	found chan struct{}
	once  sync.Once
}

func (m *messageWaiter) Enabled(context.Context, slog.Level) bool { return true }
func (m *messageWaiter) WithAttrs([]slog.Attr) slog.Handler       { return m }
func (m *messageWaiter) WithGroup(string) slog.Handler            { return m }
func (m *messageWaiter) Handle(_ context.Context, r slog.Record) error {
	if r.Message == m.want {
		m.once.Do(func() { close(m.found) })
	}
	return nil
}
