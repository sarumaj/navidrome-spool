// SPDX-License-Identifier: GPL-3.0-or-later

// Package tidal reads a person's playlists and favourite tracks from TIDAL's API
// (openapi.tidal.com/v2, JSON:API), with the operator's own app: authorization code with PKCE
// (login.tidal.com), scopes playlists.read, collection.read and user.read. Built against TIDAL's
// published OpenAPI description (1.10.281); docs/design.md, TIDAL.
package tidal

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/oauth"
)

// Scopes are read-only.
const Scopes = "playlists.read collection.read user.read"

// batch is how many tracks one /tracks request asks for.
const batch = 20

// Tidal is the provider; LoginURL, AuthURL and APIURL are TIDAL's unless a test sets them.
type Tidal struct {
	ClientID     string
	ClientSecret string
	HTTP         *http.Client
	LoginURL     string
	TokenURL     string
	APIURL       string
}

// New returns the provider with TIDAL's addresses.
func New(clientID, clientSecret string, client *http.Client) *Tidal {
	return &Tidal{ClientID: clientID, ClientSecret: clientSecret, HTTP: client,
		LoginURL: "https://login.tidal.com/authorize", TokenURL: "https://auth.tidal.com/v1/oauth2/token",
		APIURL: "https://openapi.tidal.com/v2"}
}

var _ provider.OAuth = (*Tidal)(nil)

// Name is the provider's key.
func (t *Tidal) Name() string { return "tidal" }

// Display is its name for people.
func (t *Tidal) Display() string { return "TIDAL" }

func (t *Tidal) pkce() *oauth.PKCE {
	return &oauth.PKCE{Name: "tidal", AuthorizeURL: t.LoginURL, TokenURL: t.TokenURL, ClientID: t.ClientID,
		ClientSecret: t.ClientSecret, Scopes: Scopes, HTTP: t.HTTP}
}

// AuthURL is TIDAL's sign-in page.
func (t *Tidal) AuthURL(redirect, state, challenge string) string {
	return t.pkce().AuthURL(redirect, state, challenge)
}

// Exchange trades the callback's code for a token.
func (t *Tidal) Exchange(ctx context.Context, redirect, code, verifier string) (provider.Token, error) {
	return t.pkce().Exchange(ctx, redirect, code, verifier)
}

// resource is a JSON:API resource object.
type resource struct {
	ID            string                     `json:"id"`
	Type          string                     `json:"type"`
	Attributes    json.RawMessage            `json:"attributes"`
	Relationships map[string]json.RawMessage `json:"relationships"`
	Meta          struct {
		AddedAt time.Time `json:"addedAt"`
	} `json:"meta"`
}

type document struct {
	Data     json.RawMessage `json:"data"`
	Included []resource      `json:"included"`
	Links    struct {
		Next string `json:"next"`
	} `json:"links"`
}

// get fetches an address (a path under APIURL, or a links.next) into a document.
func (t *Tidal) get(ctx context.Context, conn *provider.Conn, address string) (*document, error) {
	if !strings.HasPrefix(address, "http") {
		address = t.APIURL + address
	} else if !strings.HasPrefix(address, t.APIURL+"/") {
		return nil, fmt.Errorf("tidal: refusing to follow %q outside the API", address)
	}
	for attempt := 0; ; attempt++ {
		token, err := t.pkce().Access(ctx, conn)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/vnd.api+json")
		resp, err := t.HTTP.Do(req)
		if err != nil {
			return nil, fmt.Errorf("tidal: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK:
			var d document
			if err := json.Unmarshal(body, &d); err != nil {
				return nil, fmt.Errorf("tidal: %w", err)
			}
			return &d, nil
		case resp.StatusCode == http.StatusTooManyRequests && attempt < 3:
			wait, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(max(wait, 1)) * time.Second):
			}
		case resp.StatusCode == http.StatusUnauthorized && attempt == 0:
			conn.Token.Access = ""
		case resp.StatusCode == http.StatusUnauthorized:
			return nil, provider.ErrSignIn
		default:
			return nil, fmt.Errorf("tidal: %s: HTTP %d", strings.SplitN(strings.TrimPrefix(address, t.APIURL), "?", 2)[0], resp.StatusCode)
		}
	}
}

type user struct {
	id, name, country string
}

func (t *Tidal) me(ctx context.Context, conn *provider.Conn) (user, error) {
	d, err := t.get(ctx, conn, "/users/me")
	if err != nil {
		return user{}, err
	}
	var r resource
	if err := json.Unmarshal(d.Data, &r); err != nil {
		return user{}, err
	}
	var a struct {
		Username, FirstName, Country string
	}
	_ = json.Unmarshal(r.Attributes, &a)
	name := strings.TrimSpace(a.FirstName)
	if name == "" {
		name = a.Username
	}
	if a.Country == "" {
		a.Country = "US"
	}
	return user{id: r.ID, name: name, country: a.Country}, nil
}

// Account is the person's TIDAL name.
func (t *Tidal) Account(ctx context.Context, conn *provider.Conn) (string, error) {
	u, err := t.me(ctx, conn)
	return u.name, err
}

// Playlists lists the playlists the person owns.
func (t *Tidal) Playlists(ctx context.Context, conn *provider.Conn) ([]provider.Playlist, error) {
	u, err := t.me(ctx, conn)
	if err != nil {
		return nil, err
	}
	var out []provider.Playlist
	next := "/playlists?" + url.Values{"filter[owners.id]": {u.id}, "countryCode": {u.country}}.Encode()
	for pages := 0; next != "" && pages < 100; pages++ {
		d, err := t.get(ctx, conn, next)
		if err != nil {
			return nil, err
		}
		var rs []resource
		if err := json.Unmarshal(d.Data, &rs); err != nil {
			return nil, err
		}
		for _, r := range rs {
			var a struct {
				Name           string `json:"name"`
				NumberOfItems  int    `json:"numberOfItems"`
				LastModifiedAt string `json:"lastModifiedAt"`
			}
			_ = json.Unmarshal(r.Attributes, &a)
			out = append(out, provider.Playlist{ID: r.ID, Name: a.Name, Owner: u.name, Version: a.LastModifiedAt, Total: a.NumberOfItems, Readable: true})
		}
		next = d.Links.Next
	}
	return out, nil
}

