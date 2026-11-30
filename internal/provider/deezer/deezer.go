// SPDX-License-Identifier: GPL-3.0-or-later

// Package deezer reads a public Deezer profile's playlists and favourite tracks, without a token
// (Deezer has registered no new apps since mid-2025, so there is no sign-in): the person gives
// their profile's number or link. Private playlists stay out of reach (docs/design.md, Deezer).
package deezer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// Deezer is the provider; APIURL is Deezer's unless a test sets it.
type Deezer struct {
	HTTP   *http.Client
	APIURL string
	// pause keeps below Deezer's 50 requests in 5 seconds.
	pause time.Duration
	// looked are the tracks read one by one (the favourites' ISRCs), for the process's life.
	looked sync.Map
}

// New returns the provider with Deezer's address.
func New(client *http.Client) *Deezer {
	return &Deezer{HTTP: client, APIURL: "https://api.deezer.com", pause: 120 * time.Millisecond}
}

var _ provider.Form = (*Deezer)(nil)

// Name is the provider's key.
func (d *Deezer) Name() string { return "deezer" }

// Display is its name for people.
func (d *Deezer) Display() string { return "Deezer" }

// Fields is the profile.
func (d *Deezer) Fields() []provider.Field {
	return []provider.Field{{Name: "profile", Label: "Your Deezer profile's link or number",
		Help: "deezer.com, your profile: the address ends in /profile/<number>. Your playlists must be public."}}
}

var profileNumber = regexp.MustCompile(`(?:profile/)?(\d{3,})/?$`)

type apiError struct {
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
		Code    int    `json:"code"`
	} `json:"error"`
}

func (e apiError) err() error {
	if e.Error == nil {
		return nil
	}
	if e.Error.Code == 800 {
		return provider.ErrNotFound
	}
	if e.Error.Code == 4 {
		return fmt.Errorf("deezer: too many requests")
	}
	return fmt.Errorf("deezer: %s (%d)", e.Error.Message, e.Error.Code)
}

func (d *Deezer) get(ctx context.Context, address string, out interface{ err() error }) error {
	if !strings.HasPrefix(address, "http") {
		address = d.APIURL + address
	} else if !strings.HasPrefix(address, d.APIURL+"/") {
		return fmt.Errorf("deezer: refusing to follow %q outside the API", address)
	}
	for attempt := 0; ; attempt++ {
		if d.pause > 0 {
			time.Sleep(d.pause)
		}
		if err := provider.GetJSON(ctx, d.HTTP, address, nil, out); err != nil {
			return err
		}
		err := out.err()
		if err != nil && strings.Contains(err.Error(), "too many") && attempt < 3 {
			time.Sleep(5 * time.Second)
			continue
		}
		return err
	}
}

// Connect checks the profile exists and is public.
func (d *Deezer) Connect(ctx context.Context, values map[string]string) (provider.Token, error) {
	m := profileNumber.FindStringSubmatch(strings.TrimSpace(values["profile"]))
	if m == nil {
		return provider.Token{}, &provider.ErrInput{Message: "Paste your Deezer profile's link (…/profile/<number>) or its number."}
	}
	var u struct {
		apiError
		Name string `json:"name"`
	}
	if err := d.get(ctx, "/user/"+m[1], &u); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return provider.Token{}, &provider.ErrInput{Message: "Deezer has no public profile " + m[1] + "."}
		}
		return provider.Token{}, err
	}
	return provider.Token{User: m[1], Access: u.Name}, nil
}

// Account is the profile's name.
func (d *Deezer) Account(_ context.Context, conn *provider.Conn) (string, error) {
	if conn.Token.Access != "" {
		return conn.Token.Access, nil
	}
	return conn.Token.User, nil
}

type list[T any] struct {
	apiError
	Data []T    `json:"data"`
	Next string `json:"next"`
}

