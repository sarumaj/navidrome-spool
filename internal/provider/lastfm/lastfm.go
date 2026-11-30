// SPDX-License-Identifier: GPL-3.0-or-later

// Package lastfm reads a person's loved tracks from Last.fm, by their user name, with the
// operator's API key (last.fm/api/account/create). Last.fm has no playlists in its API.
package lastfm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// LastFM is the provider; APIURL is Last.fm's unless a test sets it.
type LastFM struct {
	APIKey string
	HTTP   *http.Client
	APIURL string
}

// New returns the provider with Last.fm's address.
func New(apiKey string, client *http.Client) *LastFM {
	return &LastFM{APIKey: apiKey, HTTP: client, APIURL: "https://ws.audioscrobbler.com/2.0/"}
}

var _ provider.Form = (*LastFM)(nil)

// Name is the provider's key.
func (l *LastFM) Name() string { return "lastfm" }

// Display is its name for people.
func (l *LastFM) Display() string { return "Last.fm" }

// Fields is the user name.
func (l *LastFM) Fields() []provider.Field {
	return []provider.Field{{Name: "user", Label: "Last.fm user name"}}
}

type apiError struct {
	Error   int    `json:"error"`
	Message string `json:"message"`
}

func (l *LastFM) call(ctx context.Context, method string, params url.Values, out any) error {
	params.Set("method", method)
	params.Set("api_key", l.APIKey)
	params.Set("format", "json")
	return provider.GetJSON(ctx, l.HTTP, l.APIURL+"?"+params.Encode(), nil, out)
}

// Connect checks the user exists.
func (l *LastFM) Connect(ctx context.Context, values map[string]string) (provider.Token, error) {
	user := strings.TrimSpace(values["user"])
	if user == "" {
		return provider.Token{}, &provider.ErrInput{Message: "Enter your Last.fm user name."}
	}
	var body struct {
		apiError
		User struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	err := l.call(ctx, "user.getinfo", url.Values{"user": {user}}, &body)
	if errors.Is(err, provider.ErrNotFound) || body.Error == 6 {
		return provider.Token{}, &provider.ErrInput{Message: "Last.fm has no user " + user + "."}
	}
	if err != nil {
		return provider.Token{}, err
	}
	if body.Error != 0 {
		return provider.Token{}, fmt.Errorf("last.fm: %s", body.Message)
	}
	return provider.Token{User: body.User.Name}, nil
}

// Account is the user name.
func (l *LastFM) Account(_ context.Context, conn *provider.Conn) (string, error) {
	return conn.Token.User, nil
}

// Playlists: Last.fm's API has none.
func (l *LastFM) Playlists(context.Context, *provider.Conn) ([]provider.Playlist, error) {
	return nil, nil
}

// Items: Last.fm's API has no playlists.
func (l *LastFM) Items(context.Context, *provider.Conn, string) ([]provider.Track, error) {
	return nil, provider.ErrNotFound
}

// Favourites lists the loved tracks, newest first.
func (l *LastFM) Favourites(ctx context.Context, conn *provider.Conn) ([]provider.Track, error) {
	var out []provider.Track
	for page, pages := 1, 1; page <= pages && page <= 250; page++ {
		var body struct {
			apiError
			Loved struct {
				Track []struct {
					Name   string `json:"name"`
					MBID   string `json:"mbid"`
					URL    string `json:"url"`
					Artist struct {
						Name string `json:"name"`
					} `json:"artist"`
					Date struct {
						UTS string `json:"uts"`
					} `json:"date"`
				} `json:"track"`
				Attr struct {
					TotalPages string `json:"totalPages"`
				} `json:"@attr"`
			} `json:"lovedtracks"`
		}
		if err := l.call(ctx, "user.getlovedtracks", url.Values{"user": {conn.Token.User}, "limit": {"200"}, "page": {strconv.Itoa(page)}}, &body); err != nil {
			return nil, err
		}
		if body.Error != 0 {
			return nil, fmt.Errorf("last.fm: %s", body.Message)
		}
		pages, _ = strconv.Atoi(body.Loved.Attr.TotalPages)
		for _, t := range body.Loved.Track {
			uts, _ := strconv.ParseInt(t.Date.UTS, 10, 64)
			tr := provider.Track{Title: t.Name, Artists: []string{t.Artist.Name}, MBID: t.MBID, AddedAt: time.Unix(uts, 0).UTC()}
			tr.ID = t.MBID
			if tr.ID == "" {
				tr.ID = strings.ToLower(t.Artist.Name + " - " + t.Name)
			}
			out = append(out, tr)
		}
	}
	return out, nil
}
