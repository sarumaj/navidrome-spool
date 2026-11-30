// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

type change struct {
	Snapshot       store.Snapshot
	Added, Removed []provider.Track
	First          bool
}

// changes compares each snapshot with the one before it (they come newest first).
func changes(snaps []store.Snapshot) []change {
	out := make([]change, len(snaps))
	for i, snap := range snaps {
		out[i].Snapshot = snap
		if i == len(snaps)-1 {
			out[i].First = true
			continue
		}
		before := map[string]bool{}
		for _, t := range snaps[i+1].Tracks {
			before[t.ID] = true
		}
		now := map[string]bool{}
		for _, t := range snap.Tracks {
			now[t.ID] = true
			if !before[t.ID] {
				out[i].Added = append(out[i].Added, t)
			}
		}
		for _, t := range snaps[i+1].Tracks {
			if !now[t.ID] {
				out[i].Removed = append(out[i].Removed, t)
			}
		}
	}
	return out
}

// history shows a list's versions as spool read them, with what changed each time.
func (s *Server) history(w http.ResponseWriter, r *http.Request) {
	person := personOf(r)
	name, list := r.PathValue("provider"), r.PathValue("list")
	snaps, err := s.Store.Snapshots(r.Context(), person.Name, name, list)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The history could not be read.")
		return
	}
	if len(snaps) == 0 {
		s.fail(w, r, http.StatusNotFound, "No history of this list yet: it is kept from its first sync on.")
		return
	}
	display := name
	if p, ok := s.Providers[name]; ok {
		display = p.Display()
	}
	s.page(w, r, http.StatusOK, "history.html", snaps[0].Name+" · history", "library", map[string]any{
		"Provider": name, "Display": display, "List": list, "Name": snaps[0].Name, "Changes": changes(snaps)})
}

func (s *Server) snapshot(w http.ResponseWriter, r *http.Request) (store.Snapshot, bool) {
	person := personOf(r)
	id, err := strconv.ParseInt(strings.TrimSuffix(r.PathValue("id"), ".json"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "No such version.")
		return store.Snapshot{}, false
	}
	snaps, err := s.Store.Snapshots(r.Context(), person.Name, r.PathValue("provider"), r.PathValue("list"))
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The history could not be read.")
		return store.Snapshot{}, false
	}
	for _, snap := range snaps {
		if snap.ID == id {
			return snap, true
		}
	}
	s.fail(w, r, http.StatusNotFound, "No such version.")
	return store.Snapshot{}, false
}

// exportSnapshot hands out a version as JSON.
func (s *Server) exportSnapshot(w http.ResponseWriter, r *http.Request) {
	snap, ok := s.snapshot(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment",
		map[string]string{"filename": snap.Name + " " + snap.Taken.Format("2006-01-02") + ".json"}))
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"name": snap.Name, "provider": snap.Provider, "list": snap.List,
		"version": snap.Version, "taken": snap.Taken, "tracks": snap.Tracks})
}

// restoreSnapshot makes a version a playlist of its own (an upload, which no sync changes):
// "<name> (<date>)" in Navidrome, its missing songs fetched.
func (s *Server) restoreSnapshot(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	if !s.agreed(w, r) {
		return
	}
	snap, ok := s.snapshot(w, r)
	if !ok {
		return
	}
	person := personOf(r)
	name := snap.Name + " (" + snap.Taken.Format("2 Jan 2006") + ")"
	id, err := s.Store.SaveUpload(r.Context(), store.Upload{Person: person.Name, Name: name, Tracks: snap.Tracks})
	if err == nil {
		err = s.Store.AddPick(r.Context(), person.Name, "files", strconv.FormatInt(id, 10), name)
	}
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The version could not be restored.")
		return
	}
	s.Engine.RequestSync(person.Name)
	s.back(w, r, "/", "restored")
}
