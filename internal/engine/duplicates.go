// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// sameLength is how far apart two files' lengths may be and still be the same song.
const sameLength = 3 * time.Second

// Filed is a song spool filed, with its file's time (zero when the file is gone).
type Filed struct {
	store.Song
	Modified time.Time
}

// Duplicates is a group of songs spool filed that are likely the same, newest file first.
type Duplicates struct {
	Songs []Filed
	// Why they are taken for the same: "MusicBrainz recording", "ISRC", "title, artist and length".
	Reasons []string
}

// FindDuplicates groups the songs spool filed that are the same recording (MusicBrainz id or
// ISRC), or have the same title and first artist (normalised) and lengths within three seconds.
// Only spool's own songs: a library's other files are not in its database.
func (e *Engine) FindDuplicates(ctx context.Context) ([]Duplicates, error) {
	songs, err := e.Store.DoneSongs(ctx)
	if err != nil {
		return nil, err
	}
	parent := make([]int, len(songs))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	reasons := map[[2]int]string{}
	join := func(a, b int, why string) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
		reasons[[2]int{a, b}] = why
	}
	byKey := map[string][]int{}
	for i, s := range songs {
		if id := strings.ToLower(s.Track.MBID); id != "" {
			byKey["mbid:"+id] = append(byKey["mbid:"+id], i)
		}
		if id := strings.ToUpper(s.Track.ISRC); id != "" {
			byKey["isrc:"+id] = append(byKey["isrc:"+id], i)
		}
		title := strings.Join(match.Normalise(s.Track.Title), " ")
		artist := ""
		if len(s.Track.Artists) > 0 {
			artist = strings.Join(match.Normalise(s.Track.Artists[0]), " ")
		}
		if title != "" {
			byKey["name:"+title+"|"+artist] = append(byKey["name:"+title+"|"+artist], i)
		}
	}
	for key, members := range byKey {
		if len(members) < 2 {
			continue
		}
		switch {
		case strings.HasPrefix(key, "mbid:"):
			for _, m := range members[1:] {
				join(members[0], m, "MusicBrainz recording")
			}
		case strings.HasPrefix(key, "isrc:"):
			for _, m := range members[1:] {
				join(members[0], m, "ISRC")
			}
		default:
			// Lengths within sameLength of the next one, in order of length; an unknown length
			// does not tell two versions apart, so it goes with any.
			sort.Slice(members, func(a, b int) bool { return songs[members[a]].Track.Duration < songs[members[b]].Track.Duration })
			for k := 1; k < len(members); k++ {
				a, b := songs[members[k-1]].Track.Duration, songs[members[k]].Track.Duration
				if a == 0 || b == 0 || (b-a).Abs() <= sameLength {
					join(members[k-1], members[k], "title, artist and length")
				}
			}
		}
	}
	groups := map[int][]int{}
	for i := range songs {
		groups[find(i)] = append(groups[find(i)], i)
	}
	var out []Duplicates
	for _, members := range groups {
		if len(members) < 2 {
			continue
		}
		var d Duplicates
		why := map[string]bool{}
		for _, m := range members {
			d.Songs = append(d.Songs, Filed{Song: songs[m], Modified: e.modified(songs[m])})
			for pair, r := range reasons {
				if pair[0] == m || pair[1] == m {
					why[r] = true
				}
			}
		}
		for r := range why {
			d.Reasons = append(d.Reasons, r)
		}
		sort.Strings(d.Reasons)
		sort.SliceStable(d.Songs, func(a, b int) bool { return d.Songs[a].Modified.After(d.Songs[b].Modified) })
		out = append(out, d)
	}
	sort.Slice(out, func(a, b int) bool {
		return strings.ToLower(out[a].Songs[0].Track.Title) < strings.ToLower(out[b].Songs[0].Track.Title)
	})
	return out, nil
}

// modified is the time of a song's file in its owner's library; zero when it is gone.
func (e *Engine) modified(s store.Song) time.Time {
	full, ok := e.libraryPath(s.Owner, s.Path)
	if !ok {
		return time.Time{}
	}
	info, err := os.Stat(full)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func (e *Engine) libraryPath(person, rel string) (string, bool) {
	p, ok := e.Config.Person(person)
	if !ok || rel == "" {
		return "", false
	}
	return filepath.Join(p.Library, rel), true
}

// MergeDuplicates keeps one song of a group and merges the others into it: the lists, stars and
// providers' ids that named them name it (store.Merge), and their files and each person's copy
// of them, with their lyrics, move to the trash in the data directory (<data_dir>/trash/<time>/
// <person>/<path>), not deleted. keep and drop must be of one group FindDuplicates returns.
// The people whose lists want the kept song are synced, so that Navidrome follows.
func (e *Engine) MergeDuplicates(ctx context.Context, keep int64, drop []int64) error {
	groups, err := e.FindDuplicates(ctx)
	if err != nil {
		return err
	}
	if !oneGroup(groups, keep, drop) {
		return errors.New("these songs are not one group of duplicates (any more)")
	}
	trash := filepath.Join(e.Config.DataDir, "trash", e.now().Format("20060102-150405"))
	var firstErr error
	for _, id := range drop {
		dropped, err := e.Store.Merge(ctx, keep, id)
		if err != nil {
			return fmt.Errorf("merge song %d: %w", id, err)
		}
		files := []struct{ person, path string }{{dropped.Song.Owner, dropped.Song.Path}}
		for _, c := range dropped.Copies {
			files = append(files, struct{ person, path string }{c.Person, c.Path})
		}
		for _, f := range files {
			full, ok := e.libraryPath(f.person, f.path)
			if !ok {
				continue
			}
			for _, file := range []string{full, strings.TrimSuffix(full, filepath.Ext(full)) + ".lrc"} {
				rel, _ := filepath.Rel(filepath.Dir(full), file)
				dst := filepath.Join(trash, f.person, filepath.Dir(f.path), rel)
				if err := moveFile(file, dst); err != nil && !errors.Is(err, os.ErrNotExist) {
					firstErr = errors.Join(firstErr, err)
				}
			}
		}
		e.log().Info("duplicate merged", "kept", keep, "dropped", id, "trash", trash)
	}
	people, err := e.Store.Wanters(ctx, keep)
	if err != nil {
		return errors.Join(firstErr, err)
	}
	for _, p := range people {
		e.RequestSync(p)
	}
	return firstErr
}

// oneGroup says whether keep and every one of drop are in the same group, and drop is not empty
// and does not hold keep.
func oneGroup(groups []Duplicates, keep int64, drop []int64) bool {
	if len(drop) == 0 {
		return false
	}
	for _, g := range groups {
		in := map[int64]bool{}
		for _, s := range g.Songs {
			in[s.ID] = true
		}
		if !in[keep] {
			continue
		}
		for _, id := range drop {
			if id == keep || !in[id] {
				return false
			}
		}
		return true
	}
	return false
}

// moveFile moves a file, across file systems too (copy, then remove).
func moveFile(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	err := os.Rename(src, dst)
	if err == nil || !errors.Is(err, syscall.EXDEV) {
		return err
	}
	in, err := os.Open(src) //nolint:gosec // a file of the library, by its stored path
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640) //nolint:gosec // in the data directory
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}
