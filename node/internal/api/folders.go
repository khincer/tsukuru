package api

import (
	"errors"
	"net/http"
	"path/filepath"
	"time"

	"tsukuru/node/internal/folders"
	"tsukuru/node/internal/projects"
)

// The browse routes share one Gate: 4 reads at once, 5 s each (see the slice 3 security review).
const (
	fsSlots   = 4
	fsTimeout = 5 * time.Second
)

// Fixed answers of the browse routes: none ever carries the requested path.
const (
	msgBadFolder  = "path must be an absolute folder path"
	msgNoFolder   = "no such folder"
	msgFolderBusy = "folder listing is busy or slow, try again"
)

type dirEntry struct {
	Name      string  `json:"name"`
	Path      string  `json:"path"`
	Git       bool    `json:"git"`
	ProjectID *string `json:"project_id"`
}

type dirsResponse struct {
	Path      *string    `json:"path"`
	Parent    *string    `json:"parent"`
	Entries   []dirEntry `json:"entries"`
	Truncated bool       `json:"truncated"`
}

// dirs lists the subfolders of ?path=, or the roots (home and the local drives) without it.
// Folders only; the path is never logged (logReq records r.URL.Path, not the query) or echoed.
func (h *handlers) dirs(w http.ResponseWriter, r *http.Request) {
	q, given := r.URL.Query()["path"]
	var dir string
	if given {
		var err error
		if len(q) != 1 {
			err = projects.ErrNotAbsolute
		} else {
			dir, err = projects.Clean(q[0])
		}
		if err != nil {
			writeErr(w, 400, "bad_request", msgBadFolder)
			return
		}
	}
	ps, err := h.st.Projects(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var (
		es        []folders.Entry
		truncated bool
		lerr      error
	)
	err = h.fsg.Run(r.Context(), func() {
		switch {
		case !given:
			es = folders.Roots()
		case folders.Remote(dir):
			lerr = folders.ErrNotFolder
		default:
			es, truncated, lerr = folders.List(dir)
		}
	})
	if err != nil {
		writeErr(w, 503, "folder_busy", msgFolderBusy)
		return
	}
	if errors.Is(lerr, folders.ErrNotFolder) {
		writeErr(w, 404, "unknown_folder", msgNoFolder)
		return
	}
	byKey := map[string]string{}
	for _, p := range ps {
		byKey[p.Key] = p.ID
	}
	out := dirsResponse{Entries: make([]dirEntry, len(es)), Truncated: truncated}
	for i, e := range es {
		out.Entries[i] = dirEntry{Name: e.Name, Path: e.Path, Git: e.Git}
		if id, ok := byKey[projects.Key(e.Path)]; ok {
			out.Entries[i].ProjectID = &id
		}
	}
	if given {
		out.Path = &dir
		if up := filepath.Dir(dir); up != dir {
			out.Parent = &up
		}
	}
	writeJSON(w, 200, out)
}
