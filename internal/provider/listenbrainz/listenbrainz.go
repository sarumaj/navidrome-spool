// SPDX-License-Identifier: GPL-3.0-or-later

// Package listenbrainz reads a person's loved recordings and playlists from ListenBrainz: their
// user name, and their user token for private playlists (listenbrainz.org, settings). Songs are
// MusicBrainz recordings; spool asks MusicBrainz for the rest (docs/design.md, ListenBrainz).
package listenbrainz

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// ListenBrainz is the provider; APIURL is ListenBrainz's unless a test sets it.
type ListenBrainz struct {
	HTTP   *http.Client
	APIURL string
}

// New returns the provider with ListenBrainz's address.
func New(client *http.Client) *ListenBrainz {
	return &ListenBrainz{HTTP: client, APIURL: "https://api.listenbrainz.org"}
}

var _ provider.Form = (*ListenBrainz)(nil)

// Name is the provider's key.
func (l *ListenBrainz) Name() string { return "listenbrainz" }

// Display is its name for people.
func (l *ListenBrainz) Display() string { return "ListenBrainz" }

// Fields are the user name and, for private playlists, the user token.
func (l *ListenBrainz) Fields() []provider.Field {
	return []provider.Field{
		{Name: "user", Label: "ListenBrainz user name"},
		{Name: "token", Label: "User token", Help: "Only for private playlists: listenbrainz.org, Settings, User token.", Secret: true, Optional: true},
	}
}

func (l *ListenBrainz) headers(conn *provider.Conn) map[string]string {
	if conn.Token.Access == "" {
		return nil
	}
	return map[string]string{"Authorization": "Token " + conn.Token.Access}
}

// Connect checks the user exists (and the token belongs to them).
func (l *ListenBrainz) Connect(ctx context.Context, values map[string]string) (provider.Token, error) {
	user := strings.TrimSpace(values["user"])
	if user == "" {
		return provider.Token{}, &provider.ErrInput{Message: "Enter your ListenBrainz user name."}
	}
	tok := provider.Token{User: user, Access: strings.TrimSpace(values["token"])}
	if tok.Access != "" {
		var v struct {
			Valid    bool   `json:"valid"`
			UserName string `json:"user_name"`
		}
		err := provider.GetJSON(ctx, l.HTTP, l.APIURL+"/1/validate-token", map[string]string{"Authorization": "Token " + tok.Access}, &v)
		if err != nil && !errors.Is(err, provider.ErrSignIn) {
			return provider.Token{}, err
		}
		if !v.Valid || !strings.EqualFold(v.UserName, user) {
			return provider.Token{}, &provider.ErrInput{Message: "ListenBrainz does not know this token as " + user + "'s."}
		}
	}
	var out any
	err := provider.GetJSON(ctx, l.HTTP, l.APIURL+"/1/user/"+url.PathEscape(user)+"/playlists?count=1", l.headers(&provider.Conn{Token: tok}), &out)
	if errors.Is(err, provider.ErrNotFound) {
		return provider.Token{}, &provider.ErrInput{Message: "ListenBrainz has no user " + user + "."}
	}
	return tok, err
}

// Account is the user name.
func (l *ListenBrainz) Account(_ context.Context, conn *provider.Conn) (string, error) {
	return conn.Token.User, nil
}

type jspf struct {
	Playlist struct {
		Identifier string `json:"identifier"`
		Title      string `json:"title"`
		Creator    string `json:"creator"`
		Date       string `json:"date"`
		Extension  map[string]struct {
			LastModified string `json:"last_modified_at"`
		} `json:"extension"`
		Track []struct {
			Title      string   `json:"title"`
			Creator    string   `json:"creator"`
			Album      string   `json:"album"`
			Duration   int      `json:"duration"` // ms
			Identifier []string `json:"identifier"`
		} `json:"track"`
	} `json:"playlist"`
}

func mbidOf(identifier string) string {
	if i := strings.LastIndex(strings.TrimRight(identifier, "/"), "/"); i >= 0 {
		return strings.TrimRight(identifier, "/")[i+1:]
	}
	return identifier
}

