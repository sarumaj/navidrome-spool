// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/navidrome"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify/spotifytest"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
	"git.ciepiela.org/dawid/navidrome-spool/internal/source"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
	"git.ciepiela.org/dawid/navidrome-spool/internal/tags"
)

// finder hands out one candidate per title, scored as given, and "downloads" the test file.
type finder struct {
	scores    map[string]float64
	failFirst bool
	proxyDown bool
	downloads int
}

func (f *finder) Find(_ context.Context, _ []string, t provider.Track) ([]match.Candidate, error) {
	if f.proxyDown {
		return nil, source.ErrProxy
	}
	score, ok := f.scores[t.Title]
	if !ok {
		score = 90
	}
	id := strings.ReplaceAll(strings.ToLower(t.Title), " ", "-")
	return []match.Candidate{
		{Source: "youtube", ID: id + "-a", URL: "https://www.youtube.com/watch?v=" + id + "-a", Title: t.Title, Score: score},
		{Source: "youtube", ID: id + "-b", URL: "https://www.youtube.com/watch?v=" + id + "-b", Title: t.Title, Score: score - 1},
	}, nil
}

func (f *finder) Download(_ context.Context, c match.Candidate, dir string, _ int, progress func(float64)) (string, error) {
	if progress != nil {
		progress(50)
	}
	if f.failFirst && strings.HasSuffix(c.ID, "-a") {
		return "", source.ErrSource
	}
	f.downloads++
	b, err := os.ReadFile("../tags/testdata/sine.opus")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	path := filepath.Join(dir, c.ID+".opus")
	return path, os.WriteFile(path, b, 0o600)
}

// nd is an in-memory Navidrome: Scan lists the libraries' files as its songs.
type nd struct {
	mu        sync.Mutex
	songs     []navidrome.Song
	playlists map[string]*navidrome.Playlist
	starred   map[string]bool
	next      int
}

func newND() *nd { return &nd{playlists: map[string]*navidrome.Playlist{}, starred: map[string]bool{}} }

func (n *nd) Scan(t *testing.T, libraries ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.songs = nil
	for _, lib := range libraries {
		_ = filepath.WalkDir(lib, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".opus") || strings.Contains(path, "/.spool/") {
				return nil
			}
			c, err := tags.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			rel, _ := filepath.Rel(lib, path)
			n.songs = append(n.songs, navidrome.Song{ID: "nd-" + c.Get("SPOOL_SPOTIFY_TRACK_ID"), Title: c.Get("TITLE"), Artist: c.Get("ARTIST"), Duration: 1, Path: rel})
			return nil
		})
	}
}

