// SPDX-License-Identifier: GPL-3.0-or-later

// Package navidrome speaks to Navidrome through the Subsonic API as one person (their user and
// password, sent as a salted token): finding songs, keeping playlists, starring.
package navidrome

import (
	"context"
	"crypto/md5" //nolint:gosec // the Subsonic API's token is md5(password + salt)
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// HTTPClient is the HTTP client for Navidrome's address: unix:/path for its Unix socket (no
// proxy, the socket alone), else an ordinary one, never through a proxy.
func HTTPClient(address string) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	if path, ok := strings.CutPrefix(address, "unix:"); ok {
		transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}
	}
	return &http.Client{Transport: transport, Timeout: 60 * time.Second}, nil
}

// base is the address requests go to: http://navidrome for a socket.
func (c *Client) base() string {
	if strings.HasPrefix(c.URL, "unix:") {
		return "http://navidrome"
	}
	return strings.TrimRight(c.URL, "/")
}

// Client is one person's connection to Navidrome.
type Client struct {
	URL      string
	User     string
	Password string
	HTTP     *http.Client
}

// Song is a song as Navidrome lists it.
type Song struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Duration int    `json:"duration"` // seconds
	Path     string `json:"path"`
}

// Playlist is a playlist of the person's.
type Playlist struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Comment   string `json:"comment"`
	Owner     string `json:"owner"`
	SongCount int    `json:"songCount"`
	Entry     []Song `json:"entry"`
}

// Error is an error the API answered with.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("navidrome: %s (code %d)", e.Message, e.Code) }

type envelope struct {
	Response struct {
		Status        string `json:"status"`
		Error         *Error `json:"error"`
		SearchResult3 struct {
			Song []Song `json:"song"`
		} `json:"searchResult3"`
		Playlists struct {
			Playlist []Playlist `json:"playlist"`
		} `json:"playlists"`
		Playlist Playlist `json:"playlist"`
		Starred2 struct {
			Song []Song `json:"song"`
		} `json:"starred2"`
	} `json:"subsonic-response"`
}

func (c *Client) call(ctx context.Context, method string, params url.Values) (*envelope, error) {
	saltBytes := make([]byte, 8)
	_, _ = rand.Read(saltBytes)
	salt := hex.EncodeToString(saltBytes)
	sum := md5.Sum([]byte(c.Password + salt)) //nolint:gosec // the protocol's
	form := url.Values{"u": {c.User}, "t": {hex.EncodeToString(sum[:])}, "s": {salt}, "v": {"1.16.1"},
		"c": {"navidrome-spool"}, "f": {"json"}}
	for k, vs := range params {
		form[k] = vs
	}
	// POST, so that a long list of song ids does not make a long address.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base()+"/rest/"+method,
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("navidrome %s: %w", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("navidrome %s: HTTP %d", method, resp.StatusCode)
	}
	var env envelope
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&env); err != nil {
		return nil, fmt.Errorf("navidrome %s: %w", method, err)
	}
	if env.Response.Status != "ok" {
		if env.Response.Error != nil {
			return nil, env.Response.Error
		}
		return nil, fmt.Errorf("navidrome %s: status %q", method, env.Response.Status)
	}
	return &env, nil
}

// Ping checks the address and the sign-in.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.call(ctx, "ping", nil)
	return err
}

// Search finds songs by words (title, artist, album).
func (c *Client) Search(ctx context.Context, query string, count int) ([]Song, error) {
	env, err := c.call(ctx, "search3", url.Values{"query": {query}, "songCount": {fmt.Sprint(count)},
		"artistCount": {"0"}, "albumCount": {"0"}})
	if err != nil {
		return nil, err
	}
	return env.Response.SearchResult3.Song, nil
}

// Playlists lists the person's playlists (and those others made public).
func (c *Client) Playlists(ctx context.Context) ([]Playlist, error) {
	env, err := c.call(ctx, "getPlaylists", nil)
	if err != nil {
		return nil, err
	}
	return env.Response.Playlists.Playlist, nil
}

// Playlist returns a playlist with its songs.
func (c *Client) Playlist(ctx context.Context, id string) (Playlist, error) {
	env, err := c.call(ctx, "getPlaylist", url.Values{"id": {id}})
	if err != nil {
		return Playlist{}, notFound(err)
	}
	return env.Response.Playlist, nil
}

// ErrNotFound is the API's "data not found" (code 70).
var ErrNotFound = errors.New("navidrome: not found")

// Create makes a playlist with the songs and returns its id.
func (c *Client) Create(ctx context.Context, name string, songs []string) (string, error) {
	env, err := c.call(ctx, "createPlaylist", url.Values{"name": {name}, "songId": songs})
	if err != nil {
		return "", err
	}
	if env.Response.Playlist.ID != "" {
		return env.Response.Playlist.ID, nil
	}
	// Subsonic before 1.14 answered without the playlist: find it by name.
	lists, err := c.Playlists(ctx)
	if err != nil {
		return "", err
	}
	for _, p := range lists {
		if p.Name == name && p.Owner == c.User {
			return p.ID, nil
		}
	}
	return "", errors.New("navidrome: the new playlist is not listed")
}

// Replace makes a playlist's songs exactly these, in order (createPlaylist with its id).
func (c *Client) Replace(ctx context.Context, id string, songs []string) error {
	_, err := c.call(ctx, "createPlaylist", url.Values{"playlistId": {id}, "songId": songs})
	return notFound(err)
}

// Describe sets a playlist's name and comment.
func (c *Client) Describe(ctx context.Context, id, name, comment string) error {
	_, err := c.call(ctx, "updatePlaylist", url.Values{"playlistId": {id}, "name": {name}, "comment": {comment}})
	return notFound(err)
}

// Starred lists the ids of the songs the person has starred.
func (c *Client) Starred(ctx context.Context) ([]string, error) {
	env, err := c.call(ctx, "getStarred2", nil)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(env.Response.Starred2.Song))
	for _, s := range env.Response.Starred2.Song {
		ids = append(ids, s.ID)
	}
	return ids, nil
}

// Star stars songs for the person.
func (c *Client) Star(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := c.call(ctx, "star", url.Values{"id": ids})
	return err
}

// Unstar takes the stars off.
func (c *Client) Unstar(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := c.call(ctx, "unstar", url.Values{"id": ids})
	return err
}

func notFound(err error) error {
	var e *Error
	if errors.As(err, &e) && e.Code == 70 {
		return ErrNotFound
	}
	return err
}
