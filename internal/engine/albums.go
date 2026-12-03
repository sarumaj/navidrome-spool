// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/library"
	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
	"git.ciepiela.org/dawid/navidrome-spool/internal/tags"
)

// albumFields are the tags that make a song's album in Navidrome, with the cover: a song merged
// into an album gets the kept album's (those it lacks are removed from the song too).
var albumFields = []string{"ALBUM", "ALBUMARTIST", "ALBUMARTISTS", "MUSICBRAINZ_ALBUMID",
	"MUSICBRAINZ_RELEASEGROUPID", "MUSICBRAINZ_ALBUMARTISTID", "DATE", "ORIGINALDATE", "RELEASEDATE",
	"COMPILATION", "METADATA_BLOCK_PICTURE"}

// albumTags are what a file's tags say of its album.
type albumTags struct {
	Album, Artist, MBID, Date string
}

// head is a file's album tags as last read, with the file's time and size, which tell when
// to read them again.
type head struct {
	modified time.Time
	size     int64
	tags     albumTags
}

// albumTagsOf reads a file's album tags, from the cache while the file is unchanged.
func (e *Engine) albumTagsOf(path string) (albumTags, time.Time, error) {
	info, err := os.Stat(path)
	if err != nil {
		return albumTags{}, time.Time{}, err
	}
	e.mu.Lock()
	h, ok := e.heads[path]
	e.mu.Unlock()
	if ok && h.modified.Equal(info.ModTime()) && h.size == info.Size() {
		return h.tags, h.modified, nil
	}
	c, err := tags.ReadHead(path)
	if err != nil {
		return albumTags{}, time.Time{}, err
	}
	t := albumTags{Album: c.Get("ALBUM"), Artist: c.Get("ALBUMARTIST"), MBID: strings.ToLower(c.Get("MUSICBRAINZ_ALBUMID")),
		Date: c.Get("DATE")}
	if t.Artist == "" {
		t.Artist = c.Get("ARTISTS")
	}
	if t.Artist == "" {
		t.Artist = c.Get("ARTIST")
	}
	e.mu.Lock()
	if e.heads == nil {
		e.heads = map[string]head{}
	}
	e.heads[path] = head{modified: info.ModTime(), size: info.Size(), tags: t}
	e.mu.Unlock()
	return t, info.ModTime(), nil
}

// Album is one album as Navidrome shows it: the songs spool filed whose tags (and, with shared
// libraries, whose library) make them one album.
type Album struct {
	// Key stands for the album in a form.
	Key string
	// Library is the person whose library holds it; "" when the libraries are not shared (each
	// person has a copy of their songs, and their albums are their own).
	Library                   string
	Title, Artist, Date, MBID string
	// Folders are where its files are, relative to the library.
	Folders []string
	Songs   []Filed
}

// AlbumDuplicates are albums with the same title and artist that Navidrome shows apart, the one
// with the most songs first, and why they are apart.
type AlbumDuplicates struct {
	Title, Artist string
	Albums        []Album
	Reasons       []string
}

// identity is what makes an album in Navidrome: its library, then its MusicBrainz release, else
// its album artist, title and date.
func identity(lib string, t albumTags) string {
	if t.MBID != "" {
		return lib + "\x00mb\x00" + t.MBID
	}
	return lib + "\x00tags\x00" + strings.ToLower(t.Artist) + "\x00" + strings.ToLower(t.Album) + "\x00" + t.Date
}

