// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"git.ciepiela.org/dawid/navidrome-spool/internal/library"
	"git.ciepiela.org/dawid/navidrome-spool/internal/tags"
)

// EmbedLyrics writes the lyrics beside each song spool filed (its .lrc) into the file's LYRICS
// tag where it has none, as finish does for a new song: Navidrome's web player shows only the
// lyrics in the file. Each person's copy is made anew from the retagged file (a hard link or a
// copy of the file before). Songs whose tag is there are only looked at, so it runs at every
// start; it returns how many it retagged.
func (e *Engine) EmbedLyrics(ctx context.Context) (int, error) {
	if !e.Config.LyricsOn() {
		return 0, nil
	}
	songs, err := e.Store.DoneSongs(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	var errs error
	for _, s := range songs {
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		path, ok := e.libraryPath(s.Owner, s.Path)
		if !ok {
			continue
		}
		done, err := embedLyrics(path)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("song %d: %w", s.ID, err))
			continue
		}
		if !done {
			continue
		}
		n++
		if err := e.renewCopies(ctx, s.ID, path); err != nil {
			errs = errors.Join(errs, fmt.Errorf("song %d: %w", s.ID, err))
		}
	}
	return n, errs
}

// embedLyrics puts the file's .lrc into its LYRICS tag, unless it has none or the tag is set;
// it says whether it wrote.
func embedLyrics(path string) (bool, error) {
	lrc, err := os.ReadFile(lyricsOf(path)) //nolint:gosec // beside a file of a library
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	lyrics := strings.TrimSpace(string(lrc))
	if lyrics == "" {
		return false, nil
	}
	head, err := tags.ReadHead(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || head.Get("LYRICS") != "" {
		return false, err
	}
	c, err := tags.Read(path)
	if err != nil {
		return false, err
	}
	c.Set("LYRICS", lyrics)
	return true, tags.Write(path, c)
}

// renewCopies replaces each person's copy of a song, whose file was retagged, with the new file.
func (e *Engine) renewCopies(ctx context.Context, song int64, src string) error {
	copies, err := e.Store.Copies(ctx, song)
	if err != nil {
		return err
	}
	var errs error
	for name, cp := range copies {
		person, ok := e.Config.Person(name)
		if !ok {
			continue
		}
		dst, err := library.Inside(person.Library, cp.Path)
		if err != nil || dst == src {
			errs = errors.Join(errs, err)
			continue
		}
		// Beside it first, then over it: a failure leaves the old copy.
		fresh := dst + ".spool-new"
		_ = os.Remove(fresh)
		if err := place(src, fresh); err != nil {
			errs = errors.Join(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if err := os.Rename(fresh, dst); err != nil {
			_ = os.Remove(fresh)
			errs = errors.Join(errs, err)
		}
	}
	return errs
}
