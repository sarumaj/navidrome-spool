// SPDX-License-Identifier: GPL-3.0-or-later

// Package spotify reads a person's playlists and Liked Songs from the Spotify Web API, with
// the operator's own app (authorization code with PKCE, no secret). Since 2026 an app in
// development mode reads the items of the playlists a person owns or collaborates on only,
// and tracks one at a time (docs/design.md, Spotify).
package spotify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// Scopes are read-only: private and collaborative playlists, the library (Liked Songs).
const Scopes = "playlist-read-private playlist-read-collaborative user-library-read"

// Spotify is the provider. AccountsURL and APIURL are Spotify's unless a test sets them.
type Spotify struct {
	ClientID    string
	HTTP        *http.Client
	AccountsURL string
	APIURL      string
	// MaxRetries is how many times a request that got HTTP 429 is tried again.
	MaxRetries int
	// MaxWait is the longest Retry-After waited for; longer ones fail the request.
	MaxWait time.Duration
	now     func() time.Time
	sleep   func(context.Context, time.Duration) error
}

// New returns the provider with Spotify's addresses.
func New(clientID string, client *http.Client) *Spotify {
	return &Spotify{
		ClientID: clientID, HTTP: client,
		AccountsURL: "https://accounts.spotify.com", APIURL: "https://api.spotify.com/v1",
		MaxRetries: 3, MaxWait: time.Minute,
	}
}

var _ provider.OAuth = (*Spotify)(nil)

// Name is the provider's key.
func (s *Spotify) Name() string { return "spotify" }

// Display is the provider's name for people.
func (s *Spotify) Display() string { return "Spotify" }

// AuthURL is Spotify's sign-in page for this app.
func (s *Spotify) AuthURL(redirect, state, challenge string) string {
	q := url.Values{
		"client_id":             {s.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {redirect},
		"code_challenge_method": {"S256"},
		"code_challenge":        {challenge},
		"state":                 {state},
		"scope":                 {Scopes},
	}
	return s.AccountsURL + "/authorize?" + q.Encode()
}

// Exchange trades the callback's code for a token.
func (s *Spotify) Exchange(ctx context.Context, redirect, code, verifier string) (provider.Token, error) {
	return s.token(ctx, url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect},
		"client_id": {s.ClientID}, "code_verifier": {verifier},
	}, "")
}

func (s *Spotify) refresh(ctx context.Context, t provider.Token) (provider.Token, error) {
	return s.token(ctx, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {t.Refresh}, "client_id": {s.ClientID},
	}, t.Refresh)
}