// FindAlbumDuplicates groups spool's songs into albums as their files' tags make them, and
// returns the albums of the same title and artist (normalised) that are more than one. Only
// spool's own songs: a library's other files are not in its database.
func (e *Engine) FindAlbumDuplicates(ctx context.Context) ([]AlbumDuplicates, error) {
	songs, err := e.Store.DoneSongs(ctx)
	if err != nil {
		return nil, err
	}
	shared := e.Config.Shared()
	albums := map[string]*Album{}
	byName := map[string][]string{}
	for _, s := range songs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		full, ok := e.libraryPath(s.Owner, s.Path)
		if !ok {
			continue
		}
		t, modified, err := e.albumTagsOf(full)
		if err != nil || t.Album == "" {
			continue // gone, unreadable, or a song without an album
		}
		lib := ""
		if shared {
			lib = s.Owner
		}
		id := identity(lib, t)
		a, ok := albums[id]
		if !ok {
			sum := sha256.Sum256([]byte(id))
			a = &Album{Key: hex.EncodeToString(sum[:8]), Library: lib, Title: t.Album, Artist: t.Artist, Date: t.Date, MBID: t.MBID}
			albums[id] = a
			name := strings.Join(match.Normalise(t.Artist), " ") + "\x00" + strings.Join(match.Normalise(t.Album), " ")
			byName[name] = append(byName[name], id)
		}
		a.Songs = append(a.Songs, Filed{Song: s, Modified: modified})
		if folder := filepath.Dir(s.Path); !contains(a.Folders, folder) {
			a.Folders = append(a.Folders, folder)
		}
	}
	var out []AlbumDuplicates
	for _, ids := range byName {
		if len(ids) < 2 {
			continue
		}
		var d AlbumDuplicates
		for _, id := range ids {
			a := albums[id]
			sort.Strings(a.Folders)
			sort.SliceStable(a.Songs, func(i, j int) bool { return a.Songs[i].Path < a.Songs[j].Path })
			d.Albums = append(d.Albums, *a)
		}
		sort.SliceStable(d.Albums, func(i, j int) bool {
			if len(d.Albums[i].Songs) != len(d.Albums[j].Songs) {
				return len(d.Albums[i].Songs) > len(d.Albums[j].Songs)
			}
			return d.Albums[i].Folders[0] < d.Albums[j].Folders[0]
		})
		d.Title, d.Artist = d.Albums[0].Title, d.Albums[0].Artist
		d.Reasons = apart(d.Albums)
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Artist+" "+out[i].Title), strings.ToLower(out[j].Artist+" "+out[j].Title)
		return a < b
	})
	return out, nil
}