// Playlists lists the person's playlists and those ListenBrainz made for them (weekly jams,
// exploration).
func (l *ListenBrainz) Playlists(ctx context.Context, conn *provider.Conn) ([]provider.Playlist, error) {
	var out []provider.Playlist
	for _, kind := range []string{"playlists", "playlists/createdfor"} {
		for offset := 0; offset < 1000; offset += 100 {
			var body struct {
				Playlists []jspf `json:"playlists"`
			}
			address := fmt.Sprintf("%s/1/user/%s/%s?count=100&offset=%d", l.APIURL, url.PathEscape(conn.Token.User), kind, offset)
			if err := provider.GetJSON(ctx, l.HTTP, address, l.headers(conn), &body); err != nil {
				return nil, err
			}
			for _, p := range body.Playlists {
				version := p.Playlist.Date
				for _, ext := range p.Playlist.Extension {
					if ext.LastModified != "" {
						version = ext.LastModified
					}
				}
				out = append(out, provider.Playlist{ID: mbidOf(p.Playlist.Identifier), Name: p.Playlist.Title,
					Owner: p.Playlist.Creator, Version: version, Readable: true})
			}
			if len(body.Playlists) < 100 {
				break
			}
		}
	}
	return out, nil
}

// Items lists a playlist's recordings.
func (l *ListenBrainz) Items(ctx context.Context, conn *provider.Conn, playlistID string) ([]provider.Track, error) {
	var p jspf
	if err := provider.GetJSON(ctx, l.HTTP, l.APIURL+"/1/playlist/"+url.PathEscape(playlistID), l.headers(conn), &p); err != nil {
		return nil, err
	}
	out := make([]provider.Track, 0, len(p.Playlist.Track))
	for _, t := range p.Playlist.Track {
		tr := provider.Track{Title: t.Title, Album: t.Album, Duration: time.Duration(t.Duration) * time.Millisecond}
		if t.Creator != "" {
			tr.Artists = []string{t.Creator}
		}
		for _, id := range t.Identifier {
			if strings.Contains(id, "/recording/") {
				tr.MBID = mbidOf(id)
			}
		}
		tr.ID = tr.MBID
		if tr.ID == "" {
			tr.ID = strings.ToLower(t.Creator + " - " + t.Title)
		}
		out = append(out, tr)
	}
	return out, nil
}

// Favourites lists the loved recordings, newest first.
func (l *ListenBrainz) Favourites(ctx context.Context, conn *provider.Conn) ([]provider.Track, error) {
	var out []provider.Track
	for offset := 0; offset < 50000; offset += 1000 {
		var body struct {
			Feedback []struct {
				Created       int64  `json:"created"`
				RecordingMBID string `json:"recording_mbid"`
				RecordingMSID string `json:"recording_msid"`
				Metadata      *struct {
					ArtistName  string `json:"artist_name"`
					TrackName   string `json:"track_name"`
					ReleaseName string `json:"release_name"`
				} `json:"track_metadata"`
			} `json:"feedback"`
		}
		address := fmt.Sprintf("%s/1/feedback/user/%s/get-feedback?score=1&count=1000&offset=%d&metadata=true", l.APIURL, url.PathEscape(conn.Token.User), offset)
		if err := provider.GetJSON(ctx, l.HTTP, address, nil, &body); err != nil {
			return nil, err
		}
		for _, f := range body.Feedback {
			tr := provider.Track{MBID: f.RecordingMBID, AddedAt: time.Unix(f.Created, 0).UTC()}
			if f.Metadata != nil {
				tr.Title, tr.Album = f.Metadata.TrackName, f.Metadata.ReleaseName
				if f.Metadata.ArtistName != "" {
					tr.Artists = []string{f.Metadata.ArtistName}
				}
			}
			tr.ID = tr.MBID
			if tr.ID == "" {
				tr.ID = f.RecordingMSID
			}
			if tr.Title == "" && tr.MBID == "" {
				tr.Unavailable = "no title or MusicBrainz id"
			}
			out = append(out, tr)
		}
		if len(body.Feedback) < 1000 {
			break
		}
	}
	return out, nil
}
