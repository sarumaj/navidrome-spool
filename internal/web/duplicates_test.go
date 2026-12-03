// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
	"git.ciepiela.org/dawid/navidrome-spool/internal/tags"
)

func TestDuplicatesAreTheAdminsPage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for i := range e.server.Config.People {
		e.server.Config.People[i].Admin = e.server.Config.People[i].Name == "anna"
	}
	e.server.Config.DataDir = t.TempDir()
	if rec := e.do("GET", "/duplicates", "ben", nil); rec.Code != http.StatusNotFound {
		t.Errorf("ben, not an admin: %d", rec.Code)
	}
	if rec := e.do("GET", "/duplicates", "anna", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No duplicates") {
		t.Fatalf("nothing to show: %d %s", rec.Code, rec.Body)
	}
	one, _ := e.store.AddKnown(ctx, "spotify", provider.Track{ID: "a", Title: "One", Artists: []string{"Artist"}, Duration: 200 * time.Second}, "anna", "Artist/A/01 One.opus")
	two, _ := e.store.AddKnown(ctx, "spotify", provider.Track{ID: "b", Title: "One", Artists: []string{"Artist"}, Duration: 201 * time.Second}, "anna", "Artist/B/01 One.opus")
	rec := e.do("GET", "/duplicates", "anna", nil)
	if body := rec.Body.String(); !strings.Contains(body, "Merge into the one kept") || !strings.Contains(body, "Artist/B/01 One.opus") {
		t.Fatalf("the group is not shown: %s", body)
	}
	form := url.Values{"keep": {strconv.FormatInt(one, 10)}, "song": {strconv.FormatInt(one, 10), strconv.FormatInt(two, 10)}}
	if rec := e.post("/duplicates/merge", "ben", form); rec.Code != http.StatusNotFound {
		t.Errorf("ben merged: %d", rec.Code)
	}
	if rec := e.post("/duplicates/merge", "anna", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("merge: %d %s", rec.Code, rec.Body)
	}
	if _, err := e.store.Song(ctx, two); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("song two is still there: %v", err)
	}
	if _, err := e.store.Song(ctx, one); err != nil {
		t.Errorf("the kept song: %v", err)
	}
}

func TestAlbumsShownApartAreMergedFromThePage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	for i := range e.server.Config.People {
		e.server.Config.People[i].Admin = e.server.Config.People[i].Name == "anna"
	}
	e.server.Config.DataDir = t.TempDir()
	for i := range e.server.Config.People {
		e.server.Config.People[i].Library = t.TempDir()
	}
	if rec := e.do("GET", "/duplicates", "anna", nil); !strings.Contains(rec.Body.String(), "No album is shown apart") {
		t.Fatalf("nothing to show: %s", rec.Body)
	}
	sine, err := os.ReadFile("../tags/testdata/sine.opus")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct{ person, path, title, release string }{
		{"anna", "Adele/Adele - 25 (2015)/01 Hello.opus", "Hello", "rel-a"},
		{"ben", "Adele/Adele - 25 (2015)/02 Remedy.opus", "Remedy", "rel-b"},
	} {
		p, _ := e.server.Config.Person(s.person)
		full := filepath.Join(p.Library, s.path)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, sine, 0o600); err != nil {
			t.Fatal(err)
		}
		c, err := tags.Read(full)
		if err != nil {
			t.Fatal(err)
		}
		c.Set("ALBUM", "25")
		c.Set("ALBUMARTIST", "Adele")
		c.Set("MUSICBRAINZ_ALBUMID", s.release)
		if err := tags.Write(full, c); err != nil {
			t.Fatal(err)
		}
		if _, err := e.store.AddKnown(ctx, "spotify", provider.Track{ID: s.title, Title: s.title, Artists: []string{"Adele"},
			Album: "25", AlbumArtists: []string{"Adele"}, ReleaseDate: "2015"}, s.person, s.path); err != nil {
			t.Fatal(err)
		}
	}
	body := e.do("GET", "/duplicates", "anna", nil).Body.String()
	for _, want := range []string{"Adele · 25", "in different libraries · different MusicBrainz releases",
		`href="https://musicbrainz.org/release/rel-a"`, "anna&#39;s library", "<code>Adele/Adele - 25 (2015)</code>",
		`action="/duplicates/albums/merge"`, "Merge into the album kept"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	groups, _ := e.server.Engine.FindAlbumDuplicates(ctx)
	form := url.Values{"keep": {groups[0].Albums[0].Key}, "album": {groups[0].Albums[0].Key, groups[0].Albums[1].Key}}
	if rec := e.post("/duplicates/albums/merge", "ben", form); rec.Code != http.StatusNotFound {
		t.Errorf("ben merged: %d", rec.Code)
	}
	if rec := e.post("/duplicates/albums/merge", "anna", url.Values{"album": form["album"]}); rec.Code != http.StatusBadRequest {
		t.Errorf("no album kept: %d", rec.Code)
	}
	if rec := e.post("/duplicates/albums/merge", "anna", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("merge: %d %s", rec.Code, rec.Body)
	}
	if groups, _ := e.server.Engine.FindAlbumDuplicates(ctx); len(groups) != 0 {
		t.Errorf("still apart: %+v", groups)
	}
}
