// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/engine"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// card is a list on the library page: a playlist, or a provider's favourites.
type card struct {
	ID, Name, Owner, Image, Why, Link, History string
	Remove                                     string         // an upload's id, for its Remove button
	Files                                      []store.Upload // the favourites' files: no Keep switch, a Remove each
	Total                                      int
	Readable, Kept, Favourites                 bool
	Done, Waiting, Review, Failed, Wanted      int
	Synced                                     time.Time
	LastError                                  string
}

type providerView struct {
	Name, Display string
	Kind          string // oauth, form or builtin
	Connected     bool
	NeedsSignIn   bool
	Account       string
	Cards         []card
	Uploads       []store.Upload
	Error         string
}

type stats struct {
	Done, InLine, Later, Review, Failed int
}

// key changes when the queue page would show other songs: its script reloads it then.
func (st stats) key() string {
	return fmt.Sprintf("%d-%d-%d-%d-%d", st.Done, st.InLine, st.Later, st.Review, st.Failed)
}

// fetching is the song being fetched, if the person's lists want it (an admin: any): one
// person does not see what another listens to.
func (s *Server) fetching(r *http.Request) *engine.Current {
	c := s.Engine.Fetching()
	if c == nil {
		return nil
	}
	person := personOf(r)
	if person.Admin {
		return c
	}
	if wants, err := s.Store.Wants(r.Context(), person.Name, c.Song.ID); err != nil || !wants {
		return nil
	}
	return c
}

// activity says what the worker does, in words, without the title of a song the person's
// lists do not want.
func (s *Server) activity(r *http.Request) string {
	title := ""
	if c := s.fetching(r); c != nil {
		title = c.Song.Track.Title
	}
	return activityText(s.Engine.Activity(), title)
}

func (s *Server) stats(r *http.Request, person string) stats {
	counts, _ := s.Store.Counts(r.Context(), person)
	now, later, _ := s.Store.Waiting(r.Context(), person)
	return stats{Done: counts[store.Done], InLine: now, Later: later, Review: counts[store.Review], Failed: counts[store.Failed]}
}

func kindOf(p provider.Provider) string {
	switch p.(type) {
	case provider.Builtin:
		return "builtin"
	case provider.Form:
		return "form"
	default:
		return "oauth"
	}
}

// home is the library: each provider's lists, to keep or not, with their progress.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	person := personOf(r)
	picks, err := s.Store.Picks(r.Context(), person.Name)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Your choices could not be read.")
		return
	}
	counts, _ := s.Store.ListCounts(r.Context(), person.Name)
	names := make([]string, 0, len(s.Providers))
	for name := range s.Providers {
		names = append(names, name)
	}
	// The connected first, then by name; files last.
	sort.Strings(names)
	views := make([]providerView, 0, len(names))
	for _, name := range names {
		p := s.Providers[name]
		v := providerView{Name: name, Display: p.Display(), Kind: kindOf(p)}
		picked := map[string]*store.Pick{}
		for i := range picks {
			if picks[i].Provider == name {
				picked[picks[i].List] = &picks[i]
			}
		}
		var conn *provider.Conn
		if v.Kind == "builtin" {
			conn, v.Connected = &provider.Conn{Person: person.Name}, true
			if v.Uploads, err = s.Store.Uploads(r.Context(), person.Name, false); err != nil {
				v.Error = "Your uploads could not be read."
			}
		} else {
			c, rec, err := s.Engine.Conn(r.Context(), person.Name, name)
			switch {
			case errors.Is(err, store.ErrNotFound):
			case err != nil:
				v.Error = "The stored sign-in cannot be read; connect again."
			default:
				conn, v.Connected, v.Account, v.NeedsSignIn = c, true, rec.Account, rec.Status == store.StatusNeedsSignIn
			}
		}
		if v.Connected && !v.NeedsSignIn {
			lists, err := p.Playlists(r.Context(), conn)
			if err != nil {
				s.signInLost(r.Context(), person.Name, name, err)
				v.NeedsSignIn = errors.Is(err, provider.ErrSignIn)
				if !v.NeedsSignIn {
					v.Error = "The lists could not be read just now: " + err.Error()
				}
				s.Log.Warn("playlists", "person", person.Name, "provider", name, "error", err)
			}
			// Each provider's liked songs are a list of their own, named after it, so that two
			// services' favourites are told apart. The files' favourites are the uploads marked as
			// favourites: shown only once there is one, and kept for as long as there is (an upload
			// picks them, and removing its file is how they go), so without a Keep switch.
			if v.Kind == "builtin" {
				fav := card{ID: store.Favourites, Name: "Favourites from files", Owner: "uploaded as favourites",
					Readable: true, Favourites: true}
				for _, u := range v.Uploads {
					if u.Favourites {
						fav.Files = append(fav.Files, u)
						fav.Total += u.Count
					}
				}
				if len(fav.Files) > 0 {
					v.Cards = append(v.Cards, fav)
				}
			} else {
				v.Cards = append(v.Cards, card{ID: store.Favourites, Name: p.Display() + " favourites",
					Owner: "songs you liked on " + p.Display(), Readable: true, Favourites: true, Link: "/favourites/" + name})
			}
			for _, l := range lists {
				c := card{ID: l.ID, Name: l.Name, Owner: l.Owner, Image: l.Image, Total: l.Total, Readable: l.Readable, Why: l.Why}
				if v.Kind == "builtin" {
					c.Remove, c.Owner = l.ID, "uploaded file"
				}
				if l.Readable {
					c.Link = "/playlists/" + name + "/" + l.ID
				}
				v.Cards = append(v.Cards, c)
			}
			for i := range v.Cards {
				c := &v.Cards[i]
				if pk := picked[c.ID]; pk != nil {
					c.Kept, c.Synced, c.LastError = true, pk.Synced, pk.LastError
					c.History = "/history/" + name + "/" + c.ID
					n := counts[name+"/"+c.ID]
					c.Done, c.Waiting, c.Review, c.Failed = n[store.Done], n[store.Waiting], n[store.Review], n[store.Failed]
					c.Wanted = c.Done + c.Waiting + c.Review + c.Failed + n[store.Skipped]
				}
			}
		}
		views = append(views, v)
	}
	sort.SliceStable(views, func(i, j int) bool {
		rank := func(v providerView) int {
			switch {
			case v.Kind == "builtin":
				return 2
			case v.Connected:
				return 0
			default:
				return 1
			}
		}
		return rank(views[i]) < rank(views[j])
	})
	st := s.stats(r, person.Name)
	agreed, _ := s.Store.Agreed(r.Context(), person.Name)
	all, _ := s.Store.Counts(r.Context(), person.Name)
	overall := liveList{Done: all[store.Done], Waiting: all[store.Waiting], Review: all[store.Review], Failed: all[store.Failed]}
	overall.Wanted = overall.Done + overall.Waiting + overall.Review + overall.Failed + all[store.Skipped]
	s.page(w, r, http.StatusOK, "home.html", "Library", "library", map[string]any{
		"Agreed": agreed, "Overall": overall, "Nextcloud": s.Nextcloud != nil,
		"Providers": views, "Stats": st, "Fetching": s.fetching(r), "ProxyUp": s.Engine.ProxyUp.Load(),
		"LastSync": s.Engine.LastSync(person.Name), "ETA": duration(time.Duration(st.InLine) * s.Engine.Pace()),
		"Favourites": store.Favourites,
	})
}

