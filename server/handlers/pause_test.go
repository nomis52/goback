package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/nomis52/goback/server/runner"
)

func TestPauseHandler(t *testing.T) {
	pauser := &fakePauser{now: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)}
	w := httptest.NewRecorder()

	NewPauseHandler(pauser).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/pause", nil))

	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"paused_until":"2026-01-03T03:04:05Z"}`, w.Body.String())
}

func TestResumeHandler(t *testing.T) {
	pauser := &fakePauser{}
	w := httptest.NewRecorder()

	NewResumeHandler(pauser).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/resume", nil))

	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.True(t, pauser.resumed)
}

func TestRunHandler_Paused(t *testing.T) {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/run", strings.NewReader(`{"workflows":["demo"]}`))

	NewRunHandler(pausedRunner{}).ServeHTTP(w, req)

	assert.Equal(t, http.StatusConflict, w.Code)
	assert.JSONEq(t, `{"error":"workflows are paused until later"}`, w.Body.String())
}

type fakePauser struct {
	now     time.Time
	resumed bool
}

func (f *fakePauser) Pause(d time.Duration) time.Time {
	return f.now.Add(d)
}

func (f *fakePauser) Resume() {
	f.resumed = true
}

type pausedRunner struct{}

func (pausedRunner) Run([]string) error {
	return fmt.Errorf("%w until later", runner.ErrPaused)
}
