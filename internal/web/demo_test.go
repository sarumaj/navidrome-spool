//go:build demo

// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/engine"
	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/listenbrainz"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify/spotifytest"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// slowFinder stands in for the sources: one candidate, and a download of 15 seconds that
// reports its progress, then the test file.
type slowFinder struct{}

func (slowFinder) Find(_ context.Context, _ []string, t provider.Track) ([]match.Candidate, error) {
	return []match.Candidate{{Source: "youtube", ID: "demo", URL: "https://www.youtube.com/watch?v=dQw4w9WgXcQ", Title: t.Title, Score: 90}}, nil
}

func (slowFinder) Download(ctx context.Context, _ match.Candidate, dir string, _ int, progress func(float64)) (string, error) {
	for i := 1; i <= 15; i++ {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
		progress(float64(i) * 100 / 15)
	}
	b, err := os.ReadFile("../tags/testdata/sine.opus")
	if err != nil {
		return "", err
	}
	_ = os.MkdirAll(dir, 0o750)
	path := filepath.Join(dir, fmt.Sprintf("demo-%d.opus", time.Now().UnixNano()))
	return path, os.WriteFile(path, b, 0o600)
}

// TestDemo serves the web UI with demo data on :8080 (SPOOL_DEMO_SECONDS long), for screenshots
// and accessibility checks: go test -tags demo -run TestDemo ./internal/web
func TestDemo(t *testing.T) {
	ctx := context.Background()
	c, err := config.Parse([]byte(`
public_url: http://127.0.0.1:18080
listen: 0.0.0.0:8080
auth: { header: Remote-User, trusted_proxies: [0.0.0.0/0] }
providers: { spotify: { client_id: client }, listenbrainz: {} }
navidrome: { url: http://navidrome:4533 }
people: [{ name: anna, library: /tmp/anna, admin: true }, { name: ben, library: /tmp/ben }]
`))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "spool.db"))
	if err != nil {
		t.Fatal(err)
	}
	box, _ := secret.New("0123456789abcdef0123456789abcdef")
	fake := spotifytest.New()
	fake.PageSize = 50
	img := func(seed string) []map[string]any {
		return []map[string]any{{"url": "https://picsum.photos/seed/" + seed + "/300", "width": 300}}
	}
	fake.Playlists = []map[string]any{
		spotifytest.Playlist("road", "Road trip", "anna", 6, false),
		spotifytest.Playlist("focus", "Deep focus", "anna", 42, false),
		spotifytest.Playlist("party", "Saturday night", "ben", 18, true),
		spotifytest.Playlist("hits", "Today's Top Hits", "spotify", 50, false),
	}
	for i, seed := range []string{"road", "focus", "party", "hits"} {
		fake.Playlists[i]["images"] = img(seed)
	}
	track := func(id, title, artist string, s int) map[string]any {
		t := spotifytest.Track(id, title, s, artist)
		t["album"].(map[string]any)["images"] = img(id)
		return map[string]any{"added_at": "2026-11-02T10:00:00Z", "item": t}
	}
	fake.Items["road"] = []map[string]any{track("t1", "Golden Hour", "Example Band", 214), track("t2", "Long Way Home", "The Examples", 241),
		track("t3", "Open Road", "Anna & The Demos", 198), track("t4", "Neon Lights", "Example Band", 187), track("t5", "Coastline", "Demo Duo", 260),
		{"added_at": "2026-11-02T10:00:00Z", "item": map[string]any{"type": "track", "is_local": true, "name": "Home recording"}}}
	fake.Items["focus"] = []map[string]any{track("t6", "Quiet Morning", "Ambient Example", 300),
		track("t10", "Slow Tide", "Ambient Example", 280), track("t11", "Paper Boats", "Demo Duo", 230),
		track("t12", "Low Light", "Ambient Example", 310), track("t13", "Northern Sky", "The Examples", 250)}
	fake.Items["party"] = []map[string]any{track("t7", "Dance Floor", "The Examples", 200)}
	fake.Liked = []map[string]any{{"added_at": "2026-11-02T10:00:00Z", "track": fake.Items["road"][0]["item"]}}
	sp := spotify.New("client", http.DefaultClient)
	sp.AccountsURL, sp.APIURL = fake.AccountsURL(), fake.APIURL()
	providers := map[string]provider.Provider{"spotify": sp, "files": &files.Files{Store: db}, "listenbrainz": listenbrainz.New(http.DefaultClient)}
	eng := engine.New()
	eng.Config, eng.Store, eng.Box, eng.Providers = c, db, box, providers
	eng.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	eng.Navidrome = func(config.Person) (engine.Navidrome, error) { return nil, errors.New("no Navidrome in the demo") }
	if err := eng.SaveToken(ctx, "anna", "spotify", "Anna Example", provider.Token{Access: fake.Access, Refresh: fake.Refresh, Expiry: time.Now().Add(24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_ = db.Agree(ctx, "anna")
	_ = db.SetPicks(ctx, "anna", "spotify", map[string]string{"road": "Road trip", "focus": "Deep focus", store.Favourites: "Favourites"})
	anna, _ := c.Person("anna")
	_ = eng.SyncPerson(ctx, anna)
	// Songs in every state.
	states := map[string]string{"t1": store.Done, "t2": store.Done, "t3": store.Review, "t4": store.Waiting, "t5": store.Waiting, "t6": store.Failed}
	for id, st := range states {
		sid, _ := db.Resolve(ctx, "spotify", provider.Track{ID: id})
		song, _ := db.Song(ctx, sid)
		song.State = st
		switch st {
		case store.Done:
			song.Path, song.Owner, song.SourceURL = "Example Band/x.opus", "anna", "https://www.youtube.com/watch?v=dQw4w9WgXcQ"
		case store.Review:
			song.LastError = "no upload scored high enough"
			song.Candidates = []match.Candidate{
				{URL: "https://www.youtube.com/watch?v=jNQXAC9IVRw", Title: "Open Road (live in Example City)", Channel: "Anna & The Demos", Duration: 260 * time.Second, Score: 61},
				{URL: "https://www.youtube.com/watch?v=aqz-KE-bpKQ", Title: "Open Road - cover", Channel: "Some Singer", Duration: 199 * time.Second, Score: 48},
			}
		case store.Failed:
			song.Attempts, song.LastError = 5, "yt-dlp: ERROR: [youtube] x: Sign in to confirm you're not a bot"
		}
		if id == "t5" {
			song.NextTry, song.Attempts, song.LastError = time.Now().Add(40*time.Minute), 2, "yt-dlp: timed out after 10m0s"
		}
		_ = db.UpdateSong(ctx, song)
	}
	_, _ = db.SaveUpload(ctx, store.Upload{Person: "anna", Name: "Old mix", Tracks: []provider.Track{{ID: "x", Title: "Example"}}})
	_, _ = db.SaveUpload(ctx, store.Upload{Person: "anna", Name: "Liked songs (export)", Favourites: true, Tracks: []provider.Track{{ID: "y", Title: "Example"}}})
	_ = db.AddPick(ctx, "anna", "files", store.Favourites, "Favourites")
	_, _ = db.RecordSnapshot(ctx, store.Snapshot{Person: "anna", Provider: "spotify", List: "road", Name: "Road trip", Tracks: []provider.Track{{ID: "t9", Title: "Old Song"}, {ID: "t1", Title: "Golden Hour"}}})
	_ = eng.SyncPerson(ctx, anna)
	eng.Source = slowFinder{}
	eng.Config.Queue.Pause, eng.Config.Queue.ChunkPause = config.Duration(2*time.Second), config.Duration(2*time.Second)
	go eng.Run(ctx)
	s := &Server{Config: c, Store: db, Box: box, Providers: providers, Engine: eng, Log: eng.Log}
	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}
	seconds, _ := time.ParseDuration(os.Getenv("SPOOL_DEMO_SECONDS") + "s")
	if seconds == 0 {
		seconds = 10 * time.Minute
	}
	srv := &http.Server{Addr: ":8080", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Remote-User") == "" {
			r.Header.Set("Remote-User", "anna")
		}
		h.ServeHTTP(w, r)
	}), ReadHeaderTimeout: 5 * time.Second}
	go func() { time.Sleep(seconds); _ = srv.Close() }()
	_ = srv.ListenAndServe()
}