// Items lists a playlist's tracks in order (videos left out).
func (t *Tidal) Items(ctx context.Context, conn *provider.Conn, playlistID string) ([]provider.Track, error) {
	u, err := t.me(ctx, conn)
	if err != nil {
		return nil, err
	}
	return t.collect(ctx, conn, u, "/playlists/"+url.PathEscape(playlistID)+"/relationships/items?countryCode="+url.QueryEscape(u.country))
}

// Favourites lists the person's favourite tracks.
func (t *Tidal) Favourites(ctx context.Context, conn *provider.Conn) ([]provider.Track, error) {
	u, err := t.me(ctx, conn)
	if err != nil {
		return nil, err
	}
	return t.collect(ctx, conn, u, "/userCollectionTracks/me/relationships/items")
}

// collect reads a relationship's identifiers page by page, then the tracks in batches.
func (t *Tidal) collect(ctx context.Context, conn *provider.Conn, u user, first string) ([]provider.Track, error) {
	type ref struct {
		id    string
		added time.Time
	}
	var refs []ref
	for next, pages := first, 0; next != "" && pages < 1000; pages++ {
		d, err := t.get(ctx, conn, next)
		if err != nil {
			return nil, err
		}
		var rs []resource
		if err := json.Unmarshal(d.Data, &rs); err != nil {
			return nil, err
		}
		for _, r := range rs {
			if r.Type == "tracks" {
				refs = append(refs, ref{r.ID, r.Meta.AddedAt})
			}
		}
		next = d.Links.Next
	}
	tracks := map[string]provider.Track{}
	for i := 0; i < len(refs); i += batch {
		q := url.Values{"countryCode": {u.country}, "include": {"albums,artists"}}
		for _, r := range refs[i:min(i+batch, len(refs))] {
			q.Add("filter[id]", r.id)
		}
		d, err := t.get(ctx, conn, "/tracks?"+q.Encode())
		if err != nil {
			return nil, err
		}
		got, err := convert(d)
		if err != nil {
			return nil, err
		}
		for _, tr := range got {
			tracks[tr.ID] = tr
		}
	}
	out := make([]provider.Track, 0, len(refs))
	for _, r := range refs {
		tr, ok := tracks[r.id]
		if !ok {
			tr = provider.Track{ID: r.id, Unavailable: "not available"}
		}
		tr.AddedAt = r.added
		out = append(out, tr)
	}
	return out, nil
}

type rel struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

// convert turns a /tracks document with its included albums and artists into tracks.
func convert(d *document) ([]provider.Track, error) {
	var rs []resource
	if err := json.Unmarshal(d.Data, &rs); err != nil {
		return nil, err
	}
	albums, artists := map[string]resource{}, map[string]string{}
	for _, inc := range d.Included {
		switch inc.Type {
		case "albums":
			albums[inc.ID] = inc
		case "artists":
			var a struct{ Name string }
			_ = json.Unmarshal(inc.Attributes, &a)
			artists[inc.ID] = a.Name
		}
	}
	var out []provider.Track
	for _, r := range rs {
		var a struct {
			Title, Version, ISRC, Duration string
		}
		var raw struct {
			Title        string   `json:"title"`
			Version      string   `json:"version"`
			ISRC         string   `json:"isrc"`
			Duration     string   `json:"duration"`
			Availability []string `json:"availability"`
		}
		_ = json.Unmarshal(r.Attributes, &raw)
		a.Title, a.Version, a.ISRC, a.Duration = raw.Title, raw.Version, raw.ISRC, raw.Duration
		tr := provider.Track{ID: r.ID, Title: a.Title, ISRC: a.ISRC, Duration: ParseDuration(a.Duration)}
		if a.Version != "" && !strings.Contains(strings.ToLower(a.Title), strings.ToLower(a.Version)) {
			tr.Title += " (" + a.Version + ")"
		}
		var ar rel
		_ = json.Unmarshal(r.Relationships["artists"], &ar)
		for _, x := range ar.Data {
			if name := artists[x.ID]; name != "" {
				tr.Artists = append(tr.Artists, name)
				tr.ArtistIDs = append(tr.ArtistIDs, x.ID)
			}
		}
		var al rel
		_ = json.Unmarshal(r.Relationships["albums"], &al)
		if len(al.Data) > 0 {
			if album, ok := albums[al.Data[0].ID]; ok {
				var aa struct {
					Title         string `json:"title"`
					ReleaseDate   string `json:"releaseDate"`
					NumberOfItems int    `json:"numberOfItems"`
				}
				_ = json.Unmarshal(album.Attributes, &aa)
				tr.Album, tr.ReleaseDate, tr.AlbumID, tr.TrackTotal = aa.Title, aa.ReleaseDate, album.ID, aa.NumberOfItems
			}
		}
		out = append(out, tr)
	}
	return out, nil
}

var isoDuration = regexp.MustCompile(`^PT(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?$`)

// ParseDuration reads an ISO 8601 duration as TIDAL writes them (PT3M20S); 0 when it is not one.
func ParseDuration(s string) time.Duration {
	m := isoDuration.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec, _ := strconv.ParseFloat(m[3], 64)
	return time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute + time.Duration(sec*float64(time.Second))
}
