// SPDX-License-Identifier: GPL-3.0-or-later

package metadata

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

const isrcJSON = `{"recordings": [
 {"id": "rec-far", "length": 300000, "artist-credit": [{"artist": {"id": "art-x"}}], "releases": []},
 {"id": "rec-near", "length": 200500, "artist-credit": [{"artist": {"id": "art-1"}}], "releases": [
   {"id": "rel-comp", "title": "Hits 2019", "status": "Official", "date": "2019-12-01", "release-group": {"id": "rg-comp"}, "artist-credit": [{"artist": {"id": "va"}}]},
   {"id": "rel-album", "title": "The Album", "status": "Official", "date": "2019-05-17", "release-group": {"id": "rg-album"}, "artist-credit": [{"artist": {"id": "art-1"}}]}
 ]}
]}`

func TestLookupCoverLyrics(t *testing.T) {
	var agents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agents = append(agents, r.Header.Get("User-Agent"))
		switch {
		case r.URL.Path == "/ws/2/isrc/USABC1900001":
			_, _ = fmt.Fprint(w, isrcJSON)
		case r.URL.Path == "/release/rel-album/front-1200":
			_, _ = w.Write([]byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3})
		case r.URL.Path == "/api/get" && r.URL.Query().Get("track_name") == "Song":
			_, _ = fmt.Fprint(w, `{"syncedLyrics": "[00:01.00] la", "plainLyrics": "la"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	f := New(srv.Client(), "1.0.0", "admin@example.org", true)
	f.MusicBrainz, f.CoverArt, f.LRCLIB = srv.URL+"/ws/2", srv.URL, srv.URL+"/api"
	f.plainHTTP = true
	ctx := context.Background()
	tr := provider.Track{Title: "Song", Album: "The Album", Artists: []string{"A"}, ISRC: "usabc1900001", Duration: 200 * time.Second, ReleaseDate: "2019-05-17"}
	ids, ok, err := f.Lookup(ctx, tr)
	if err != nil || !ok || ids.Recording != "rec-near" || ids.Release != "rel-album" || ids.ReleaseGroup != "rg-album" || ids.Artists[0] != "art-1" {
		t.Fatalf("%+v %v %v", ids, ok, err)
	}
	if _, ok, _ := f.Lookup(ctx, provider.Track{ISRC: "XX0000000000"}); ok {
		t.Error("an unknown ISRC was found")
	}
	if _, ok, _ := f.Lookup(ctx, provider.Track{}); ok {
		t.Error("found without an ISRC")
	}
	if b, kind, err := f.Cover(ctx, "rel-album"); err != nil || kind != "image/jpeg" || len(b) != 7 {
		t.Errorf("cover %q %v", kind, err)
	}
	if _, _, err := f.Cover(ctx, "rel-none"); !IsNone(err) {
		t.Errorf("missing cover: %v", err)
	}
	if lyrics, err := f.LyricsFor(ctx, tr); err != nil || lyrics != "[00:01.00] la" {
		t.Errorf("lyrics %q %v", lyrics, err)
	}
	if lyrics, err := f.LyricsFor(ctx, provider.Track{Title: "Other", Artists: []string{"A"}}); err != nil || lyrics != "" {
		t.Errorf("no lyrics %q %v", lyrics, err)
	}
	if !strings.Contains(agents[0], "navidrome-spool/1.0.0") || !strings.Contains(agents[0], "admin@example.org") {
		t.Errorf("user agent %q", agents[0])
	}
	f.plainHTTP = false
	if _, _, err := f.Image(ctx, "http://insecure.example.org/a.jpg"); err == nil {
		t.Error("fetched an http image")
	}
}
