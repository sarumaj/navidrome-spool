// SPDX-License-Identifier: GPL-3.0-or-later

package deezer

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

func TestDeezer(t *testing.T) {
	lookups := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/user/12345":
			fmt.Fprint(w, `{"id": 12345, "name": "Anna"}`)
		case "/user/99999":
			fmt.Fprint(w, `{"error": {"type": "DataException", "message": "no data", "code": 800}}`)
		case "/user/12345/playlists":
			fmt.Fprint(w, `{"data": [{"id": 1, "title": "Loved Tracks", "is_loved_track": true}, {"id": 2, "title": "Mix", "nb_tracks": 1, "checksum": "c2", "creator": {"name": "Anna"}}]}`)
		case "/playlist/2/tracks":
			if r.URL.Query().Get("index") == "" {
				fmt.Fprintf(w, `{"data": [{"id": 10, "title": "One", "duration": 200, "isrc": "DEX1", "artist": {"id": 7, "name": "A"}, "album": {"id": 8, "title": "Al", "cover_xl": "https://e-cdns-images.dzcdn.net/x.jpg"}, "time_add": 1700000000}],
					"next": "%s/playlist/2/tracks?limit=100&index=1"}`, srv.URL)
				return
			}
			fmt.Fprint(w, `{"data": [{"id": 11, "title": "Two", "duration": 100, "readable": false, "artist": {"name": "B"}, "album": {"title": "Al"}}]}`)
		case "/user/12345/tracks":
			fmt.Fprint(w, `{"data": [{"id": 10, "title": "One", "artist": {"name": "A"}, "album": {"title": "Al"}, "time_add": 1700000000}]}`)
		case "/track/10":
			lookups++
			fmt.Fprint(w, `{"id": 10, "title": "One", "isrc": "DEX1", "track_position": 3, "disk_number": 1, "release_date": "2020-01-01", "artist": {"name": "A"}, "album": {"title": "Al"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	d := New(srv.Client())
	d.APIURL, d.pause = srv.URL, 0
	ctx := context.Background()
	tok, err := d.Connect(ctx, map[string]string{"profile": "https://www.deezer.com/en/profile/12345"})
	if err != nil || tok.User != "12345" {
		t.Fatalf("%+v %v", tok, err)
	}
	var input *provider.ErrInput
	if _, err := d.Connect(ctx, map[string]string{"profile": "99999"}); !errors.As(err, &input) {
		t.Errorf("unknown profile: %v", err)
	}
	conn := &provider.Conn{Token: tok}
	if name, _ := d.Account(ctx, conn); name != "Anna" {
		t.Errorf("account %q", name)
	}
	lists, err := d.Playlists(ctx, conn)
	if err != nil || len(lists) != 1 || lists[0].ID != "2" {
		t.Fatalf("the loved tracks are favourites, not a playlist: %+v %v", lists, err)
	}
	items, err := d.Items(ctx, conn, "2")
	if err != nil || len(items) != 2 || items[0].ISRC != "DEX1" || items[0].CoverURL == "" || items[1].Unavailable == "" {
		t.Fatalf("%+v %v", items, err)
	}
	for range 2 {
		fav, err := d.Favourites(ctx, conn)
		if err != nil || len(fav) != 1 || fav[0].ISRC != "DEX1" || fav[0].TrackNumber != 3 || fav[0].AddedAt.Year() != 2023 {
			t.Fatalf("%+v %v", fav, err)
		}
	}
	if lookups != 1 {
		t.Errorf("%d lookups, the second read should use the cache", lookups)
	}
}