// token posts to the token endpoint; a refresh may or may not hand out a new refresh token.
func (s *Spotify) token(ctx context.Context, form url.Values, oldRefresh string) (provider.Token, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.AccountsURL+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return provider.Token{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.HTTP.Do(req)
	if err != nil {
		return provider.Token{}, fmt.Errorf("spotify token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnauthorized {
		return provider.Token{}, provider.ErrSignIn
	}
	if resp.StatusCode != http.StatusOK {
		return provider.Token{}, fmt.Errorf("spotify token: HTTP %d", resp.StatusCode)
	}
	var body struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil || body.AccessToken == "" {
		return provider.Token{}, errors.New("spotify token: no access token in the answer")
	}
	t := provider.Token{Access: body.AccessToken, Refresh: body.RefreshToken, Expiry: s.clock().Add(time.Duration(body.ExpiresIn) * time.Second)}
	if t.Refresh == "" {
		t.Refresh = oldRefresh
	}
	return t, nil
}

func (s *Spotify) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Spotify) wait(ctx context.Context, d time.Duration) error {
	if s.sleep != nil {
		return s.sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// access returns a valid access token, refreshed (and saved) a minute before it ends.
func (s *Spotify) access(ctx context.Context, conn *provider.Conn) (string, error) {
	if conn.Token.Access != "" && s.clock().Add(time.Minute).Before(conn.Token.Expiry) {
		return conn.Token.Access, nil
	}
	if conn.Token.Refresh == "" {
		return "", provider.ErrSignIn
	}
	t, err := s.refresh(ctx, conn.Token)
	if err != nil {
		return "", err
	}
	conn.Token = t
	if conn.Save != nil {
		if err := conn.Save(ctx, t); err != nil {
			return "", fmt.Errorf("saving the refreshed token: %w", err)
		}
	}
	return t.Access, nil
}

// errForbidden is a 403 of the API: for a playlist's items, one the person may not read.
var errForbidden = errors.New("spotify: forbidden")

// get fetches an API address (absolute, or a path under APIURL) into out, waiting out 429s.
func (s *Spotify) get(ctx context.Context, conn *provider.Conn, address string, out any) error {
	if !strings.HasPrefix(address, "http") {
		address = s.APIURL + address
	} else if !strings.HasPrefix(address, s.APIURL+"/") {
		return fmt.Errorf("spotify: refusing to follow %q outside the API", address)
	}
	for attempt := 0; ; attempt++ {
		token, err := s.access(ctx, conn)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := s.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("spotify: %w", err)
		}
		switch {
		case resp.StatusCode == http.StatusOK:
			err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
			_ = resp.Body.Close()
			return err
		case resp.StatusCode == http.StatusTooManyRequests && attempt < s.MaxRetries:
			_ = resp.Body.Close()
			after, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			d := time.Duration(max(after, 1)) * time.Second
			if d > s.MaxWait {
				return fmt.Errorf("spotify: rate limited for %s", d)
			}
			if err := s.wait(ctx, d); err != nil {
				return err
			}
		case resp.StatusCode == http.StatusUnauthorized && attempt == 0:
			// The token ended early: refresh once.
			_ = resp.Body.Close()
			conn.Token.Access = ""
		case resp.StatusCode == http.StatusUnauthorized:
			_ = resp.Body.Close()
			return provider.ErrSignIn
		case resp.StatusCode == http.StatusForbidden:
			_ = resp.Body.Close()
			return errForbidden
		default:
			_ = resp.Body.Close()
			return fmt.Errorf("spotify: %s: HTTP %d", strings.SplitN(strings.TrimPrefix(address, s.APIURL), "?", 2)[0], resp.StatusCode)
		}
	}
}

type me struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

func (s *Spotify) me(ctx context.Context, conn *provider.Conn) (me, error) {
	var m me
	err := s.get(ctx, conn, "/me", &m)
	return m, err
}

// Account is the person's Spotify name, shown on their page.
func (s *Spotify) Account(ctx context.Context, conn *provider.Conn) (string, error) {
	m, err := s.me(ctx, conn)
	if err != nil {
		return "", err
	}
	if m.DisplayName != "" {
		return m.DisplayName, nil
	}
	return m.ID, nil
}

type page[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next"`
}

// all reads every page from the first address, at most limit items (a guard, not a rule).
func all[T any](ctx context.Context, s *Spotify, conn *provider.Conn, first string, limit int) ([]T, error) {
	var items []T
	for next := first; next != "" && len(items) < limit; {
		var p page[T]
		if err := s.get(ctx, conn, next, &p); err != nil {
			return nil, err
		}
		items = append(items, p.Items...)
		next = p.Next
	}
	return items, nil
}

const maxItems = 20000

type playlist struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	SnapshotID    string `json:"snapshot_id"`
	Collaborative bool   `json:"collaborative"`
	Owner         struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
	} `json:"owner"`
	// The count is "items" since 2026, "tracks" before.
	Items  *struct{ Total int } `json:"items"`
	Tracks *struct{ Total int } `json:"tracks"`
}

// Playlists lists the person's playlists, those they follow too, marked unreadable.
func (s *Spotify) Playlists(ctx context.Context, conn *provider.Conn) ([]provider.Playlist, error) {
	m, err := s.me(ctx, conn)
	if err != nil {
		return nil, err
	}
	raw, err := all[playlist](ctx, s, conn, "/me/playlists?limit=50", maxItems)
	if err != nil {
		return nil, err
	}
	out := make([]provider.Playlist, 0, len(raw))
	for _, p := range raw {
		if p.ID == "" {
			continue
		}
		owner := p.Owner.DisplayName
		if owner == "" {
			owner = p.Owner.ID
		}
		pl := provider.Playlist{ID: p.ID, Name: p.Name, Owner: owner, Version: p.SnapshotID, Readable: true}
		if p.Items != nil {
			pl.Total = p.Items.Total
		} else if p.Tracks != nil {
			pl.Total = p.Tracks.Total
		}
		if p.Owner.ID != m.ID && !p.Collaborative {
			pl.Readable = false
			pl.Why = "Spotify lets apps read only your own and collaborative playlists: copy it into a playlist of your own"
		}
		out = append(out, pl)
	}
	return out, nil
}

