// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/navidrome"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// marker is the start of the comment of a Navidrome playlist spool keeps; the rest names the
// provider and the list, so that a renamed playlist is still found.
const marker = "navidrome-spool "

func comment(providerName, display, list string) string {
	return marker + providerName + ":" + list + "\nKept by navidrome-spool from " + display + ": changes made here are replaced."
}

// Reconcile makes the person's Navidrome playlists and stars what their lists want, as far as
// the songs are in Navidrome; pending is how many wanted songs Navidrome does not list yet.
func (e *Engine) Reconcile(ctx context.Context, person config.Person) (pending int, err error) {
	picks, err := e.Store.Picks(ctx, person.Name)
	if err != nil || len(picks) == 0 {
		return 0, err
	}
	nd, err := e.Navidrome(person)
	if err != nil {
		return 0, err
	}
	// One reconcile per person at a time: the scheduler's and the reconciler's would make a new
	// playlist twice.
	lock := e.personLock(person.Name)
	lock.Lock()
	defer lock.Unlock()
	var existing []navidrome.Playlist
	var firstErr error
	// The favourites of every provider together: starred once, so that one provider's do not
	// take off another's.
	favourites := map[string]int64{}
	sawFavourites := false
	for _, pick := range picks {
		songs, err := e.Store.Wanted(ctx, person.Name, pick.Provider, pick.List)
		if err != nil {
			return pending, err
		}
		var ids []string
		var idOf = map[string]int64{}
		for _, s := range songs {
			if s.State != store.Done {
				continue
			}
			id, err := e.navidromeID(ctx, nd, person.Name, s)
			if err != nil {
				firstErr = errors.Join(firstErr, err)
				continue
			}
			if id == "" {
				pending++
				continue
			}
			ids = append(ids, id)
			idOf[id] = s.ID
		}
		name := pick.Name
		if pick.List == store.Favourites {
			sawFavourites = true
			for nid, song := range idOf {
				favourites[nid] = song
			}
			// Starred below, and a playlist of their own too, named after the provider: each
			// provider's favourites list is called the same.
			display := pick.Provider
			if p, ok := e.Providers[pick.Provider]; ok {
				display = p.Display()
			}
			name = fmt.Sprintf("%s (%s)", pick.Name, display)
		}
		if len(ids) == 0 && pick.NavidromePlaylist == "" {
			continue // nothing to show yet: no empty playlist
		}
		if existing == nil {
			if existing, err = nd.Playlists(ctx); err != nil {
				return pending, err
			}
		}
		if err := e.playlist(ctx, nd, person, pick, name, ids, existing); err != nil {
			firstErr = errors.Join(firstErr, fmt.Errorf("playlist %s: %w", pick.Name, err))
		}
	}
	if sawFavourites {
		if err := e.stars(ctx, nd, person.Name, favourites); err != nil {
			firstErr = errors.Join(firstErr, err)
		}
	}
	return pending, firstErr
}

// navidromeID finds the song in Navidrome by its file name, else by title, artist and length,
// and remembers it; "" while Navidrome has not scanned it. With a copy for each person
// (library.shared: false) it is the person's copy, found as the person, who sees their own
// library.
func (e *Engine) navidromeID(ctx context.Context, nd Navidrome, person string, s store.Song) (string, error) {
	var own *store.Copy
	if !e.Config.Shared() && s.Owner != person {
		copies, err := e.Store.Copies(ctx, s.ID)
		if err != nil {
			return "", err
		}
		c, ok := copies[person]
		if !ok {
			return "", nil // no copy yet: pending
		}
		if c.NavidromeID != "" {
			return c.NavidromeID, nil
		}
		own, s.Path = &c, c.Path
	} else if s.NavidromeID != "" {
		return s.NavidromeID, nil
	}
	query := s.Track.Title
	if len(s.Track.Artists) > 0 {
		query += " " + s.Track.Artists[0]
	}
	results, err := nd.Search(ctx, query, 20)
	if err != nil {
		return "", err
	}
	if len(results) == 0 && len(s.Track.Artists) > 0 {
		// Search words differ (punctuation): the title alone.
		if results, err = nd.Search(ctx, s.Track.Title, 40); err != nil {
			return "", err
		}
	}
	base := filepath.Base(s.Path)
	var found string
	for _, r := range results {
		if base != "" && filepath.Base(r.Path) == base {
			found = r.ID
			break
		}
	}
	if found == "" {
		title := strings.Join(match.Normalise(s.Track.Title), " ")
		for _, r := range results {
			length := time.Duration(r.Duration) * time.Second
			if strings.Join(match.Normalise(r.Title), " ") == title &&
				(s.Track.Duration == 0 || (length-s.Track.Duration).Abs() <= 3*time.Second) &&
				(len(s.Track.Artists) == 0 || strings.Contains(strings.ToLower(r.Artist), strings.ToLower(s.Track.Artists[0]))) {
				found = r.ID
				break
			}
		}
	}
	switch {
	case found == "":
	case own != nil:
		own.NavidromeID = found
		if err := e.Store.SaveCopy(ctx, *own); err != nil {
			return "", err
		}
	default:
		s.NavidromeID = found
		if err := e.Store.UpdateSong(ctx, s); err != nil {
			return "", err
		}
	}
	return found, nil
}

