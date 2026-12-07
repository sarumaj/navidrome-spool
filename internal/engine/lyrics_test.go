// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.ciepiela.org/dawid/navidrome-spool/internal/metadata"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
	"git.ciepiela.org/dawid/navidrome-spool/internal/tags"
)

const synced = "[00:01.00] One, two\n[00:02.50] three"

func TestAFetchedSongHasItsLyricsInTheFileAndBesideIt(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	// LRCLIB knows the song; MusicBrainz and the Cover Art Archive know nothing.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/get" {
			_, _ = w.Write([]byte(`{"syncedLyrics": "` + strings.ReplaceAll(synced, "\n", `\n`) + `", "plainLyrics": "One, two"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	m := metadata.New(srv.Client(), "test", "", true)
	m.MusicBrainz, m.CoverArt, m.LRCLIB = srv.URL, srv.URL, srv.URL
	v.e.Meta = m

	v.fake.Liked = []map[string]any{item("t1", "One")}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	v.drain(t)
	songs, _ := v.e.Store.SongsOf(ctx, "anna", []string{store.Done}, 1)
	if len(songs) != 1 {
		t.Fatalf("songs %+v", songs)
	}
	full := filepath.Join(v.anna.Library, songs[0].Path)
	c, err := tags.Read(full)
	if err != nil {
		t.Fatal(err)
	}
	if c.Get("LYRICS") != synced {
		t.Errorf("LYRICS %q", c.Get("LYRICS"))
	}
	if b, _ := os.ReadFile(strings.TrimSuffix(full, ".opus") + ".lrc"); string(b) != synced {
		t.Errorf(".lrc %q", b)
	}
}

func TestTheLyricsBesideASongGoIntoItAndItsCopies(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	shared := false
	v.e.Config.Library.Shared = &shared
	ben, _ := v.e.Config.Person("ben")
	audio, err := os.ReadFile("../tags/testdata/sine.opus")
	if err != nil {
		t.Fatal(err)
	}
	// Two songs filed before spool tagged lyrics, one with lyrics, and Ben's hard link of it.
	rel := "Artist/Album/01 One.opus"
	annas, bens := filepath.Join(v.anna.Library, rel), filepath.Join(ben.Library, rel)
	var annaID int64
	for _, entry := range []struct{ path, lrc string }{
		{annas, synced + "\n"},
		{filepath.Join(v.anna.Library, "Artist/Album/02 Two.opus"), ""},
	} {
		if err := os.MkdirAll(filepath.Dir(entry.path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(entry.path, audio, 0o600); err != nil {
			t.Fatal(err)
		}
		if entry.lrc != "" {
			_ = os.WriteFile(strings.TrimSuffix(entry.path, ".opus")+".lrc", []byte(entry.lrc), 0o600)
		}
		name := strings.TrimSuffix(filepath.Base(entry.path), ".opus")
		id, err := v.e.Store.AddKnown(ctx, "spotify", provider.Track{ID: name, Title: name, Artists: []string{"Artist"}},
			"anna", filepath.Join("Artist/Album", filepath.Base(entry.path)))
		if err != nil {
			t.Fatal(err)
		}
		if entry.path == annas {
			annaID = id
		}
	}
	_ = os.MkdirAll(filepath.Dir(bens), 0o750)
	if err := os.Link(annas, bens); err != nil {
		t.Fatal(err)
	}
	if err := v.e.Store.SaveCopy(ctx, store.Copy{Song: annaID, Person: "ben", Path: rel}); err != nil {
		t.Fatal(err)
	}

	n, err := v.e.EmbedLyrics(ctx)
	if err != nil || n != 1 {
		t.Fatalf("retagged %d, %v; want 1", n, err)
	}
	for _, path := range []string{annas, bens} {
		if c, err := tags.Read(path); err != nil || c.Get("LYRICS") != synced {
			t.Errorf("%s: LYRICS %q, %v", path, c.Get("LYRICS"), err)
		}
	}
	a, _ := os.Stat(annas)
	if b, err := os.Stat(bens); err != nil || !os.SameFile(a, b) {
		t.Errorf("ben's copy is not a hard link of the retagged file: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(ben.Library, "Artist/Album/*.spool-new")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	// Once there, nothing is written again.
	if n, err := v.e.EmbedLyrics(ctx); err != nil || n != 0 {
		t.Errorf("again: retagged %d, %v", n, err)
	}
	// Without lyrics fetched, spool leaves the files.
	off := false
	v.e.Config.Lyrics.Enabled = &off
	_ = os.WriteFile(strings.TrimSuffix(annas, "01 One.opus")+"02 Two.lrc", []byte(synced), 0o600)
	if n, err := v.e.EmbedLyrics(ctx); err != nil || n != 0 {
		t.Errorf("lyrics off: retagged %d, %v", n, err)
	}
}
