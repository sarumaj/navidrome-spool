// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"encoding/json"
	"net/http"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// agreed says whether the person confirmed they may keep the music; a page refuses without it.
func (s *Server) agreed(w http.ResponseWriter, r *http.Request) bool {
	ok, err := s.Store.Agreed(r.Context(), personOf(r).Name)
	if err != nil || !ok {
		s.fail(w, r, http.StatusForbidden, "First confirm, on the library page, that you may keep copies of this music.")
		return false
	}
	return true
}

// agree records the person's confirmation: both boxes must be ticked.
func (s *Server) agree(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	if r.PostFormValue("rights") == "" || r.PostFormValue("sources") == "" {
		s.fail(w, r, http.StatusBadRequest, "Tick both boxes to confirm.")
		return
	}
	person := personOf(r)
	if err := s.Store.Agree(r.Context(), person.Name); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The confirmation could not be saved.")
		return
	}
	if err := s.Store.Release(r.Context(), person.Name); err != nil {
		s.Log.Warn("release", "person", person.Name, "error", err)
	}
	s.Log.Info("agreed", "person", person.Name, "version", store.AgreementVersion)
	s.Engine.Wake()
	s.Engine.RequestSync(person.Name)
	s.back(w, r, "/", "agreed")
}

type liveList struct {
	Done, Waiting, Review, Failed, Wanted int
}

// status is what the pages show that changes, for their script to update every few seconds.
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	person := personOf(r)
	st := s.stats(r, person.Name)
	lists := map[string]liveList{}
	counts, _ := s.Store.ListCounts(r.Context(), person.Name)
	for key, n := range counts {
		l := liveList{Done: n[store.Done], Waiting: n[store.Waiting], Review: n[store.Review], Failed: n[store.Failed]}
		l.Wanted = l.Done + l.Waiting + l.Review + l.Failed + n[store.Skipped]
		lists[key] = l
	}
	all, _ := s.Store.Counts(r.Context(), person.Name)
	overall := liveList{Done: all[store.Done], Waiting: all[store.Waiting], Review: all[store.Review], Failed: all[store.Failed]}
	overall.Wanted = overall.Done + overall.Waiting + overall.Review + overall.Failed + all[store.Skipped]
	body := map[string]any{
		"stats": st, "lists": lists, "overall": overall, "proxyUp": s.Engine.ProxyUp.Load(), "activity": s.activity(r),
		"eta": duration(time.Duration(st.InLine) * s.Engine.Pace()),
		// Changes when the queue page would show other songs: it reloads then.
		"queueKey": st.key(),
	}
	if c := s.fetching(r); c != nil {
		body["fetching"] = map[string]any{"title": c.Song.Track.Title, "artists": c.Song.Track.Artists, "album": c.Song.Track.Album,
			"step": c.Step, "percent": int(c.Percent), "started": ago(c.Started)}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(body)
}
