// SPDX-License-Identifier: GPL-3.0-or-later

package listenbrainz

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

func TestListenBrainz(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/1/validate-token":
			fmt.Fprint(w, `{"valid": true, "user_name": "anna"}`)
		case "/1/user/anna/playlists":
			fmt.Fprint(w, `{"playlists": [{"playlist": {"identifier": "https://listenbrainz.org/playlist/pl-1", "title": "Mine", "creator": "anna", "date": "2026-01-01"}}]}`)
		case "/1/user/anna/playlists/createdfor":
			fmt.Fprint(w, `{"playlists": [{"playlist": {"identifier": "https://listenbrainz.org/playlist/pl-2", "title": "Weekly Jams", "creator": "listenbrainz"}}]}`)
		case "/1/user/nobody/playlists":
			w.WriteHeader(http.StatusNotFound)
		case "/1/playlist/pl-1":
			fmt.Fprint(w, `{"playlist": {"title": "Mine", "track": [{"title": "One", "creator": "Artist", "album": "Album", "duration": 200000,
				"identifier": ["https://musicbrainz.org/recording/rec-1"]}]}}`)
		case "/1/feedback/user/anna/get-feedback":
			if r.URL.Query().Get("score") != "1" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"feedback": [{"created": 1700000000, "recording_mbid": "rec-2", "track_metadata": {"artist_name": "B", "track_name": "Two", "release_name": "R"}},
				{"created": 1700000001, "recording_msid": "msid-3"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	l := New(srv.Client())
	l.APIURL = srv.URL
	ctx := context.Background()
	tok, err := l.Connect(ctx, map[string]string{"user": "anna", "token": "secret"})
	if err != nil || tok.User != "anna" || tok.Access != "secret" {
		t.Fatalf("%+v %v", tok, err)
	}
	var input *provider.ErrInput
	if _, err := l.Connect(ctx, map[string]string{"user": "nobody"}); !errors.As(err, &input) {
		t.Errorf("unknown user: %v", err)
	}
	conn := &provider.Conn{Token: tok}
	lists, err := l.Playlists(ctx, conn)
	if err != nil || len(lists) != 2 || lists[0].ID != "pl-1" || lists[1].Name != "Weekly Jams" {
		t.Fatalf("%+v %v", lists, err)
	}
	items, err := l.Items(ctx, conn, "pl-1")
	if err != nil || len(items) != 1 || items[0].MBID != "rec-1" || items[0].ID != "rec-1" || items[0].Artists[0] != "Artist" {
		t.Fatalf("%+v %v", items, err)
	}
	fav, err := l.Favourites(ctx, conn)
	if err != nil || len(fav) != 2 || fav[0].Title != "Two" || fav[0].MBID != "rec-2" || fav[1].Unavailable == "" {
		t.Fatalf("%+v %v", fav, err)
	}
}
