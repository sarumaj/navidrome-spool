// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// filed puts a song spool filed into anna's library: the file (with lyrics), dated, and the row.
func filed(t *testing.T, v *env, providerID, title string, length time.Duration, path string, age time.Duration) int64 {
	t.Helper()
	full := filepath.Join(v.anna.Library, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{full, full[:len(full)-len(".opus")] + ".lrc"} {
		if err := os.WriteFile(f, []byte(title), 0o600); err != nil {
			t.Fatal(err)
		}
		when := time.Now().Add(-age)
		_ = os.Chtimes(f, when, when)
	}
	id, err := v.e.Store.AddKnown(context.Background(), "spotify",
		provider.Track{ID: providerID, Title: title, Artists: []string{"Artist"}, Duration: length}, "anna", path)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDuplicatesAreGroupedNewestFirst(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	old := filed(t, v, "a", "One", 200*time.Second, "Artist/Album/01 One.opus", 48*time.Hour)
	newer := filed(t, v, "b", "One (Remastered)", 201*time.Second, "Artist/Single/01 One.opus", time.Hour)
	same := filed(t, v, "c", "one", 202*time.Second, "Artist/Other/01 one.opus", 24*time.Hour)
	_ = filed(t, v, "d", "One", 260*time.Second, "Artist/Live/01 One.opus", time.Hour)  // another length
	_ = filed(t, v, "e", "Two", 200*time.Second, "Artist/Album/02 Two.opus", time.Hour) // another title
	groups, err := v.e.FindDuplicates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 {
		t.Fatalf("%d groups: %+v", len(groups), groups)
	}
	var ids []int64
	for _, s := range groups[0].Songs {
		ids = append(ids, s.ID)
	}
	// "One (Remastered)" normalises to another title: only same and old are one song.
	if len(ids) != 2 || ids[0] != same || ids[1] != old {
		t.Errorf("group %v, want [%d %d] (newest first); newer %d apart", ids, same, old, newer)
	}
	if len(groups[0].Reasons) != 1 || groups[0].Reasons[0] != "title, artist and length" {
		t.Errorf("reasons %v", groups[0].Reasons)
	}
}

func TestMergeMovesListsStarsAndFiles(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Config.DataDir = t.TempDir()
	old := filed(t, v, "a", "One", 200*time.Second, "Artist/Album/01 One.opus", 48*time.Hour)
	keep := filed(t, v, "b", "One", 200*time.Second, "Artist/Single/01 One.opus", time.Hour)
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{"mix": "Mix", store.Favourites: "Favourites"})
	_ = v.e.Store.SetWants(ctx, "anna", "spotify", "mix", []int64{old, keep})
	_ = v.e.Store.SetWants(ctx, "anna", "spotify", store.Favourites, []int64{old})
	_ = v.e.Store.SetStar(ctx, "anna", old, "nd-old", true)
	if err := v.e.MergeDuplicates(ctx, keep, []int64{old}); err != nil {
		t.Fatal(err)
	}
	if _, err := v.e.Store.Song(ctx, old); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the dropped song is still there: %v", err)
	}
	mix, _ := v.e.Store.Wanted(ctx, "anna", "spotify", "mix")
	if len(mix) != 1 || mix[0].ID != keep {
		t.Errorf("mix %+v: once, the kept song", mix)
	}
	fav, _ := v.e.Store.Wanted(ctx, "anna", "spotify", store.Favourites)
	if len(fav) != 1 || fav[0].ID != keep {
		t.Errorf("favourites %+v", fav)
	}
	if stars, _ := v.e.Store.Stars(ctx, "anna"); stars[keep] != "nd-old" {
		t.Errorf("stars %v: the star moves to the kept song (reconcile stars its file)", stars)
	}
	// The provider's id that named the dropped song names the kept one: no new download.
	if id, _ := v.e.Store.Resolve(ctx, "spotify", provider.Track{ID: "a", Title: "One"}); id != keep {
		t.Errorf("provider id a resolves to %d, want %d", id, keep)
	}
	if _, err := os.Stat(filepath.Join(v.anna.Library, "Artist/Album/01 One.opus")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the dropped file is still in the library: %v", err)
	}
	moved, _ := filepath.Glob(filepath.Join(v.e.Config.DataDir, "trash", "*", "anna", "Artist", "Album", "01 One.*"))
	if len(moved) != 2 {
		t.Errorf("in the trash: %v (the file and its lyrics)", moved)
	}
	if _, err := os.Stat(filepath.Join(v.anna.Library, "Artist/Single/01 One.opus")); err != nil {
		t.Errorf("the kept file: %v", err)
	}
}

func TestMergeRefusesSongsThatAreNotOneGroup(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Config.DataDir = t.TempDir()
	one := filed(t, v, "a", "One", 200*time.Second, "Artist/Album/01 One.opus", time.Hour)
	two := filed(t, v, "b", "Two", 200*time.Second, "Artist/Album/02 Two.opus", time.Hour)
	if err := v.e.MergeDuplicates(ctx, one, []int64{two}); err == nil {
		t.Fatal("two different songs were merged")
	}
	if _, err := v.e.Store.Song(ctx, two); err != nil {
		t.Errorf("song two: %v", err)
	}
}
