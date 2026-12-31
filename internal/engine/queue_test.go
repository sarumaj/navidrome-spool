// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify/spotifytest"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// syncBuffer is a log that tests read while the engine writes it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// A sync heals the wants a list left behind without its pick (an older version's), so that
// their songs leave the queue the people see; the songs stay.
func TestSyncRemovesWantsWithoutTheirList(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	orphan, err := v.e.Store.Resolve(ctx, "spotify", provider.Track{ID: "t9", Title: "Left behind"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.e.Store.DB().ExecContext(ctx, `INSERT INTO wants (person, provider, list, position, song) VALUES ('anna', 'spotify', 'unticked', 0, ?)`, orphan); err != nil {
		t.Fatal(err)
	}
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	var left int
	_ = v.e.Store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wants WHERE list = 'unticked'`).Scan(&left)
	if left != 0 {
		t.Errorf("%d wants of the unticked list are left", left)
	}
	waiting, _ := v.e.Store.SongsOf(ctx, "", []string{store.Waiting}, 10)
	if len(waiting) != 1 || waiting[0].Track.Title != "One" {
		t.Errorf("everyone's line %+v, want only the kept favourites' song", waiting)
	}
	if _, err := v.e.Store.Song(ctx, orphan); err != nil {
		t.Errorf("the song went: %v", err)
	}
}

func TestTheWorkerSaysWhatItDoes(t *testing.T) {
	v := setup(t)
	if a := v.e.Activity(); a.State != Starting {
		t.Errorf("before the worker: %+v", a)
	}
	v.e.setActivity(Activity{State: Pausing, Until: time.Now().Add(time.Minute)})
	if a := v.e.Activity(); a.State != Pausing {
		t.Errorf("in a pause: %+v", a)
	}
	v.e.setActivity(Activity{State: Pausing, Until: time.Now().Add(-time.Second)})
	if a := v.e.Activity(); a.State != Idle {
		t.Errorf("after a pause: %+v", a)
	}
	v.e.SetFetchingForTest(&store.Song{ID: 1})
	if a := v.e.Activity(); a.State != Fetching {
		t.Errorf("fetching: %+v", a)
	}
	v.e.ProxyUp.Store(false)
	if a := v.e.Activity(); a.State != Offline {
		t.Errorf("without the home connection: %+v", a)
	}
	v.e.setCurrent(nil, "")
	v.e.setActivity(Activity{State: Idle})
	if a := v.e.Activity(); a.State != Idle {
		t.Errorf("nothing due, the proxy down: %+v", a)
	}
}

// A person taken out of the configuration loses their wants, and their picks forget their
// last read: back again, their lists are read again, not skipped as unchanged.
func TestAPersonBackGetsTheirListsReadAgain(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Playlists = []map[string]any{spotifytest.Playlist("own", "Road trip", "anna", 1, false)}
	v.fake.Items["own"] = []map[string]any{item("t1", "One")}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{"own": "Road trip"})
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	people := v.e.Config.People
	v.e.Config.People = people[1:] // anna is gone
	v.e.pruneWants(ctx)
	if w, _ := v.e.Store.Wanted(ctx, "anna", "spotify", "own"); len(w) != 0 {
		t.Fatalf("wants of a person not configured: %d", len(w))
	}
	v.e.Config.People = people
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if w, _ := v.e.Store.Wanted(ctx, "anna", "spotify", "own"); len(w) != 1 {
		t.Errorf("back again, %d wanted; the list was skipped as unchanged", len(w))
	}
}

// One favourites file of two taken away leaves the files' favourites picked.
func TestAWatchedFavouritesFileGoneKeepsThePickWhileAnotherIsThere(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	watch := t.TempDir()
	v.e.Config.Providers.Files = &config.Files{Watch: watch}
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	_, _ = v.e.Store.SaveUpload(ctx, store.Upload{Person: "anna", Name: "Liked", Favourites: true,
		Tracks: []provider.Track{{ID: "u1", Title: "One", Artists: []string{"A"}}}})
	_ = v.e.Store.AddPick(ctx, "anna", "files", store.Favourites, "Favourites")
	_ = os.MkdirAll(filepath.Join(watch, "anna"), 0o750)
	file := filepath.Join(watch, "anna", "favourites.m3u")
	_ = os.WriteFile(file, []byte("#EXTM3U\n#EXTINF:200,Artist - Two\nb.mp3\n"), 0o600)
	_ = v.e.ScanWatched(ctx, v.anna)
	_ = os.Remove(file)
	if err := v.e.ScanWatched(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if picks, _ := v.e.Store.Picks(ctx, "anna"); len(picks) != 1 || picks[0].List != store.Favourites {
		t.Errorf("picks %+v", picks)
	}
}

// The worker's pause after a song, and after a chunk of them, is what Activity tells; with
// nothing due it is idle.
func TestTheWorkerPausesAndIdles(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	v := setup(t)
	v.e.Config.Queue.Pause, v.e.Config.Queue.Chunk, v.e.Config.Queue.ChunkPause =
		config.Duration(time.Minute), 2, config.Duration(time.Hour)
	v.fake.Liked = []map[string]any{
		{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")},
		{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t2", "Two", 200, "Artist")},
	}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_ = v.e.SyncPerson(ctx, v.anna)
	var seen []Activity
	v.e.Sleep = func(ctx context.Context, _ time.Duration) error {
		if ctx.Err() != nil {
			return ctx.Err() // the worker's wait after the store's error as it stops
		}
		seen = append(seen, v.e.Activity())
		return nil
	}
	done := make(chan struct{})
	go func() { v.e.worker(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for v.e.Activity().State != Idle && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if len(seen) != 2 || seen[0].State != Pausing || seen[0].Chunk || !seen[1].Chunk ||
		seen[1].Until.Sub(seen[0].Until) < 50*time.Minute {
		t.Errorf("pauses %+v: one between songs, then one after the chunk", seen)
	}
	if a := v.e.Activity(); a.State != Idle {
		t.Errorf("with nothing due: %+v", a)
	}
}

func TestASkipIsLoggedOnce(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	logs := &syncBuffer{}
	v.e.Log = slog.New(slog.NewTextHandler(logs, nil))
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	ben, _ := v.e.Config.Person("ben")
	if _, err := v.e.Store.DB().ExecContext(ctx, `DELETE FROM agreements WHERE person = 'ben'`); err != nil {
		t.Fatal(err)
	}
	id, _ := v.e.Store.SaveUpload(ctx, store.Upload{Person: "ben", Name: "x", Tracks: []provider.Track{
		{ID: "b1", Title: "One", Artists: []string{"A"}}, {ID: "b2", Title: "Two", Artists: []string{"A"}}}})
	_ = v.e.Store.AddPick(ctx, "ben", "files", strconv.FormatInt(id, 10), "x")
	_ = v.e.SyncPerson(ctx, ben)
	for range 3 {
		songs, _ := v.e.Store.SongsOf(ctx, "ben", []string{store.Waiting}, 10)
		for _, s := range songs {
			v.e.Fetch(ctx, s)
		}
	}
	if n := strings.Count(logs.String(), "waiting for the person's confirmation"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, logs)
	}
	// A song nobody's kept list wants (unticked meanwhile): logged once too.
	song, _ := v.e.Store.SongsOf(ctx, "ben", []string{store.Waiting}, 1)
	_ = v.e.Store.RemovePick(ctx, "ben", "files", strconv.FormatInt(id, 10))
	v.e.Fetch(ctx, song[0])
	v.e.Fetch(ctx, song[0])
	if n := strings.Count(logs.String(), "no kept list of a configured person wants it"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, logs)
	}
}

// A watched favourites file taken away takes the files' favourites with it: its pick is the
// provider's favourites, not the file's own id.
func TestAWatchedFavouritesFileGoneTakesItsPick(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	watch := t.TempDir()
	v.e.Config.Providers.Files = &config.Files{Watch: watch}
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	_ = os.MkdirAll(filepath.Join(watch, "anna"), 0o750)
	file := filepath.Join(watch, "anna", "favourites.m3u")
	_ = os.WriteFile(file, []byte("#EXTM3U\n#EXTINF:200,Artist - One\na.mp3\n"), 0o600)
	if err := v.e.ScanWatched(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if picks, _ := v.e.Store.Picks(ctx, "anna"); len(picks) != 1 || picks[0].List != store.Favourites {
		t.Fatalf("picks %+v", picks)
	}
	_ = os.Remove(file)
	if err := v.e.ScanWatched(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if picks, _ := v.e.Store.Picks(ctx, "anna"); len(picks) != 0 {
		t.Errorf("picks %+v after the favourites file went", picks)
	}
}
