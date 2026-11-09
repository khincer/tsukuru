package api

import (
	"cmp"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// suggestion is one folder agents already worked in that is not yet a project.
type suggestion struct {
	Path     string         `json:"path"`
	Name     string         `json:"name"`
	Sessions map[string]int `json:"sessions"`
	Git      bool           `json:"git"`
}

// suggestions lifts the folder of every listed session to its repository root, groups the
// sessions by that folder's key and drops registered folders and folders that are gone. A
// session folder that is relative, UNC, a device path or on a network drive is never read.
func (h *handlers) suggestions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ps, err := h.st.Projects(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ss, err := h.listSessions(ctx)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	added := map[string]bool{}
	for _, p := range ps {
		added[p.Key] = true
	}
	type dir struct {
		path   string
		counts map[string]int
	}
	byDir := map[string]*dir{} // keyed by the session folder's key: each folder is lifted once
	var order []string
	for _, s := range ss {
		d, err := projects.Clean(s.Directory)
		if err != nil {
			continue
		}
		k := projects.Key(d)
		if byDir[k] == nil {
			byDir[k] = &dir{d, map[string]int{}}
			order = append(order, k)
		}
		byDir[k].counts[s.Provider]++
	}
	var out []suggestion
	err = h.fsg.Run(ctx, func() {
		at := map[string]int{}
		for _, k := range order {
			d := byDir[k]
			if folders.Remote(d.path) {
				continue
			}
			root, git := folders.GitRoot(d.path)
			rk := projects.Key(root)
			if added[rk] {
				continue
			}
			i, seen := at[rk]
			if !seen {
				if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
					continue
				}
				i = len(out)
				at[rk] = i
				out = append(out, suggestion{Path: root, Name: projects.DefaultName(root), Sessions: map[string]int{}, Git: git})
			}
			for p, n := range d.counts {
				out[i].Sessions[p] += n
			}
		}
	})
	if err != nil {
		writeErr(w, 503, "folder_busy", msgFolderBusy)
		return
	}
	total := func(s suggestion) (n int) {
		for _, c := range s.Sessions {
			n += c
		}
		return n
	}
	slices.SortFunc(out, func(a, b suggestion) int {
		return cmp.Or(cmp.Compare(total(b), total(a)), strings.Compare(projects.Key(a.Path), projects.Key(b.Path)))
	})
	if out == nil {
		out = []suggestion{}
	}
	writeJSON(w, 200, struct {
		Suggestions []suggestion `json:"suggestions"`
	}{out})
}
