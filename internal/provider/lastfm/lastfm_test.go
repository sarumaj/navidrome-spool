// SPDX-License-Identifier: GPL-3.0-or-later

package lastfm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

func TestLastFM(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("api_key") != "key" || q.Get("format") != "json" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch q.Get("method") + " " + q.Get("user") {
		case "user.getinfo anna":
			fmt.Fprint(w, `{"user": {"name": "Anna"}}`)
		case "user.getinfo nobody":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error": 6, "message": "User not found"}`)
		case "user.getlovedtracks Anna":
			if q.Get("page") == "1" {
				fmt.Fprint(w, `{"lovedtracks": {"track": [{"name": "One", "mbid": "rec-1", "artist": {"name": "A"}, "date": {"uts": "1700000000"}}], "@attr": {"totalPages": "2"}}}`)
			} else {
				fmt.Fprint(w, `{"lovedtracks": {"track": [{"name": "Two", "mbid": "", "artist": {"name": "B"}, "date": {"uts": "1600000000"}}], "@attr": {"totalPages": "2"}}}`)
			}
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	l := New("key", srv.Client())
	l.APIURL = srv.URL + "/2.0/"
	ctx := context.Background()
	tok, err := l.Connect(ctx, map[string]string{"user": "anna"})
	if err != nil || tok.User != "Anna" {
		t.Fatalf("%+v %v", tok, err)
	}
	var input *provider.ErrInput
	if _, err := l.Connect(ctx, map[string]string{"user": "nobody"}); !errors.As(err, &input) {
		t.Errorf("unknown user: %v", err)
	}
	fav, err := l.Favourites(ctx, &provider.Conn{Token: tok})
	if err != nil || len(fav) != 2 || fav[0].MBID != "rec-1" || fav[1].ID != "b - two" || fav[1].AddedAt.Year() != 2020 {
		t.Fatalf("%+v %v", fav, err)
	}
}