type track struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	DurationMS  int    `json:"duration_ms"`
	TrackNumber int    `json:"track_number"`
	DiscNumber  int    `json:"disc_number"`
	IsLocal     bool   `json:"is_local"`
	IsPlayable  *bool  `json:"is_playable"`
	Artists     []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artists"`
	Album struct {
		ID          string `json:"id"`
		TotalTracks int    `json:"total_tracks"`
		Name        string `json:"name"`
		ReleaseDate string `json:"release_date"`
		Artists     []struct {
			Name string `json:"name"`
		} `json:"artists"`
		Images []struct {
			URL   string `json:"url"`
			Width int    `json:"width"`
		} `json:"images"`
	} `json:"album"`
	ExternalIDs struct {
		ISRC string `json:"isrc"`
	} `json:"external_ids"`
	Restrictions *struct {
		Reason string `json:"reason"`
	} `json:"restrictions"`
}

type item struct {
	AddedAt time.Time `json:"added_at"`
	// The song is "item" since 2026, "track" before (and in /me/tracks).
	Item  *track `json:"item"`
	Track *track `json:"track"`
}

func (it item) convert() (provider.Track, bool) {
	t := it.Item
	if t == nil {
		t = it.Track
	}
	if t == nil {
		return provider.Track{Unavailable: "removed", AddedAt: it.AddedAt}, true
	}
	if t.Type != "" && t.Type != "track" {
		return provider.Track{}, false // podcast episodes are not songs
	}
	out := provider.Track{
		ID: t.ID, Title: t.Name, Album: t.Album.Name, TrackNumber: t.TrackNumber, DiscNumber: t.DiscNumber,
		Duration: time.Duration(t.DurationMS) * time.Millisecond, ReleaseDate: t.Album.ReleaseDate,
		ISRC: t.ExternalIDs.ISRC, AddedAt: it.AddedAt, AlbumID: t.Album.ID, TrackTotal: t.Album.TotalTracks,
	}
	for _, a := range t.Artists {
		out.Artists = append(out.Artists, a.Name)
		if a.ID != "" {
			out.ArtistIDs = append(out.ArtistIDs, a.ID)
		}
	}
	for _, a := range t.Album.Artists {
		out.AlbumArtists = append(out.AlbumArtists, a.Name)
	}
	width := 0
	for _, img := range t.Album.Images {
		if img.Width >= width {
			out.CoverURL, width = img.URL, img.Width
		}
	}
	switch {
	case t.IsLocal:
		out.Unavailable = "a local file"
	case t.ID == "":
		out.Unavailable = "removed"
	case t.Restrictions != nil && t.Restrictions.Reason != "":
		out.Unavailable = "restricted (" + t.Restrictions.Reason + ")"
	case t.IsPlayable != nil && !*t.IsPlayable:
		out.Unavailable = "not available in this market"
	}
	return out, true
}

func convertAll(items []item) []provider.Track {
	out := make([]provider.Track, 0, len(items))
	for _, it := range items {
		if t, ok := it.convert(); ok {
			out = append(out, t)
		}
	}
	return out
}

// ErrNotReadable is returned for a playlist whose items Spotify does not hand to apps.
var ErrNotReadable = errors.New("spotify does not let apps read this playlist")

// Items lists a playlist's songs in order. market=from_token makes unavailable rows say so.
func (s *Spotify) Items(ctx context.Context, conn *provider.Conn, playlistID string) ([]provider.Track, error) {
	items, err := all[item](ctx, s, conn, "/playlists/"+url.PathEscape(playlistID)+"/items?limit=50&market=from_token", maxItems)
	if errors.Is(err, errForbidden) {
		return nil, ErrNotReadable
	}
	if err != nil {
		return nil, err
	}
	return convertAll(items), nil
}

// Favourites lists the Liked Songs, newest first.
func (s *Spotify) Favourites(ctx context.Context, conn *provider.Conn) ([]provider.Track, error) {
	items, err := all[item](ctx, s, conn, "/me/tracks?limit=50&market=from_token", maxItems)
	if err != nil {
		return nil, err
	}
	return convertAll(items), nil
}

// ArtistImage is the address of the artist's largest picture, or "" when Spotify has none.
func (s *Spotify) ArtistImage(ctx context.Context, conn *provider.Conn, artistID string) (string, error) {
	var a struct {
		Images []struct {
			URL   string `json:"url"`
			Width int    `json:"width"`
		} `json:"images"`
	}
	if err := s.get(ctx, conn, "/artists/"+url.PathEscape(artistID), &a); err != nil {
		return "", err
	}
	best, width := "", -1
	for _, img := range a.Images {
		if img.Width > width {
			best, width = img.URL, img.Width
		}
	}
	return best, nil
}
