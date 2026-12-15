package openai

import (
	"context"
	"net/http"

	"github.com/5yu4n/gptweb2api/internal/chatgpt"
)

func (h Handler) chatGPTProjects(w http.ResponseWriter, r *http.Request) {
	provider := h.ProjectProvider
	if provider == nil {
		provider, _ = h.Backend.(interface {
			Projects(context.Context) ([]chatgpt.Project, error)
		})
	}
	if provider == nil {
		writeError(w, http.StatusNotImplemented, "project_catalog_unavailable", "the configured backend does not expose ChatGPT projects")
		return
	}
	projects, err := provider.Projects(r.Context())
	if err != nil {
		h.backendError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, projects)
}