func (n *nd) Search(_ context.Context, query string, _ int) ([]navidrome.Song, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []navidrome.Song
	for _, s := range n.songs {
		if strings.Contains(strings.ToLower(query), strings.ToLower(s.Title)) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (n *nd) Playlists(context.Context) ([]navidrome.Playlist, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []navidrome.Playlist
	for _, p := range n.playlists {
		out = append(out, *p)
	}
	return out, nil
}

func (n *nd) Playlist(_ context.Context, id string) (navidrome.Playlist, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	p, ok := n.playlists[id]
	if !ok {
		return navidrome.Playlist{}, navidrome.ErrNotFound
	}
	return *p, nil
}

func (n *nd) set(id string, songs []string) {
	p := n.playlists[id]
	p.Entry = nil
	for _, s := range songs {
		p.Entry = append(p.Entry, navidrome.Song{ID: s})
	}
}

func (n *nd) Create(_ context.Context, name string, songs []string) (string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.next++
	id := "pl-" + string(rune('0'+n.next))
	n.playlists[id] = &navidrome.Playlist{ID: id, Name: name, Owner: "anna"}
	n.set(id, songs)
	return id, nil
}

func (n *nd) Replace(_ context.Context, id string, songs []string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.playlists[id]; !ok {
		return navidrome.ErrNotFound
	}
	n.set(id, songs)
	return nil
}

func (n *nd) Describe(_ context.Context, id, name, comment string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.playlists[id].Name, n.playlists[id].Comment = name, comment
	return nil
}

func (n *nd) Starred(context.Context) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for id := range n.starred {
		out = append(out, id)
	}
	return out, nil
}

func (n *nd) Star(_ context.Context, ids ...string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, id := range ids {
		n.starred[id] = true
	}
	return nil
}

func (n *nd) Unstar(_ context.Context, ids ...string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, id := range ids {
		delete(n.starred, id)
	}
	return nil
}

type env struct {
	e      *Engine
	fake   *spotifytest.Fake
	nd     *nd
	finder *finder
	anna   config.Person
}

func setup(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	c, err := config.Parse([]byte(`
public_url: https://spool.example.org
auth: { header: Remote-User, trusted_proxies: [unix] }
providers: { spotify: { client_id: client } }
navidrome: { url: http://navidrome:4533 }
people: [{ name: anna, library: ` + dir + `/anna }, { name: ben, library: ` + dir + `/ben }]
`))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), filepath.Join(dir, "spool.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	box, _ := secret.New(strings.Repeat("k", 32))
	fake := spotifytest.New()
	t.Cleanup(fake.Close)
	sp := spotify.New("client", http.DefaultClient)
	sp.AccountsURL, sp.APIURL = fake.AccountsURL(), fake.APIURL()
	n := newND()
	f := &finder{scores: map[string]float64{}}
	e := New()
	e.Config, e.Store, e.Box, e.Providers, e.Source = c, db, box, map[string]provider.Provider{"spotify": sp}, f
	e.Navidrome = func(config.Person) (Navidrome, error) { return n, nil }
	e.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	e.Sleep = func(context.Context, time.Duration) error { return nil }
	anna, _ := c.Person("anna")
	_ = db.Agree(context.Background(), "anna")
	_ = db.Agree(context.Background(), "ben")
	if err := e.SaveToken(context.Background(), "anna", "spotify", "Anna", provider.Token{Access: fake.Access, Refresh: fake.Refresh, Expiry: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return &env{e: e, fake: fake, nd: n, finder: f, anna: anna}
}

func item(id, title string) map[string]any {
	return map[string]any{"added_at": "2026-01-02T03:04:05Z", "item": spotifytest.Track(id, title, 200, "Artist")}
}

// drain fetches every waiting song.
func (v *env) drain(t *testing.T) {
	t.Helper()
	for i := 0; i < 20; i++ {
		song, err := v.e.Store.NextWaiting(context.Background())
		if errors.Is(err, store.ErrNotFound) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		v.e.Fetch(context.Background(), song)
	}
	t.Fatal("the queue does not end")
}

func TestSyncFetchAndNavidrome(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Playlists = []map[string]any{spotifytest.Playlist("own", "Road trip", "anna", 2, false)}
	v.fake.Items["own"] = []map[string]any{item("t1", "One"), item("t2", "Two"), item("t1", "One")}
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t2", "Two", 200, "Artist")}}
	if err := v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{"own": "Road trip", store.Favourites: "Favourites"}); err != nil {
		t.Fatal(err)
	}
	// The person's own star on another song, which spool must leave alone.
	v.nd.starred["nd-mine"] = true

	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if counts, _ := v.e.Store.Counts(ctx, "anna"); counts[store.Waiting] != 2 {
		t.Fatalf("counts %v", counts)
	}
	v.drain(t)
	if v.finder.downloads != 2 {
		t.Errorf("%d downloads, want 2 (one song in two lists is fetched once)", v.finder.downloads)
	}
	file := filepath.Join(v.anna.Library, "Artist/Artist - One (album) (2020)/Artist - One (album) (2020) - 01 - One.opus")
	c, err := tags.Read(file)
	if err != nil {
		t.Fatal(err)
	}
	if c.Get("TITLE") != "One" || c.Get("SPOOL_SPOTIFY_TRACK_ID") != "t1" || c.Get("ISRC") != "ISRCT1" || c.Get("ALBUM") != "One (album)" {
		t.Errorf("tags %v", c)
	}
	if entries, _ := os.ReadDir(filepath.Join(v.anna.Library, ".spool/tmp")); len(entries) != 0 {
		t.Errorf("staging left %d files", len(entries))
	}

	// Navidrome has not scanned yet: nothing is made, the songs are pending.
	if pending, err := v.e.Reconcile(ctx, v.anna); err != nil || pending != 3 {
		t.Fatalf("before the scan: pending %d, %v", pending, err)
	}
	if len(v.nd.playlists) != 0 {
		t.Fatal("an empty playlist was made")
	}
	v.nd.Scan(t, v.anna.Library)
	if pending, err := v.e.Reconcile(ctx, v.anna); err != nil || pending != 0 {
		t.Fatalf("after the scan: pending %d, %v", pending, err)
	}
	// The playlist, and the favourites' own.
	if len(v.nd.playlists) != 2 {
		t.Fatalf("%d playlists", len(v.nd.playlists))
	}
	for _, p := range v.nd.playlists {
		switch p.Name {
		case "Road trip":
			if len(p.Entry) != 2 || p.Entry[0].ID != "nd-t1" || !strings.HasPrefix(p.Comment, "navidrome-spool spotify:own") {
				t.Errorf("playlist %+v", p)
			}
		case "Favourites (Spotify)":
			if len(p.Entry) != 1 || p.Entry[0].ID != "nd-t2" {
				t.Errorf("favourites' playlist %+v", p)
			}
		default:
			t.Errorf("playlist %q", p.Name)
		}
	}
	if !v.nd.starred["nd-t2"] || v.nd.starred["nd-t1"] {
		t.Errorf("stars %v", v.nd.starred)
	}

	// Unliked at Spotify, reordered playlist: the star goes, the person's own stays.
	v.fake.Liked = nil
	v.fake.Items["own"] = []map[string]any{item("t2", "Two"), item("t1", "One")}
	v.fake.Playlists[0]["snapshot_id"] = "snap-2"
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if v.nd.starred["nd-t2"] || !v.nd.starred["nd-mine"] {
		t.Errorf("stars after unliking: %v", v.nd.starred)
	}
	for _, p := range v.nd.playlists {
		switch {
		case p.Name == "Road trip" && (len(p.Entry) == 0 || p.Entry[0].ID != "nd-t2"):
			t.Errorf("not reordered: %+v", p.Entry)
		case p.Name == "Favourites (Spotify)" && len(p.Entry) != 0:
			t.Errorf("the favourites' playlist kept the unliked song: %+v", p.Entry)
		}
	}
}

func TestReviewWhenNothingScoresHighEnough(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t9", "Obscure", 200, "Artist")}}
	v.finder.scores["Obscure"] = 40
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	v.drain(t)
	songs, _ := v.e.Store.SongsOf(ctx, "anna", []string{store.Review}, 10)
	if len(songs) != 1 || len(songs[0].Candidates) != 2 || v.finder.downloads != 0 {
		t.Fatalf("%+v, %d downloads", songs, v.finder.downloads)
	}
}

func TestNextCandidateAndProxy(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_ = v.e.SyncPerson(ctx, v.anna)
	song, _ := v.e.Store.NextWaiting(ctx)

	v.finder.proxyDown = true
	v.e.Fetch(ctx, song)
	if v.e.ProxyUp.Load() {
		t.Error("the proxy counts as up")
	}
	if s, _ := v.e.Store.Song(ctx, song.ID); s.Attempts != 0 || s.State != store.Waiting {
		t.Errorf("a proxy failure counted against the song: %+v", s)
	}

	v.finder.proxyDown, v.finder.failFirst = false, true
	v.e.Fetch(ctx, song)
	s, _ := v.e.Store.Song(ctx, song.ID)
	if s.State != store.Done || !strings.HasSuffix(s.SourceURL, "-b") || !v.e.ProxyUp.Load() {
		t.Errorf("%+v", s)
	}
}

func TestAdoptTaggedFiles(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	dir := filepath.Join(v.anna.Library, "Artist", "Artist - Album (2020)")
	_ = os.MkdirAll(dir, 0o750)
	b, _ := os.ReadFile("../tags/testdata/sine.opus")
	path := filepath.Join(dir, "Artist - Album (2020) - 01 - Kept.opus")
	_ = os.WriteFile(path, b, 0o600)
	c := tags.Comments{}
	c.Set("TITLE", "Kept")
	c.Set("ARTIST", "Artist")
	c.Set("SPOOL_SPOTIFY_TRACK_ID", "tk1")
	if err := tags.Write(path, c); err != nil {
		t.Fatal(err)
	}
	if err := v.e.Adopt(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("tk1", "Kept", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_ = v.e.SyncPerson(ctx, v.anna)
	if _, err := v.e.Store.NextWaiting(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Error("an adopted song waits to be fetched again")
	}
}

func TestAdoptsAPlaylistByName(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.nd.playlists["old"] = &navidrome.Playlist{ID: "old", Name: "Road trip", Owner: "anna"}
	v.fake.Playlists = []map[string]any{spotifytest.Playlist("own", "Road trip", "anna", 1, false)}
	v.fake.Items["own"] = []map[string]any{item("t1", "One")}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{"own": "Road trip"})
	_ = v.e.SyncPerson(ctx, v.anna)
	v.drain(t)
	v.nd.Scan(t, v.anna.Library)
	if _, err := v.e.Reconcile(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if len(v.nd.playlists) != 1 || len(v.nd.playlists["old"].Entry) != 1 {
		t.Errorf("%+v", v.nd.playlists)
	}
}

func TestUploadedFileAndAdoptByAnyProvider(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	_, tracks, err := files.Parse("x.m3u", strings.NewReader("#EXTINF:200,Artist - Uploaded\nsong.mp3\n"))
	if err != nil {
		t.Fatal(err)
	}
	id, err := v.e.Store.SaveUpload(ctx, store.Upload{Person: "anna", Name: "From a file", Tracks: tracks})
	if err != nil {
		t.Fatal(err)
	}
	_ = v.e.Store.AddPick(ctx, "anna", "files", strconv.FormatInt(id, 10), "From a file")
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	v.drain(t)
	songs, _ := v.e.Store.SongsOf(ctx, "anna", []string{store.Done}, 10)
	if len(songs) != 1 {
		t.Fatalf("%+v", songs)
	}
	path := filepath.Join(v.anna.Library, songs[0].Path)
	c, err := tags.Read(path)
	if err != nil || c.Get("SPOOL_FILES_TRACK_ID") != "artist - uploaded" {
		t.Fatalf("%v %v", c, err)
	}
	// A new database finds it again by its tag.
	other := setup(t)
	if err := os.MkdirAll(filepath.Dir(filepath.Join(other.anna.Library, songs[0].Path)), 0o750); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	_ = os.WriteFile(filepath.Join(other.anna.Library, songs[0].Path), b, 0o600)
	if err := other.e.Adopt(ctx, other.anna); err != nil {
		t.Fatal(err)
	}
	if known, err := other.e.Store.Resolve(ctx, "files", provider.Track{ID: "artist - uploaded"}); err != nil {
		t.Fatal(err)
	} else if s, _ := other.e.Store.Song(ctx, known); s.State != store.Done {
		t.Errorf("not adopted: %+v", s)
	}
}

func TestSnapshotsCopiesAndTheWatchedFolder(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	shared := false
	v.e.Config.Library.Shared = &shared
	watch := t.TempDir()
	v.e.Config.Providers.Files = &config.Files{Watch: watch}
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	ben, _ := v.e.Config.Person("ben")

	// Anna likes a song on Spotify; Ben has it in a file in the watched folder.
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_ = os.MkdirAll(filepath.Join(watch, "ben"), 0o750)
	_ = os.WriteFile(filepath.Join(watch, "ben", "Mix.csv"), []byte("Track URI,Track Name,Artist Name(s),Album Name,ISRC,Track Duration (ms)\nspotify:track:t1,One,Artist,One (album),ISRCT1,200000\n"), 0o600)
	if err := v.e.SyncPerson(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if err := v.e.SyncPerson(ctx, ben); err != nil {
		t.Fatal(err)
	}
	if picks, _ := v.e.Store.Picks(ctx, "ben"); len(picks) != 1 || picks[0].Name != "Mix" {
		t.Fatalf("the watched file was not picked: %+v", picks)
	}
	v.drain(t)
	if v.finder.downloads != 1 {
		t.Fatalf("%d downloads: one song (by ISRC) for both", v.finder.downloads)
	}
	song, _ := v.e.Store.SongsOf(ctx, "ben", []string{store.Done}, 1)
	annas := filepath.Join(v.anna.Library, song[0].Path)
	bens := filepath.Join(ben.Library, song[0].Path)
	a, errA := os.Stat(annas)
	b, errB := os.Stat(bens)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Fatalf("ben's copy is not a hard link of anna's: %v %v", errA, errB)
	}

	// Each finds their own copy in Navidrome.
	v.nd.Scan(t, v.anna.Library)
	if _, err := v.e.Reconcile(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	copies, _ := v.e.Store.Copies(ctx, song[0].ID)
	if copies["ben"].Path != song[0].Path {
		t.Fatalf("copies: %+v", copies)
	}

	// The list's history: one snapshot, and another once it changed.
	v.fake.Liked = append(v.fake.Liked, map[string]any{"added_at": "2026-01-03T03:04:05Z", "track": spotifytest.Track("t2", "Two", 100, "Artist")})
	_ = v.e.SyncPerson(ctx, v.anna)
	_ = v.e.SyncPerson(ctx, v.anna)
	if snaps, _ := v.e.Store.Snapshots(ctx, "anna", "spotify", store.Favourites); len(snaps) != 2 || len(snaps[0].Tracks) != 2 {
		t.Fatalf("%d snapshots", len(snaps))
	}

	// The watched file removed: its upload and pick go.
	_ = os.Remove(filepath.Join(watch, "ben", "Mix.csv"))
	_ = v.e.SyncPerson(ctx, ben)
	if picks, _ := v.e.Store.Picks(ctx, "ben"); len(picks) != 0 {
		t.Errorf("the pick stayed: %+v", picks)
	}
}

func TestFavouritesOfTwoProvidersStayStarred(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_, tracks, _ := files.Parse("x.m3u", strings.NewReader("#EXTINF:200,Artist - Two\na.mp3\n"))
	_, _ = v.e.Store.SaveUpload(ctx, store.Upload{Person: "anna", Name: "Loved", Favourites: true, Tracks: tracks})
	_ = v.e.Store.AddPick(ctx, "anna", "files", store.Favourites, "Favourites")
	_ = v.e.SyncPerson(ctx, v.anna)
	v.drain(t)
	v.nd.Scan(t, v.anna.Library)
	for range 3 {
		if _, err := v.e.Reconcile(ctx, v.anna); err != nil {
			t.Fatal(err)
		}
	}
	if len(v.nd.starred) != 2 {
		t.Fatalf("stars %v: both providers' favourites", v.nd.starred)
	}
}

func TestStarsNavidromeLostAreSetAgain(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_ = v.e.SyncPerson(ctx, v.anna)
	v.drain(t)
	v.nd.Scan(t, v.anna.Library)
	if _, err := v.e.Reconcile(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if len(v.nd.starred) != 1 {
		t.Fatalf("stars %v", v.nd.starred)
	}
	// Navidrome loses its stars (a new database); spool still remembers having set them.
	v.nd.starred = map[string]bool{}
	if _, err := v.e.Reconcile(ctx, v.anna); err != nil {
		t.Fatal(err)
	}
	if len(v.nd.starred) != 1 {
		t.Errorf("stars %v: the lost star is set again", v.nd.starred)
	}
}

func TestFavouritesHaveAPlaylistNamedAfterTheProvider(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_ = v.e.SyncPerson(ctx, v.anna)
	v.drain(t)
	v.nd.Scan(t, v.anna.Library)
	for range 2 {
		if _, err := v.e.Reconcile(ctx, v.anna); err != nil {
			t.Fatal(err)
		}
	}
	if len(v.nd.playlists) != 1 {
		t.Fatalf("playlists %v: one for the favourites", v.nd.playlists)
	}
	for _, p := range v.nd.playlists {
		if p.Name != "Favourites (Spotify)" || len(p.Entry) != 1 {
			t.Errorf("playlist %q with %d songs", p.Name, len(p.Entry))
		}
	}
	if len(v.nd.starred) != 1 {
		t.Errorf("stars %v: the favourites are starred too", v.nd.starred)
	}
}

func TestASongNobodyWantsDoesNotHoldTheQueue(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	v.fake.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "Artist")}}
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{store.Favourites: "Favourites"})
	_ = v.e.SyncPerson(ctx, v.anna)
	song, err := v.e.Store.NextWaiting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Unticked: the song is nobody's list's any more, and the queue is empty.
	_ = v.e.Store.SetPicks(ctx, "anna", "spotify", map[string]string{})
	if _, err := v.e.Store.NextWaiting(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("an unwanted song is next: %v", err)
	}
	// And Fetch on such a song moves it out of the way instead of returning it at once.
	v.e.Fetch(ctx, song)
	if s, _ := v.e.Store.Song(ctx, song.ID); !s.NextTry.After(time.Now()) {
		t.Errorf("next try %v", s.NextTry)
	}
}

func TestAWatchedFileThatDoesNotReadKeepsItsPlaylist(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	watch := t.TempDir()
	v.e.Config.Providers.Files = &config.Files{Watch: watch}
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	_ = os.MkdirAll(filepath.Join(watch, "anna"), 0o750)
	file := filepath.Join(watch, "anna", "Mix.m3u")
	_ = os.WriteFile(file, []byte("#EXTINF:200,Artist - One\na.mp3\n"), 0o600)
	_ = v.e.ScanWatched(ctx, v.anna)
	_ = os.WriteFile(file, []byte("#EXTM3U\n"), 0o600) // half written: no songs
	if err := v.e.ScanWatched(ctx, v.anna); err == nil {
		t.Error("no error for a file that does not read")
	}
	if picks, _ := v.e.Store.Picks(ctx, "anna"); len(picks) != 1 {
		t.Errorf("the playlist went: %+v", picks)
	}
}

func TestNothingIsFetchedBeforeTheConfirmation(t *testing.T) {
	ctx := context.Background()
	v := setup(t)
	_, _ = v.e.Store.SaveUpload(ctx, store.Upload{Person: "ben", Name: "x", Tracks: []provider.Track{{ID: "b1", Title: "Ben's song", Artists: []string{"A"}}}})
	ben, _ := v.e.Config.Person("ben")
	// Ben's confirmation taken back (the setup gave it): his songs wait.
	_ = v.e.Store.Agree(ctx, "ben")
	if _, err := v.e.Store.DB().ExecContext(ctx, `DELETE FROM agreements WHERE person = 'ben'`); err != nil {
		t.Fatal(err)
	}
	v.e.Providers["files"] = &files.Files{Store: v.e.Store}
	ups, _ := v.e.Store.Uploads(ctx, "ben", false)
	_ = v.e.Store.AddPick(ctx, "ben", "files", strconv.FormatInt(ups[0].ID, 10), "x")
	_ = v.e.SyncPerson(ctx, ben)
	song, _ := v.e.Store.NextWaiting(ctx)
	v.e.Fetch(ctx, song)
	if v.finder.downloads != 0 {
		t.Fatal("fetched before the confirmation")
	}
	if s, _ := v.e.Store.Song(ctx, song.ID); !strings.Contains(s.LastError, "confirmation") || !s.NextTry.After(time.Now()) {
		t.Fatalf("%+v", s)
	}
	_ = v.e.Store.Agree(ctx, "ben")
	_ = v.e.Store.Release(ctx, "ben")
	v.drain(t)
	if v.finder.downloads != 1 {
		t.Errorf("%d downloads after the confirmation", v.finder.downloads)
	}
}
