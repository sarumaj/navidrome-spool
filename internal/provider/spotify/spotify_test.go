// SPDX-License-Identifier: GPL-3.0-or-later

package spotify

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify/spotifytest"
)

func setup(t *testing.T) (*spotifytest.Fake, *Spotify, *provider.Conn) {
	t.Helper()
	f := spotifytest.New()
	t.Cleanup(f.Close)
	s := New(f.ClientID, http.DefaultClient)
	s.AccountsURL, s.APIURL = f.AccountsURL(), f.APIURL()
	s.sleep = func(context.Context, time.Duration) error { return nil }
	conn := &provider.Conn{Token: provider.Token{Access: f.Access, Refresh: f.Refresh, Expiry: time.Now().Add(time.Hour)}}
	return f, s, conn
}

func TestAuthURL(t *testing.T) {
	_, s, _ := setup(t)
	u := s.AuthURL("https://spool.example.org/connect/spotify/callback", "st", "ch")
	for _, want := range []string{"/authorize?", "code_challenge=ch", "code_challenge_method=S256", "state=st", "user-library-read", "redirect_uri=https%3A%2F%2Fspool.example.org"} {
		if !strings.Contains(u, want) {
			t.Errorf("%s lacks %s", u, want)
		}
	}
}

func TestPlaylistsMarkWhatAppsMayNotRead(t *testing.T) {
	f, s, conn := setup(t)
	f.Playlists = []map[string]any{
		spotifytest.Playlist("own", "Mine", "anna", 3, false),
		spotifytest.Playlist("collab", "Ours", "ben", 2, true),
		spotifytest.Playlist("followed", "Today's Hits", "spotify", 50, false),
	}
	list, err := s.Playlists(context.Background(), conn)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || !list[0].Readable || !list[1].Readable || list[2].Readable || list[2].Why == "" {
		t.Fatalf("%+v", list)
	}
	if list[0].Total != 3 || list[0].Version != "snap-own" {
		t.Errorf("%+v", list[0])
	}
}

func TestItemsPagesAndShapes(t *testing.T) {
	f, s, conn := setup(t)
	f.Items["own"] = []map[string]any{
		{"added_at": "2026-01-02T03:04:05Z", "item": spotifytest.Track("t1", "One", 200, "A", "B")},
		{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t2", "Two", 61, "C")},
		{"added_at": "2026-01-02T03:04:05Z", "item": map[string]any{"type": "episode", "id": "e1", "name": "Podcast"}},
		{"added_at": "2026-01-02T03:04:05Z", "item": map[string]any{"type": "track", "is_local": true, "name": "Home demo"}},
		{"added_at": "2026-01-02T03:04:05Z", "item": nil},
	}
	tracks, err := s.Items(context.Background(), conn, "own")
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != 4 {
		t.Fatalf("%d tracks: %+v", len(tracks), tracks)
	}
	one := tracks[0]
	if one.Title != "One" || strings.Join(one.Artists, ",") != "A,B" || one.ISRC != "ISRCt1" || one.Duration != 200*time.Second ||
		one.CoverURL != "https://i.example.org/big" || one.Unavailable != "" || one.AddedAt.Year() != 2026 {
		t.Errorf("%+v", one)
	}
	if tracks[1].Title != "Two" {
		t.Errorf("the old shape: %+v", tracks[1])
	}
	if tracks[2].Unavailable != "a local file" || tracks[3].Unavailable != "removed" {
		t.Errorf("unavailable rows: %+v %+v", tracks[2], tracks[3])
	}
	if _, err := s.Items(context.Background(), conn, "followed"); !errors.Is(err, ErrNotReadable) {
		t.Errorf("followed: %v", err)
	}
}

func TestRefreshIsSavedAndKeepsTheRefreshToken(t *testing.T) {
	f, s, conn := setup(t)
	conn.Token.Expiry = time.Now().Add(-time.Minute) // ended
	var saved []provider.Token
	conn.Save = func(_ context.Context, tok provider.Token) error { saved = append(saved, tok); return nil }
	if _, err := s.Account(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if f.Refreshes != 1 || len(saved) != 1 || saved[0].Access != f.Access || saved[0].Refresh != "refresh-1" {
		t.Fatalf("refreshes %d, saved %+v", f.Refreshes, saved)
	}
	f.RotateRefresh = true
	conn.Token.Expiry = time.Now()
	if _, err := s.Account(context.Background(), conn); err != nil {
		t.Fatal(err)
	}
	if saved[1].Refresh != f.Refresh || f.Refresh == "refresh-1" {
		t.Errorf("rotated refresh token not kept: %+v", saved[1])
	}
}

func TestRevokedSignIn(t *testing.T) {
	f, s, conn := setup(t)
	f.RefuseRefresh = true
	conn.Token.Expiry = time.Now()
	if _, err := s.Playlists(context.Background(), conn); !errors.Is(err, provider.ErrSignIn) {
		t.Fatalf("want ErrSignIn, got %v", err)
	}
}

func TestRateLimitIsWaitedOut(t *testing.T) {
	f, s, conn := setup(t)
	f.RateLimit = 2
	f.Liked = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "track": spotifytest.Track("t1", "One", 200, "A")}}
	tracks, err := s.Favourites(context.Background(), conn)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("%+v %v", tracks, err)
	}
	f.RateLimit = 10
	if _, err := s.Favourites(context.Background(), conn); err == nil {
		t.Fatal("a rate limit beyond the retries succeeded")
	}
}

func TestNextOutsideTheAPIIsRefused(t *testing.T) {
	_, s, conn := setup(t)
	var out any
	if err := s.get(context.Background(), conn, "https://elsewhere.example.org/v1/me", &out); err == nil {
		t.Fatal("followed a next address outside the API")
	}
}

func TestExchangeChecksTheVerifier(t *testing.T) {
	f, s, _ := setup(t)
	// The challenge of the verifier "v" (base64url of its SHA-256).
	const challenge = "TJRIXgwhrmxBzh3-e2v6zupato5AokdvUCCOUm9QYIA"
	if _, err := s.Exchange(context.Background(), "https://x", f.Code(challenge), "wrong"); !errors.Is(err, provider.ErrSignIn) {
		t.Fatalf("a wrong verifier: %v", err)
	}
	tok, err := s.Exchange(context.Background(), "https://x", f.Code(challenge), "v")
	if err != nil || tok.Access != f.Access || tok.Refresh != f.Refresh || time.Until(tok.Expiry) < 50*time.Minute {
		t.Fatalf("exchange: %+v %v", tok, err)
	}
}