// Playlists lists the profile's public playlists (its own and those it loved).
func (d *Deezer) Playlists(ctx context.Context, conn *provider.Conn) ([]provider.Playlist, error) {
	var out []provider.Playlist
	for next, n := "/user/"+url.PathEscape(conn.Token.User)+"/playlists?limit=100", 0; next != "" && n < 50; n++ {
		var page list[struct {
			ID       int64  `json:"id"`
			Title    string `json:"title"`
			Tracks   int    `json:"nb_tracks"`
			Checksum string `json:"checksum"`
			Loved    bool   `json:"is_loved_track"`
			Picture  string `json:"picture_medium"`
			Creator  struct {
				ID   int64  `json:"id"`
				Name string `json:"name"`
			} `json:"creator"`
		}]
		if err := d.get(ctx, next, &page); err != nil {
			return nil, err
		}
		for _, p := range page.Data {
			if p.Loved {
				continue // the favourites, read as such
			}
			out = append(out, provider.Playlist{ID: strconv.FormatInt(p.ID, 10), Name: p.Title, Owner: p.Creator.Name,
				Version: p.Checksum, Total: p.Tracks, Readable: true, Image: p.Picture})
		}
		next = page.Next
	}
	return out, nil
}

type track struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Duration int    `json:"duration"`
	ISRC     string `json:"isrc"`
	Readable *bool  `json:"readable"`
	TimeAdd  int64  `json:"time_add"`
	Artist   struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
	Album struct {
		ID       int64  `json:"id"`
		Title    string `json:"title"`
		CoverXL  string `json:"cover_xl"`
		Released string `json:"release_date"`
	} `json:"album"`
	Position    int    `json:"track_position"`
	Disk        int    `json:"disk_number"`
	ReleaseDate string `json:"release_date"`
}

func (t track) convert() provider.Track {
	tr := provider.Track{ID: strconv.FormatInt(t.ID, 10), Title: t.Title, Artists: []string{t.Artist.Name},
		Album: t.Album.Title, AlbumID: strconv.FormatInt(t.Album.ID, 10), ArtistIDs: []string{strconv.FormatInt(t.Artist.ID, 10)},
		Duration: time.Duration(t.Duration) * time.Second, ISRC: t.ISRC, CoverURL: t.Album.CoverXL,
		TrackNumber: t.Position, DiscNumber: t.Disk, ReleaseDate: t.ReleaseDate}
	if tr.ReleaseDate == "" {
		tr.ReleaseDate = t.Album.Released
	}
	if t.TimeAdd > 0 {
		tr.AddedAt = time.Unix(t.TimeAdd, 0).UTC()
	}
	if t.Readable != nil && !*t.Readable {
		tr.Unavailable = "not available at Deezer"
	}
	return tr
}

func (d *Deezer) tracks(ctx context.Context, first string, lookup bool) ([]provider.Track, error) {
	var out []provider.Track
	for next, n := first, 0; next != "" && n < 200; n++ {
		var page list[track]
		if err := d.get(ctx, next, &page); err != nil {
			return nil, err
		}
		for _, t := range page.Data {
			if lookup && t.ISRC == "" {
				// The favourites lack the ISRC and track numbers: the track's own page has them.
				if cached, ok := d.looked.Load(t.ID); ok {
					added := t.TimeAdd
					t = cached.(track)
					t.TimeAdd = added
				} else {
					var full struct {
						apiError
						track
					}
					if err := d.get(ctx, "/track/"+strconv.FormatInt(t.ID, 10), &full); err == nil {
						full.TimeAdd = t.TimeAdd
						t = full.track
						d.looked.Store(t.ID, t)
					}
				}
			}
			out = append(out, t.convert())
		}
		next = page.Next
	}
	return out, nil
}

// Items lists a public playlist's tracks.
func (d *Deezer) Items(ctx context.Context, _ *provider.Conn, playlistID string) ([]provider.Track, error) {
	return d.tracks(ctx, "/playlist/"+url.PathEscape(playlistID)+"/tracks?limit=100", false)
}

// Favourites lists the profile's favourite tracks.
func (d *Deezer) Favourites(ctx context.Context, conn *provider.Conn) ([]provider.Track, error) {
	return d.tracks(ctx, "/user/"+url.PathEscape(conn.Token.User)+"/tracks?limit=100", true)
}
