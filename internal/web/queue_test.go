// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/engine"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// The queue's line, a person's and everyone's, holds only the songs kept lists want, as the
// worker takes them: not a song no list wants, nor one whose list is no longer kept.
func TestTheQueueShowsOnlyWantedSongs(t *testing.T) {
	ctx := context.Background()
	e := setup(t)
	for i := range e.server.Config.People {
		e.server.Config.People[i].Admin = e.server.Config.People[i].Name == "anna"
	}
	song := func(id, title string) int64 {
		n, err := e.store.Resolve(ctx, "spotify", provider.Track{ID: id, Title: title, Artists: []string{"Artist"}})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	_ = song("n1", "Nobody wants me")
	orphan := song("o1", "List unticked")
	kept := song("k1", "Kept song")
	_ = e.store.SetPicks(ctx, "anna", "spotify", map[string]string{"kept": "Kept"})
	_ = e.store.SetWants(ctx, "anna", "spotify", "kept", []int64{kept})
	if _, err := e.store.DB().ExecContext(ctx, `INSERT INTO wants (person, provider, list, position, song) VALUES ('anna', 'spotify', 'gone', 0, ?)`, orphan); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/queue", "/queue?all=1"} {
		body := e.do("GET", target, "anna", nil).Body.String()
		if strings.Contains(body, "Nobody wants me") || strings.Contains(body, "List unticked") {
			t.Errorf("%s shows songs nobody's kept list wants", target)
		}
		if !strings.Contains(body, "Kept song") || !strings.Contains(body, `<td class="num">1</td>`) {
			t.Errorf("%s: the kept song is not first in line", target)
		}
		if !strings.Contains(body, "1 song in line") {
			t.Errorf("%s counts other songs in line", target)
		}
		if !strings.Contains(body, "data-live-activity>Starting: spool looks over the libraries first.<") {
			t.Errorf("%s does not say what spool does", target)
		}
	}
	var st struct {
		Activity string `json:"activity"`
		Stats    stats  `json:"stats"`
	}
	if err := json.NewDecoder(e.do("GET", "/status.json", "anna", nil).Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.Activity == "" || st.Stats.InLine != 1 {
		t.Errorf("status %+v", st)
	}
}

func TestActivityText(t *testing.T) {
	at := time.Date(2026, 12, 31, 21, 40, 0, 0, time.Local)
	for _, c := range []struct {
		a     engine.Activity
		title string
		want  string
	}{
		{engine.Activity{State: engine.Fetching}, "One", "Fetching “One”."},
		{engine.Activity{State: engine.Fetching}, "", "Fetching a song of someone else's lists."},
		{engine.Activity{State: engine.Pausing, Until: at}, "", "Pausing until " + clock(at) + " between two songs"},
		{engine.Activity{State: engine.Pausing, Until: at, Chunk: true}, "", "after a run of songs"},
		{engine.Activity{State: engine.Idle}, "", "Idle: nothing is due now."},
		{engine.Activity{State: engine.Idle, Until: at}, "", "The next try is at " + clock(at) + "."},
		{engine.Activity{State: engine.Offline}, "", "Waiting for the home connection"},
		{engine.Activity{State: engine.Starting}, "", "Starting"},
	} {
		if got := activityText(c.a, c.title); !strings.Contains(got, c.want) {
			t.Errorf("%+v: %q, want %q in it", c.a, got, c.want)
		}
	}
	if got := clock(time.Now()); len(got) != 5 {
		t.Errorf("today's time %q", got)
	}
	if got := clock(time.Now().Add(72 * time.Hour)); !strings.Contains(got, " ") {
		t.Errorf("another day's time %q", got)
	}
}

func TestPlainErrorOfAConfirmation(t *testing.T) {
	got := plainError("waiting for ben's confirmation on the library page")
	if !strings.HasPrefix(got, "Waiting for ben to confirm, on the library page,") {
		t.Errorf("%q", got)
	}
}
