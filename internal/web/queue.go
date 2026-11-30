// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// setPicks makes the person's picked lists at a provider those ticked in the form.
func (s *Server) setPicks(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	person := personOf(r)
	name := r.PathValue("provider")
	p, ok := s.Providers[name]
	if !ok {
		s.fail(w, r, http.StatusNotFound, "No such provider.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	conn, err := s.conn(r.Context(), person.Name, name)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "You are not connected to "+p.Display()+".")
		return
	}
	// Only lists the provider names for this person, with the provider's names for them.
	lists, err := p.Playlists(r.Context(), conn)
	if err != nil {
		s.signInLost(r.Context(), person.Name, name, err)
		s.fail(w, r, http.StatusBadGateway, "The playlists could not be read: "+err.Error())
		return
	}
	known := map[string]string{store.Favourites: "Favourites"}
	for _, l := range lists {
		if l.Readable {
			known[l.ID] = l.Name
		}
	}
	picked := map[string]string{}
	for _, id := range r.PostForm["list"] {
		if n, ok := known[id]; ok {
			picked[id] = n
		}
	}
	if err := s.Store.SetPicks(r.Context(), person.Name, name, picked); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The picks could not be saved.")
		return
	}
	s.Engine.RequestSync(person.Name)
	http.Redirect(w, r, s.Config.PublicURL+"/", http.StatusSeeOther)
}

func (s *Server) syncNow(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	s.Engine.RequestSync(personOf(r).Name)
	http.Redirect(w, r, s.Config.PublicURL+"/queue", http.StatusSeeOther)
}

// queue shows the person's songs that are not done (an admin: everyone's).
func (s *Server) queue(w http.ResponseWriter, r *http.Request) {
	person := personOf(r)
	who := person.Name
	if person.Admin && r.URL.Query().Get("all") == "1" {
		who = ""
	}
	songs, err := s.Store.SongsOf(r.Context(), who, []string{store.Review, store.Waiting, store.Failed, store.Skipped}, 500)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The queue could not be read.")
		return
	}
	recent, _ := s.Store.SongsOf(r.Context(), who, []string{store.Done}, 30)
	order := map[string]int{store.Review: 0, store.Failed: 1, store.Waiting: 2, store.Skipped: 3}
	sort.SliceStable(songs, func(i, j int) bool { return order[songs[i].State] < order[songs[j].State] })
	counts, _ := s.Store.Counts(r.Context(), who)
	s.render(w, "queue.html", map[string]any{"Person": person.Name, "Admin": person.Admin, "All": who == "",
		"Songs": songs, "Recent": recent, "Counts": counts, "ProxyUp": s.Engine.ProxyUp.Load()})
}

// pickable says whether a pasted address is one the sources fetch: YouTube's.
func pickable(address string) bool {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" {
		return false
	}
	switch strings.ToLower(u.Host) {
	case "www.youtube.com", "youtube.com", "m.youtube.com", "music.youtube.com", "youtu.be", "www.jiosaavn.com", "jiosaavn.com":
		return true
	}
	return false
}

// songAction is pick (a candidate or a pasted address), skip or retry, on a song the person's
// lists want.
func (s *Server) songAction(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	person := personOf(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "No such song.")
		return
	}
	if wants, err := s.Store.Wants(r.Context(), person.Name, id); err != nil || (!wants && !person.Admin) {
		s.fail(w, r, http.StatusNotFound, "No such song in your lists.")
		return
	}
	song, err := s.Store.Song(r.Context(), id)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "No such song.")
		return
	}
	switch r.PathValue("action") {
	case "pick":
		address := strings.TrimSpace(r.PostFormValue("url"))
		if i, err := strconv.Atoi(r.PostFormValue("candidate")); err == nil && address == "" && i >= 0 && i < len(song.Candidates) {
			address = song.Candidates[i].URL
		}
		if !pickable(address) {
			s.fail(w, r, http.StatusBadRequest, "Paste a YouTube or YouTube Music address.")
			return
		}
		song.SourceURL, song.State, song.Attempts, song.LastError, song.NextTry = address, store.Waiting, 0, "", time.Unix(0, 0)
		err = s.Store.UpdateSong(r.Context(), song)
	case "skip":
		song.State = store.Skipped
		err = s.Store.UpdateSong(r.Context(), song)
	case "retry":
		song.SourceURL = ""
		err = s.Store.UpdateSong(r.Context(), song)
		if err == nil {
			err = s.Store.Retry(r.Context(), id)
		}
	default:
		s.fail(w, r, http.StatusNotFound, "No such action.")
		return
	}
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "The song could not be changed: "+err.Error())
		return
	}
	s.Engine.Wake()
	http.Redirect(w, r, s.Config.PublicURL+"/queue", http.StatusSeeOther)
}

// metrics is Prometheus's text format: the queue, connections needing a sign-in, the proxy,
// the last sync per person.
func (s *Server) metrics(w http.ResponseWriter, r *http.Request) {
	counts, err := s.Store.Counts(r.Context(), "")
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	var b strings.Builder
	b.WriteString("# HELP spool_songs Songs some list wants, by state.\n# TYPE spool_songs gauge\n")
	for _, st := range []string{store.Waiting, store.Review, store.Done, store.Failed, store.Skipped} {
		fmt.Fprintf(&b, "spool_songs{state=%q} %d\n", st, counts[st])
	}
	b.WriteString("# HELP spool_connection_needs_sign_in Whether a person's provider connection needs a new sign-in.\n# TYPE spool_connection_needs_sign_in gauge\n")
	b.WriteString("# HELP spool_last_sync_timestamp_seconds When a person's lists were last read.\n# TYPE spool_last_sync_timestamp_seconds gauge\n")
	for _, p := range s.Config.People {
		for name := range s.Providers {
			if c, err := s.Store.GetConnection(r.Context(), p.Name, name); err == nil {
				v := 0
				if c.Status == store.StatusNeedsSignIn {
					v = 1
				}
				fmt.Fprintf(&b, "spool_connection_needs_sign_in{person=%q,provider=%q} %d\n", p.Name, name, v)
			}
		}
		if t := s.Engine.LastSync(p.Name); !t.IsZero() {
			fmt.Fprintf(&b, "spool_last_sync_timestamp_seconds{person=%q} %d\n", p.Name, t.Unix())
		}
	}
	up := 0
	if s.Engine.ProxyUp.Load() {
		up = 1
	}
	fmt.Fprintf(&b, "# HELP spool_proxy_up Whether the sources' proxy answered at the last try.\n# TYPE spool_proxy_up gauge\nspool_proxy_up %d\n", up)
	_, _ = w.Write([]byte(b.String()))
}
