package handlers

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/go-chi/chi/v5"

	"strong-fish-api/internal/aidownload"
)

// AIDownloadHandler serves the files the AI assistant generated (a member's
// fitness/health export, or a training session, as PDF/PNG). It is deliberately
// public — no Auth middleware — because a markdown link clicked from the chat
// carries no Authorization header. The guard is the capability in the path:
// `{userID}-ttl-{random}`, where the 128-bit random is unguessable and the whole
// thing expires on a TTL. This mirrors the calendar-feed token already in this
// API, where a secret in the path stands in for a session.
type AIDownloadHandler struct {
	store *aidownload.Store
}

func NewAIDownloadHandler(store *aidownload.Store) *AIDownloadHandler {
	return &AIDownloadHandler{store: store}
}

// Download streams one generated file by its capability id, as an attachment. A
// missing, expired or malformed id is a flat 404 — an attacker learns nothing
// about which ids exist (expiry excepted, which is a 410 so the chat can show
// the link as lapsed rather than never-existed).
func (h *AIDownloadHandler) Download(w http.ResponseWriter, r *http.Request) {
	if h.store == nil {
		http.NotFound(w, r)
		return
	}

	f, err := h.store.Open(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		if errors.Is(err, aidownload.ErrExpired) {
			writeError(w, http.StatusGone, "This download link has expired", CodeNotFound)
			return
		}
		http.NotFound(w, r)
		return
	}

	filename := f.Name
	w.Header().Set("Content-Type", f.ContentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Private and uncacheable: the link is a capability, not a public asset.
	w.Header().Set("Cache-Control", "private, no-store")

	// Read from the S3 bucket (SF_AI_DOWNLOAD_STORAGE=s3): the bytes are in hand.
	if f.Path == "" {
		http.ServeContent(w, r, filename, f.Modified, bytes.NewReader(f.Data))
		return
	}

	file, err := os.Open(f.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	if info, statErr := file.Stat(); statErr == nil {
		http.ServeContent(w, r, filename, info.ModTime(), file)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}