// stars stars the favourites Navidrome does not show starred and takes off the stars spool set on
// songs no longer favourites. A star the person set themselves is never taken off. What
// Navidrome shows, not what spool remembers, decides what is starred: stars that Navidrome lost
// (a new database, a library moved) are set again.
func (e *Engine) stars(ctx context.Context, nd Navidrome, person string, want map[string]int64) error {
	have, err := e.Store.Stars(ctx, person)
	if err != nil {
		return err
	}
	shown, err := nd.Starred(ctx)
	if err != nil {
		return err
	}
	inNavidrome := map[string]bool{}
	for _, id := range shown {
		inNavidrome[id] = true
	}
	var add []string
	for nid, song := range want {
		if !inNavidrome[nid] || have[song] != nid {
			add = append(add, nid)
		}
	}
	wanted := map[int64]bool{}
	for _, song := range want {
		wanted[song] = true
	}
	var drop []string
	var dropped []int64
	for song, nid := range have {
		if !wanted[song] {
			drop = append(drop, nid)
			dropped = append(dropped, song)
		}
	}
	if err := nd.Star(ctx, add...); err != nil {
		return err
	}
	for _, nid := range add {
		if err := e.Store.SetStar(ctx, person, want[nid], nid, true); err != nil {
			return err
		}
	}
	// A list read without the song only removes it once the read was complete: wants are
	// replaced whole after a successful read.
	if err := nd.Unstar(ctx, drop...); err != nil {
		return err
	}
	for _, song := range dropped {
		if err := e.Store.SetStar(ctx, person, song, "", false); err != nil {
			return err
		}
	}
	return nil
}

// playlist makes the person's Navidrome playlist of a pick hold ids, in order: the one spool
// made (by its id or its comment), else one of the same name the person owns (made before spool),
// else a new one.
func (e *Engine) playlist(ctx context.Context, nd Navidrome, person config.Person, pick store.Pick, name string, ids []string, existing []navidrome.Playlist) error {
	display := pick.Provider
	if p, ok := e.Providers[pick.Provider]; ok {
		display = p.Display()
	}
	note := comment(pick.Provider, display, pick.List)
	id := pick.NavidromePlaylist
	if id == "" {
		key := marker + pick.Provider + ":" + pick.List
		for _, p := range existing {
			if strings.HasPrefix(p.Comment, key) {
				id = p.ID
			}
		}
		if id == "" {
			for _, p := range existing {
				if p.Name == name && (p.Owner == "" || p.Owner == person.Navidrome.User) {
					id = p.ID
				}
			}
		}
	}
	if id != "" {
		current, err := nd.Playlist(ctx, id)
		if errors.Is(err, navidrome.ErrNotFound) {
			id = "" // the person deleted it: made again below
		} else if err != nil {
			return err
		} else {
			if !sameSongs(current.Entry, ids) {
				if err := nd.Replace(ctx, id, ids); err != nil {
					return err
				}
			}
			if current.Comment != note || current.Name != name {
				if err := nd.Describe(ctx, id, name, note); err != nil {
					return err
				}
			}
		}
	}
	if id == "" {
		var err error
		if id, err = nd.Create(ctx, name, ids); err != nil {
			return err
		}
		if err := nd.Describe(ctx, id, name, note); err != nil {
			return err
		}
	}
	if id != pick.NavidromePlaylist {
		pick.NavidromePlaylist = id
		return e.Store.UpdatePick(ctx, pick)
	}
	return nil
}

func sameSongs(entries []navidrome.Song, ids []string) bool {
	if len(entries) != len(ids) {
		return false
	}
	for i, s := range entries {
		if s.ID != ids[i] {
			return false
		}
	}
	return true
}
