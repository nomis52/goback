package handlers

import "net/http"

// ResumeHandler handles requests to end a pause early.
type ResumeHandler struct {
	pauser Pauser
}

// NewResumeHandler creates a new ResumeHandler.
func NewResumeHandler(p Pauser) *ResumeHandler {
	return &ResumeHandler{
		pauser: p,
	}
}

// ServeHTTP implements http.Handler.
func (h *ResumeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.pauser.Resume()
	w.WriteHeader(http.StatusNoContent)
}