type lineItem struct {
	Position int
	Song     store.Song
}

// queue shows the person's songs that are not in Navidrome yet, and why (an admin: everyone's).
func (s *Server) queue(w http.ResponseWriter, r *http.Request) {
	person := personOf(r)
	who := person.Name
	if person.Admin && r.URL.Query().Get("all") == "1" {
		who = ""
	}
	songs, err := s.Store.SongsOf(r.Context(), who, []string{store.Review, store.Waiting, store.Failed, store.Skipped}, 2000)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The queue could not be read.")
		return
	}
	// Everyone's line, in the order the worker takes it (the songs some kept list wants, as
	// NextWaiting has them): a person's songs get their place in it.
	all, _ := s.Store.SongsOf(r.Context(), "", []string{store.Waiting}, 100000)
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].NextTry.Equal(all[j].NextTry) {
			return all[i].NextTry.Before(all[j].NextTry)
		}
		return all[i].ID < all[j].ID
	})
	position := map[int64]int{}
	now := time.Now()
	n := 0
	for _, song := range all {
		if !song.NextTry.After(now) {
			n++
			position[song.ID] = n
		}
	}
	var review, failed, skipped, later []store.Song
	var line []lineItem
	for _, song := range songs {
		switch {
		case song.State == store.Review:
			review = append(review, song)
		case song.State == store.Failed:
			failed = append(failed, song)
		case song.State == store.Skipped:
			skipped = append(skipped, song)
		case song.NextTry.After(now):
			later = append(later, song)
		default:
			line = append(line, lineItem{Position: position[song.ID], Song: song})
		}
	}
	sort.Slice(line, func(i, j int) bool { return line[i].Position < line[j].Position })
	sort.Slice(later, func(i, j int) bool { return later[i].NextTry.Before(later[j].NextTry) })
	// Recent are the songs brought in that kept lists still want, like everything on the page:
	// a song of a list no longer kept leaves it, while its file stays in the library.
	recent, _ := s.Store.SongsOf(r.Context(), who, []string{store.Done}, 30)
	pace := s.Engine.Pace()
	var lastETA string
	if len(line) > 0 {
		lastETA = duration(time.Duration(line[len(line)-1].Position) * pace)
	}
	s.page(w, r, http.StatusOK, "queue.html", "Queue", "queue", map[string]any{
		"Admin": person.Admin, "All": who == "", "Review": review, "Line": line, "Later": later, "Failed": failed,
		"Skipped": skipped, "Recent": recent, "Fetching": s.fetching(r), "ProxyUp": s.Engine.ProxyUp.Load(),
		"PerHour": int(time.Hour / pace), "Everyone": n, "LastETA": lastETA, "Activity": s.activity(r),
	})
}
