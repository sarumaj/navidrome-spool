// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// wantedFixture is the queue a production database showed: a song no list wants (its list was
// unticked while it was read), two songs whose wants outlived their list's pick (written by an
// older version's sync after the untick), and one song a kept list wants.
type wantedFixture struct {
	s                        *Store
	nobody, orphanA, orphanB int64
	kept                     int64
}

func newWantedFixture(t *testing.T) wantedFixture {
	t.Helper()
	ctx := context.Background()
	s := open(t)
	f := wantedFixture{s: s}
	for i, id := range []*int64{&f.nobody, &f.orphanA, &f.orphanB, &f.kept} {
		var err error
		if *id, err = s.Resolve(ctx, "spotify", provider.Track{ID: string(rune('a' + i)), Title: "Song"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetPicks(ctx, "anna", "spotify", map[string]string{"kept": "Kept"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWants(ctx, "anna", "spotify", "kept", []int64{f.kept}); err != nil {
		t.Fatal(err)
	}
	// What no method makes any more: wants of a list without its pick.
	for i, song := range []int64{f.orphanA, f.orphanB} {
		if _, err := s.DB().ExecContext(ctx, `INSERT INTO wants (person, provider, list, position, song) VALUES ('anna', 'spotify', 'gone', ?, ?)`, i, song); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func ids(songs []Song) []int64 {
	out := []int64{}
	for _, s := range songs {
		out = append(out, s.ID)
	}
	return out
}

func TestOnlyKeptListsWantASong(t *testing.T) {
	ctx := context.Background()
	f := newWantedFixture(t)
	s := f.s
	song, err := s.NextWaiting(ctx)
	if err != nil || song.ID != f.kept {
		t.Fatalf("next %d, %v; want %d", song.ID, err, f.kept)
	}
	for _, person := range []string{"", "anna"} {
		songs, err := s.SongsOf(ctx, person, []string{Waiting}, 100)
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(songs); len(got) != 1 || got[0] != f.kept {
			t.Errorf("SongsOf(%q) %v, want only the kept list's song %d", person, got, f.kept)
		}
		if counts, _ := s.Counts(ctx, person); counts[Waiting] != 1 {
			t.Errorf("Counts(%q) %v", person, counts)
		}
		if now, later, _ := s.Waiting(ctx, person); now != 1 || later != 0 {
			t.Errorf("Waiting(%q) %d, %d", person, now, later)
		}
	}
	lists, _ := s.ListCounts(ctx, "anna")
	if len(lists) != 1 || lists["spotify/kept"][Waiting] != 1 {
		t.Errorf("ListCounts %v", lists)
	}
	for _, song := range []int64{f.nobody, f.orphanA} {
		if ok, _ := s.Wants(ctx, "anna", song); ok {
			t.Errorf("anna wants %d", song)
		}
		if w, _ := s.Wanters(ctx, song); len(w) != 0 {
			t.Errorf("wanters of %d: %v", song, w)
		}
	}
	if ok, _ := s.Wants(ctx, "anna", f.kept); !ok {
		t.Error("anna does not want her kept list's song")
	}
	if ok, _ := s.Wants(ctx, "", f.kept); ok {
		t.Error("nobody (\"\") wants a song")
	}
	if counts, _ := s.WantCounts(ctx); len(counts) != 1 || counts[f.kept] != 1 {
		t.Errorf("WantCounts %v", counts)
	}
}

func TestPruneWantsHealsAndKeepsTheSongs(t *testing.T) {
	ctx := context.Background()
	f := newWantedFixture(t)
	s := f.s
	// A person no longer configured, with a kept list.
	if err := s.SetPicks(ctx, "carl", "spotify", map[string]string{"mix": "Mix"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWants(ctx, "carl", "spotify", "mix", []int64{f.nobody}); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneWants(ctx, []string{"anna", "ben"})
	if err != nil || n != 3 {
		t.Fatalf("pruned %d, %v; want the two orphans and carl's one", n, err)
	}
	var left int
	_ = s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wants`).Scan(&left)
	if left != 1 {
		t.Errorf("%d wants left, want the kept list's one", left)
	}
	for _, id := range []int64{f.nobody, f.orphanA, f.orphanB, f.kept} {
		if _, err := s.Song(ctx, id); err != nil {
			t.Errorf("song %d: %v (songs stay)", id, err)
		}
	}
	if n, _ := s.PruneWants(ctx, []string{"anna", "ben"}); n != 0 {
		t.Errorf("pruned %d again", n)
	}
}

// The root cause: removing a list's wants was keyed by its pick, so wants without one were
// never removed. SetPicks removes them now, by what is left picked.
func TestSetPicksRemovesWantsWithoutAPick(t *testing.T) {
	ctx := context.Background()
	f := newWantedFixture(t)
	s := f.s
	if err := s.SetPicks(ctx, "anna", "spotify", map[string]string{"kept": "Kept"}); err != nil {
		t.Fatal(err)
	}
	var left int
	_ = s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM wants WHERE list = 'gone'`).Scan(&left)
	if left != 0 {
		t.Errorf("%d wants of the list without a pick are left", left)
	}
	if w, _ := s.Wanted(ctx, "anna", "spotify", "kept"); len(w) != 1 {
		t.Errorf("the kept list lost its wants: %v", ids(w))
	}
}

func TestRemovePickAndUntickedListsLeaveTheQueue(t *testing.T) {
	ctx := context.Background()
	f := newWantedFixture(t)
	s := f.s
	if err := s.RemovePick(ctx, "anna", "spotify", "kept"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.NextWaiting(ctx); !errors.Is(err, ErrNotFound) {
		t.Errorf("next: %v", err)
	}
	// A sync that read the list before the untick writes nothing after it.
	if err := s.SetWants(ctx, "anna", "spotify", "kept", []int64{f.kept}); err != nil {
		t.Fatal(err)
	}
	if songs, _ := s.SongsOf(ctx, "", nil, 100); len(songs) != 0 {
		t.Errorf("queued %v", ids(songs))
	}
}

func TestNextDue(t *testing.T) {
	ctx := context.Background()
	f := newWantedFixture(t)
	s := f.s
	if _, ok, err := s.NextDue(ctx); ok || err != nil {
		t.Fatalf("a next try with none waiting for one: %v", err)
	}
	at := time.Now().Add(2 * time.Hour).Truncate(time.Second)
	for _, id := range []int64{f.kept, f.orphanA} {
		song, _ := s.Song(ctx, id)
		song.NextTry = at
		if id == f.orphanA {
			song.NextTry = at.Add(-time.Hour) // earlier, but not wanted
		}
		if err := s.UpdateSong(ctx, song); err != nil {
			t.Fatal(err)
		}
	}
	next, ok, err := s.NextDue(ctx)
	if err != nil || !ok || !next.Equal(at) {
		t.Errorf("next due %v, %v, %v; want %v", next, ok, err, at)
	}
}