// apart says why albums of one name are shown apart.
func apart(albums []Album) []string {
	differ := func(field func(Album) string) bool {
		for _, a := range albums[1:] {
			if field(a) != field(albums[0]) {
				return true
			}
		}
		return false
	}
	var out []string
	if differ(func(a Album) string { return a.Library }) {
		out = append(out, "in different libraries")
	}
	if differ(func(a Album) string { return a.MBID }) {
		out = append(out, "different MusicBrainz releases")
	}
	if differ(func(a Album) string { return a.Date }) {
		out = append(out, "different dates")
	}
	if differ(func(a Album) string { return a.Title + "\x00" + a.Artist }) {
		out = append(out, "spelled differently")
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// MergeAlbums keeps one album of a group and moves the songs of the others into it: each song
// gets the kept album's tags (albumFields: title, album artist, MusicBrainz release, date, cover)
// and moves, with its lyrics, into the kept album's folder in its library (named as spool names
// its files; " (2)" where the name is taken). Each person's copy (library.shared: false) is made
// anew from it, the old one going to the trash. A folder left without songs goes to the trash with
// what is left in it (its cover moves to the kept folder when that has none). keep and drop must be
// albums of one group FindAlbumDuplicates returns. The people whose lists want the songs are
// synced, so that Navidrome's playlists and stars follow the files.
func (e *Engine) MergeAlbums(ctx context.Context, keep string, drop []string) error {
	groups, err := e.FindAlbumDuplicates(ctx)
	if err != nil {
		return err
	}
	kept, dropped, ok := oneAlbumGroup(groups, keep, drop)
	if !ok {
		return errors.New("these albums are not one group of duplicates (any more)")
	}
	first := kept.Songs[0].Song
	ref, err := e.readTags(first.Owner, first.Path)
	if err != nil {
		return fmt.Errorf("the kept album's tags: %w", err)
	}
	m := albumMerge{
		e: e, ref: ref, owner: first.Owner, dir: filepath.Dir(first.Path),
		trash:   filepath.Join(e.Config.DataDir, "trash", e.now().Format("20060102-150405")),
		touched: map[[2]string]bool{}, people: map[string]bool{},
	}
	var errs error
	for _, a := range dropped {
		for _, s := range a.Songs {
			if err := m.move(ctx, s.Song); err != nil {
				errs = errors.Join(errs, fmt.Errorf("%s: %w", s.Track.Title, err))
			}
		}
	}
	m.tidy()
	for p := range m.people {
		e.RequestSync(p)
	}
	e.log().Info("albums merged", "kept", kept.Title, "folder", m.dir, "albums", len(dropped), "trash", m.trash)
	return errs
}

// oneAlbumGroup finds the kept album and those to drop in one group; ok is false when they are
// not, or drop is empty or holds keep.
func oneAlbumGroup(groups []AlbumDuplicates, keep string, drop []string) (Album, []Album, bool) {
	if len(drop) == 0 {
		return Album{}, nil, false
	}
	for _, g := range groups {
		in := map[string]Album{}
		for _, a := range g.Albums {
			in[a.Key] = a
		}
		kept, ok := in[keep]
		if !ok {
			continue
		}
		var dropped []Album
		for _, k := range drop {
			a, ok := in[k]
			if !ok || k == keep {
				return Album{}, nil, false
			}
			dropped = append(dropped, a)
		}
		return kept, dropped, len(kept.Songs) > 0
	}
	return Album{}, nil, false
}

func (e *Engine) readTags(person, rel string) (tags.Comments, error) {
	full, ok := e.libraryPath(person, rel)
	if !ok {
		return nil, fmt.Errorf("no library for %s", person)
	}
	return tags.Read(full)
}

// albumMerge is one merge of albums under way: the kept album's tags, library and folder, the
// trash, the folders songs left (person, folder) and the people to sync.
type albumMerge struct {
	e          *Engine
	ref        tags.Comments
	owner, dir string
	trash      string
	touched    map[[2]string]bool
	people     map[string]bool
}

// move retags one song as the kept album's and moves it, and each person's copy, into its folder.
func (m *albumMerge) move(ctx context.Context, s store.Song) error {
	e := m.e
	src, ok := e.libraryPath(s.Owner, s.Path)
	if !ok {
		return fmt.Errorf("no library for %s", s.Owner)
	}
	c, err := tags.Read(src)
	if err != nil {
		return err
	}
	for _, f := range albumFields {
		c.Set(f, m.ref[f]...)
	}
	if err := tags.Write(src, c); err != nil {
		return err
	}
	t := s.Track
	t.Album, t.ReleaseDate = m.ref.Get("ALBUM"), m.ref.Get("DATE")
	if a := m.ref.Get("ALBUMARTIST"); a != "" {
		t.AlbumArtists = strings.Split(a, "; ")
	}
	owner, ok := e.Config.Person(m.owner)
	if !ok {
		return fmt.Errorf("no library for %s", m.owner)
	}
	rel := filepath.Join(m.dir, filepath.Base(library.Path(t)))
	dst := src
	if s.Owner != m.owner || filepath.Dir(s.Path) != m.dir {
		if rel, dst, err = freeName(owner.Library, rel); err != nil {
			return err
		}
		if err := moveFile(src, dst); err != nil {
			return err
		}
		if err := moveFile(lyricsOf(src), lyricsOf(dst)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		m.touched[[2]string{s.Owner, filepath.Dir(s.Path)}] = true
	} else {
		rel = s.Path
	}
	copies, err := e.Store.Copies(ctx, s.ID)
	if err != nil {
		return err
	}
	var errs error
	for name, cp := range copies {
		person, ok := e.Config.Person(name)
		if !ok {
			continue
		}
		// A copy is a hard link or a copy of the file before it was retagged: made anew.
		if old, err := library.Inside(person.Library, cp.Path); err == nil {
			for _, f := range []string{old, lyricsOf(old)} {
				if err := moveFile(f, filepath.Join(m.trash, name, filepath.Dir(cp.Path), filepath.Base(f))); err != nil &&
					!errors.Is(err, os.ErrNotExist) {
					errs = errors.Join(errs, err)
				}
			}
			m.touched[[2]string{name, filepath.Dir(cp.Path)}] = true
		}
		fresh, err := library.Inside(person.Library, rel)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if err := place(dst, fresh); err != nil {
			errs = errors.Join(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		_ = placeIfMissing(lyricsOf(dst), lyricsOf(fresh))
		for _, extra := range []string{"cover.jpg", "cover.png"} {
			_ = placeIfMissing(filepath.Join(filepath.Dir(dst), extra), filepath.Join(filepath.Dir(fresh), extra))
		}
		if err := e.Store.SaveCopy(ctx, store.Copy{Song: s.ID, Person: name, Path: rel}); err != nil {
			errs = errors.Join(errs, err)
		}
		e.markDirty(name)
	}
	// Navidrome finds the moved file again by its name (reconcile).
	s.Owner, s.Path, s.Track, s.NavidromeID = m.owner, rel, t, ""
	if err := e.Store.UpdateSong(ctx, s); err != nil {
		return errors.Join(errs, err)
	}
	wanters, err := e.Store.Wanters(ctx, s.ID)
	for _, p := range wanters {
		m.people[p] = true
	}
	return errors.Join(errs, err)
}

// tidy moves each folder songs left that holds no song any more to the trash, its cover into
// the kept album's folder where that has none.
func (m *albumMerge) tidy() {
	for folder := range m.touched {
		person, ok := m.e.Config.Person(folder[0])
		if !ok {
			continue
		}
		full, err := library.Inside(person.Library, folder[1])
		if err != nil {
			continue
		}
		entries, err := os.ReadDir(full)
		if err != nil {
			continue
		}
		songs := false
		for _, en := range entries {
			if strings.EqualFold(filepath.Ext(en.Name()), ".opus") || en.IsDir() {
				songs = true
			}
		}
		if songs {
			continue
		}
		keptDir := ""
		if kept, ok := m.e.Config.Person(m.owner); ok {
			keptDir, _ = library.Inside(kept.Library, m.dir)
		}
		for _, en := range entries {
			src := filepath.Join(full, en.Name())
			if keptDir != "" && strings.HasPrefix(en.Name(), "cover.") && !hasCover(keptDir) {
				if moveFile(src, filepath.Join(keptDir, en.Name())) == nil {
					continue
				}
			}
			_ = moveFile(src, filepath.Join(m.trash, folder[0], folder[1], en.Name()))
		}
		_ = os.Remove(full)
	}
}

func hasCover(dir string) bool {
	for _, name := range []string{"cover.jpg", "cover.png"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			return true
		}
	}
	return false
}

func lyricsOf(path string) string {
	return strings.TrimSuffix(path, filepath.Ext(path)) + ".lrc"
}

// freeName finds a name for rel in the library that no file has: rel, else "<name> (2).opus" and
// on.
func freeName(lib, rel string) (string, string, error) {
	base := strings.TrimSuffix(rel, filepath.Ext(rel))
	for n := 1; n <= 1000; n++ {
		try := rel
		if n > 1 {
			try = base + fmt.Sprintf(" (%d)", n) + filepath.Ext(rel)
		}
		full, err := library.Inside(lib, try)
		if err != nil {
			return "", "", err
		}
		if _, err := os.Stat(full); errors.Is(err, os.ErrNotExist) {
			return try, full, nil
		} else if err != nil {
			return "", "", err
		}
	}
	return "", "", fmt.Errorf("no free name for %s", rel)
}
