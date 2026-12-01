// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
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
