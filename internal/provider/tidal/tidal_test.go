// SPDX-License-Identifier: GPL-3.0-or-later

package tidal

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// fake answers in the shapes of TIDAL's OpenAPI description.
func fake(t *testing.T) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.api+json")
		switch {
		case r.URL.Path == "/v2/users/me":
			fmt.Fprint(w, `{"data":{"id":"u1","type":"users","attributes":{"username":"anna1","firstName":"Anna","country":"DE"}}}`)
		case r.URL.Path == "/v2/playlists":
			if r.URL.Query().Get("filter[owners.id]") != "u1" || r.URL.Query().Get("countryCode") != "DE" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"p1","type":"playlists","attributes":{"name":"Road trip","numberOfItems":3,"lastModifiedAt":"2026-11-01T00:00:00Z"}}]}`)
		case r.URL.Path == "/v2/playlists/p1/relationships/items" && r.URL.Query().Get("page[cursor]") == "":
			fmt.Fprintf(w, `{"data":[{"id":"t1","type":"tracks","meta":{"addedAt":"2026-01-02T03:04:05Z"}},{"id":"v1","type":"videos"}],
				"links":{"next":"%s/v2/playlists/p1/relationships/items?page%%5Bcursor%%5D=2"}}`, srv.URL)
		case r.URL.Path == "/v2/playlists/p1/relationships/items":
			fmt.Fprint(w, `{"data":[{"id":"t2","type":"tracks"},{"id":"gone","type":"tracks"}]}`)
		case r.URL.Path == "/v2/userCollectionTracks/me/relationships/items":
			fmt.Fprint(w, `{"data":[{"id":"t2","type":"tracks","meta":{"addedAt":"2026-02-02T00:00:00Z"}}]}`)
		case r.URL.Path == "/v2/tracks":
			if !strings.Contains(r.URL.Query().Get("include"), "albums") {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var data, inc []string
			for _, id := range r.URL.Query()["filter[id]"] {
				switch id {
				case "t1":
					data = append(data, `{"id":"t1","type":"tracks","attributes":{"title":"One","version":"Remastered","isrc":"USX1","duration":"PT3M20S"},
						"relationships":{"artists":{"data":[{"id":"a1","type":"artists"}]},"albums":{"data":[{"id":"al1","type":"albums"}]}}}`)
				case "t2":
					data = append(data, `{"id":"t2","type":"tracks","attributes":{"title":"Two","isrc":"USX2","duration":"PT1M1.5S"},
						"relationships":{"artists":{"data":[{"id":"a1","type":"artists"}]},"albums":{"data":[]}}}`)
				}
			}
			inc = append(inc, `{"id":"a1","type":"artists","attributes":{"name":"Artist"}}`,
				`{"id":"al1","type":"albums","attributes":{"title":"Album","releaseDate":"2020-05-01","numberOfItems":10}}`)
			fmt.Fprintf(w, `{"data":[%s],"included":[%s]}`, strings.Join(data, ","), strings.Join(inc, ","))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func setup(t *testing.T) (*Tidal, *provider.Conn) {
	srv := fake(t)
	td := New("client", "", srv.Client())
	td.APIURL = srv.URL + "/v2"
	return td, &provider.Conn{Token: provider.Token{Access: "tok", Expiry: time.Now().Add(time.Hour)}}
}

func TestPlaylistsItemsFavourites(t *testing.T) {
	td, conn := setup(t)
	ctx := context.Background()
	if name, err := td.Account(ctx, conn); err != nil || name != "Anna" {
		t.Fatalf("%q %v", name, err)
	}
	lists, err := td.Playlists(ctx, conn)
	if err != nil || len(lists) != 1 || lists[0].Name != "Road trip" || lists[0].Version == "" || lists[0].Total != 3 {
		t.Fatalf("%+v %v", lists, err)
	}
	items, err := td.Items(ctx, conn, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("videos are left out, the pages followed: %+v", items)
	}
	one := items[0]
	if one.Title != "One (Remastered)" || one.ISRC != "USX1" || one.Duration != 200*time.Second || one.Album != "Album" ||
		one.Artists[0] != "Artist" || one.ReleaseDate != "2020-05-01" || one.AddedAt.Year() != 2026 {
		t.Errorf("%+v", one)
	}
	if items[1].Duration != 61500*time.Millisecond || items[2].Unavailable == "" {
		t.Errorf("%+v %+v", items[1], items[2])
	}
	fav, err := td.Favourites(ctx, conn)
	if err != nil || len(fav) != 1 || fav[0].ID != "t2" || fav[0].AddedAt.Month() != 2 {
		t.Fatalf("%+v %v", fav, err)
	}
}

func TestAuthURL(t *testing.T) {
	td, _ := setup(t)
	u := td.AuthURL("https://spool.example.org/connect/tidal/callback", "st", "ch")
	for _, want := range []string{"login.tidal.com/authorize?", "code_challenge=ch", "playlists.read", "collection.read"} {
		if !strings.Contains(u, want) {
			t.Errorf("%s lacks %s", u, want)
		}
	}
}

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{"PT3M20S": 200 * time.Second, "PT1H": time.Hour, "PT45.5S": 45500 * time.Millisecond, "3:20": 0, "": 0} {
		if got := ParseDuration(in); got != want {
			t.Errorf("%q: %v", in, got)
		}
	}
}
