// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/library"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// ensureCopies gives every person whose lists want a fetched song their own copy of it, in their
// library, when the libraries are not shared (library.shared: false): a hard link where the
// libraries are on one file system, else a copy; with the album's cover and the lyrics.
func (e *Engine) ensureCopies(ctx context.Context, song store.Song) error {
	if e.Config.Shared() || song.State != store.Done {
		return nil
	}
	owner, ok := e.Config.Person(song.Owner)
	if !ok {
		return nil
	}
	wanters, err := e.Store.Wanters(ctx, song.ID)
	if err != nil {
		return err
	}
	copies, err := e.Store.Copies(ctx, song.ID)
	if err != nil {
		return err
	}
	src, err := library.Inside(owner.Library, song.Path)
	if err != nil {
		return err
	}
	var errs error
	for _, name := range wanters {
		if name == song.Owner {
			continue
		}
		if _, ok := copies[name]; ok {
			continue
		}
		person, ok := e.Config.Person(name)
		if !ok {
			continue
		}
		dst, err := library.Inside(person.Library, song.Path)
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		if err := place(src, dst); err != nil {
			errs = errors.Join(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		for _, extra := range []string{"cover.jpg", "cover.png"} {
			_ = placeIfMissing(filepath.Join(filepath.Dir(src), extra), filepath.Join(filepath.Dir(dst), extra))
		}
		_ = placeIfMissing(strings.TrimSuffix(src, ".opus")+".lrc", strings.TrimSuffix(dst, ".opus")+".lrc")
		_ = placeIfMissing(filepath.Join(filepath.Dir(filepath.Dir(src)), "artist.jpg"), filepath.Join(filepath.Dir(filepath.Dir(dst)), "artist.jpg"))
		if err := e.Store.SaveCopy(ctx, store.Copy{Song: song.ID, Person: name, Path: song.Path}); err != nil {
			errs = errors.Join(errs, err)
		}
		e.markDirty(name)
	}
	return errs
}

// copyWanted makes the person's copies of songs fetched for someone else before they wanted them.
func (e *Engine) copyWanted(ctx context.Context, person config.Person) error {
	if e.Config.Shared() {
		return nil
	}
	songs, err := e.Store.SongsOf(ctx, person.Name, []string{store.Done}, 100000)
	if err != nil {
		return err
	}
	var errs error
	for _, s := range songs {
		if s.Owner != person.Name {
			errs = errors.Join(errs, e.ensureCopies(ctx, s))
		}
	}
	return errs
}

// place puts src at dst: a hard link, else a copy (through a temporary file renamed in place).
func place(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil { //nolint:gosec // read by Navidrome
		return err
	}
	if have, err := os.Stat(dst); err == nil {
		want, err := os.Stat(src)
		if err != nil {
			return err
		}
		if os.SameFile(have, want) || have.Size() == want.Size() {
			return nil // already there (taken over, or made before)
		}
		return fmt.Errorf("another file is already at %s", dst)
	}
	if err := os.Link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src) //nolint:gosec // a file of a library
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".copy-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(tmp.Name(), 0o644) //nolint:gosec // read by Navidrome
	return os.Rename(tmp.Name(), dst)
}

func placeIfMissing(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return nil //nolint:nilerr // nothing to place
	}
	return place(src, dst)
}

// ScanWatched reads the person's playlist files from the watched folder (<watch>/<name>/): each
// becomes an upload named after the file and is picked; a file named Favourites.<ext> holds
// favourites; a file that is gone takes its upload and pick with it.
func (e *Engine) ScanWatched(ctx context.Context, person config.Person) error {
	if e.Config.Providers.Files == nil || e.Config.Providers.Files.Watch == "" {
		return nil
	}
	if _, ok := e.Providers["files"]; !ok {
		return nil
	}
	dir := filepath.Join(e.Config.Providers.Files.Watch, person.Name)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		entries = nil
	} else if err != nil {
		return err
	}
	known, err := e.Store.WatchedUploads(ctx, person.Name)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var errs error
	for _, entry := range entries {
		if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		name := strings.TrimSuffix(entry.Name(), filepath.Ext(entry.Name()))
		// Seen before it is read: a file that does not read now (half copied) keeps its playlist.
		seen[name] = true
		f, err := os.Open(filepath.Join(dir, entry.Name())) //nolint:gosec // the operator's folder
		if err != nil {
			errs = errors.Join(errs, err)
			continue
		}
		_, tracks, err := files.Parse(entry.Name(), f)
		_ = f.Close()
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("%s: %w", entry.Name(), err))
			continue
		}
		favourites := strings.EqualFold(name, "favourites")
		id, err := e.Store.SaveUpload(ctx, store.Upload{Person: person.Name, Name: name, Favourites: favourites, Tracks: tracks})
		if err == nil {
			err = e.Store.SetWatched(ctx, id)
		}
		list, listName := strconv.FormatInt(id, 10), name
		if favourites {
			list, listName = store.Favourites, "Favourites"
		}
		if err == nil {
			err = e.Store.AddPick(ctx, person.Name, "files", list, listName)
		}
		errs = errors.Join(errs, err)
	}
	removed := false
	for name, id := range known {
		if !seen[name] {
			removed = true
			errs = errors.Join(errs, e.Store.DeleteUpload(ctx, person.Name, id),
				e.Store.RemovePick(ctx, person.Name, "files", strconv.FormatInt(id, 10)))
		}
	}
	if removed {
		// The last favourites file gone, the files' favourites go with it (a favourites file's
		// pick is the provider's favourites, not its own id).
		errs = errors.Join(errs, e.Store.DropFilesFavourites(ctx, person.Name))
	}
	return errs
}
