// SPDX-License-Identifier: GPL-3.0-or-later

// Package provider is the interface every streaming provider implements (docs/design.md,
// Providers): where a person's playlists and favourites come from. Providers are read-only.
package provider

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"
)

// Track is a provider-neutral song as a provider lists it.
type Track struct {
	ID           string // the provider's id
	Title        string
	Artists      []string
	Album        string
	AlbumArtists []string
	TrackNumber  int
	DiscNumber   int
	DiscTotal    int // 0 when unknown
	TrackTotal   int // 0 when unknown
	// Album and artist ids at the provider, for album and artist lookups.
	AlbumID     string
	ArtistIDs   []string
	Duration    time.Duration
	ReleaseDate string // as the provider gives it: YYYY, YYYY-MM or YYYY-MM-DD
	ISRC        string
	MBID        string // the MusicBrainz recording id, when the provider has it
	CoverURL    string
	AddedAt     time.Time
	// Unavailable says why the row has no song to fetch ("local file", "removed", ...); empty
	// for a song.
	Unavailable string
}

// Playlist is a playlist as a provider lists it.
type Playlist struct {
	ID      string
	Name    string
	Owner   string
	Version string // changes when the playlist does (Spotify's snapshot id)
	Total   int
	Image   string // its cover's address (https), when the provider has one
	// Readable is false when the provider will not hand out its items (Spotify: playlists the
	// person neither owns nor collaborates on); Why tells the person.
	Readable bool
	Why      string
}

// Token is what a connection holds: an OAuth sign-in (Access, Refresh, Expiry), or a profile
// (User, and Access for a user token where the provider has one).
type Token struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expiry  time.Time `json:"expiry"`
	User    string    `json:"user,omitempty"`
}

// Conn is a person's connection to a provider. Save is called with a new token whenever the
// provider refreshed it, so that it is kept.
type Conn struct {
	Person string
	Token  Token
	Save   func(context.Context, Token) error
}

// ErrSignIn means the provider refused the connection's tokens: the person signs in again.
var ErrSignIn = errors.New("the provider refused the sign-in; connect again")

// Provider reads a person's playlists and favourites.
type Provider interface {
	Name() string    // "spotify"
	Display() string // "Spotify"
	Account(ctx context.Context, conn *Conn) (string, error)
	Playlists(ctx context.Context, conn *Conn) ([]Playlist, error)
	Items(ctx context.Context, conn *Conn, playlistID string) ([]Track, error)
	Favourites(ctx context.Context, conn *Conn) ([]Track, error)
}

// OAuth is a provider whose connection is an OAuth sign-in with PKCE.
type OAuth interface {
	Provider
	// AuthURL is where the person signs in; redirect is spool's callback address.
	AuthURL(redirect, state, challenge string) string
	// Exchange trades the callback's code for a token.
	Exchange(ctx context.Context, redirect, code, verifier string) (Token, error)
}

// Field is one field of a provider's connect form.
type Field struct {
	Name, Label, Help string
	Secret            bool // a password field, never shown again
	Optional          bool
}

// Form is a provider whose connection is a form (a profile name, a user token): no OAuth.
type Form interface {
	Provider
	Fields() []Field
	// Connect checks the values (asking the provider) and returns the connection's token.
	Connect(ctx context.Context, values map[string]string) (Token, error)
}

// Builtin is a provider every person has without connecting (files they upload).
type Builtin interface {
	Provider
	Builtin()
}

// ErrInput is a connect form's value the provider does not accept; its text is for the person.
type ErrInput struct{ Message string }

func (e *ErrInput) Error() string { return e.Message }

// ArtistImager is a provider that has artists' pictures.
type ArtistImager interface {
	ArtistImage(ctx context.Context, conn *Conn, artistID string) (string, error)
}

// Client is an HTTP client through the proxy (empty: directly).
func Client(proxy string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}, nil
}
