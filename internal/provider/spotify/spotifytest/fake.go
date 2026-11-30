// SPDX-License-Identifier: GPL-3.0-or-later

// Package spotifytest is a stand-in for Spotify's accounts service and Web API, in the shapes
// Spotify documents, for the tests of the provider and of the web UI.
package spotifytest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

// Fake is the stand-in. Its fields are the account's data and what the test wants to happen.
type Fake struct {
	Server *httptest.Server
	mu     sync.Mutex

	ClientID string
	// Challenges maps an authorization code to the PKCE challenge it was issued for.
	Challenges map[string]string
	// Access is the access token that is valid now; Refresh the refresh token.
	Access, Refresh string
	// RotateRefresh makes a refresh hand out a new refresh token.
	RotateRefresh bool
	// RefuseRefresh makes every refresh fail (the person revoked the app).
	RefuseRefresh bool
	// RateLimit answers this many API requests with 429 first.
	RateLimit int
	// PageSize is how many items a page holds (Spotify's 50, small in tests).
	PageSize int

	UserID    string
	Playlists []map[string]any
	Items     map[string][]map[string]any // by playlist id; a missing one answers 403
	Liked     []map[string]any
	Refreshes int
}

// New starts the stand-in.
func New() *Fake {
	f := &Fake{ClientID: "client", Challenges: map[string]string{}, Access: "access-1", Refresh: "refresh-1",
		PageSize: 2, UserID: "anna", Items: map[string][]map[string]any{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// Close stops it.
func (f *Fake) Close() { f.Server.Close() }

// AccountsURL and APIURL are the addresses to configure.
func (f *Fake) AccountsURL() string { return f.Server.URL }

// APIURL is the Web API's base.
func (f *Fake) APIURL() string { return f.Server.URL + "/v1" }

// Code issues an authorization code for the challenge, as the sign-in page would.
func (f *Fake) Code(challenge string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	code := fmt.Sprintf("code-%d", len(f.Challenges)+1)
	f.Challenges[code] = challenge
	return code
}

func write(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/api/token" {
		f.token(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+f.Access {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.RateLimit > 0 {
		f.RateLimit--
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	switch path := r.URL.Path; {
	case path == "/v1/me":
		write(w, map[string]any{"id": f.UserID, "display_name": "Anna Example"})
	case path == "/v1/me/playlists":
		f.page(w, r, f.Playlists)
	case path == "/v1/me/tracks":
		f.page(w, r, f.Liked)
	case strings.HasPrefix(path, "/v1/playlists/") && strings.HasSuffix(path, "/items"):
		items, ok := f.Items[strings.TrimSuffix(strings.TrimPrefix(path, "/v1/playlists/"), "/items")]
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		f.page(w, r, items)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *Fake) page(w http.ResponseWriter, r *http.Request, all []map[string]any) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	end := min(offset+f.PageSize, len(all))
	body := map[string]any{"items": all[offset:end], "total": len(all), "next": nil}
	if end < len(all) {
		q := r.URL.Query()
		q.Set("offset", strconv.Itoa(end))
		body["next"] = f.Server.URL + r.URL.Path + "?" + q.Encode()
	}
	write(w, body)
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("client_id") != f.ClientID {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		challenge, ok := f.Challenges[r.PostForm.Get("code")]
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		delete(f.Challenges, r.PostForm.Get("code"))
		write(w, map[string]any{"access_token": f.Access, "refresh_token": f.Refresh, "expires_in": 3600})
	case "refresh_token":
		if f.RefuseRefresh || r.PostForm.Get("refresh_token") != f.Refresh {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.Refreshes++
		f.Access = fmt.Sprintf("access-%d", f.Refreshes+1)
		body := map[string]any{"access_token": f.Access, "expires_in": 3600}
		if f.RotateRefresh {
			f.Refresh = fmt.Sprintf("refresh-%d", f.Refreshes+1)
			body["refresh_token"] = f.Refresh
		}
		write(w, body)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

// Track is a track object in the API's shape.
func Track(id, name string, seconds int, artists ...string) map[string]any {
	as := []map[string]any{}
	for _, a := range artists {
		as = append(as, map[string]any{"name": a})
	}
	return map[string]any{
		"id": id, "type": "track", "name": name, "duration_ms": seconds * 1000, "track_number": 1, "disc_number": 1,
		"artists": as, "external_ids": map[string]any{"isrc": "ISRC" + id},
		"album": map[string]any{"name": name + " (album)", "release_date": "2020-01-01", "artists": as,
			"images": []map[string]any{{"url": "https://i.example.org/small", "width": 64}, {"url": "https://i.example.org/big", "width": 640}}},
	}
}

// Playlist is a playlist object in the API's shape (the 2026 "items" count).
func Playlist(id, name, owner string, total int, collaborative bool) map[string]any {
	return map[string]any{"id": id, "name": name, "snapshot_id": "snap-" + id, "collaborative": collaborative,
		"owner": map[string]any{"id": owner, "display_name": owner}, "items": map[string]any{"total": total}}
}
