package handlers

import (
	"net/http"
	"time"
)

// pauseDuration is how long POST /pause stops workflows from starting.
const pauseDuration = 24 * time.Hour

// PauseResponse is the JSON response for POST /pause.
type PauseResponse struct {
	PausedUntil time.Time `json:"paused_until"`
}

// PauseHandler handles requests to pause all workflows.
type PauseHandler struct {
	pauser Pauser
}

// NewPauseHandler creates a new PauseHandler.
func NewPauseHandler(p Pauser) *PauseHandler {
	return &PauseHandler{
		pauser: p,
	}
}

// ServeHTTP implements http.Handler.
func (h *PauseHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, PauseResponse{
		PausedUntil: h.pauser.Pause(pauseDuration),
	})
}
