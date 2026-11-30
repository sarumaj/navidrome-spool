// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "spool.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestConnections(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.GetConnection(ctx, "anna", "spotify"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty: %v", err)
	}
	if err := s.SaveConnection(ctx, Connection{Person: "anna", Provider: "spotify", Sealed: []byte{1}, Account: "Anna"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, "anna", "spotify", StatusNeedsSignIn); err != nil {
		t.Fatal(err)
	}
	c, err := s.GetConnection(ctx, "anna", "spotify")
	if err != nil || c.Account != "Anna" || c.Status != StatusNeedsSignIn {
		t.Fatalf("got %+v %v", c, err)
	}
	// Saving again (a new sign-in) makes it ok again.
	if err := s.SaveConnection(ctx, Connection{Person: "anna", Provider: "spotify", Sealed: []byte{2}, Account: "Anna"}); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.GetConnection(ctx, "anna", "spotify"); c.Status != StatusOK || c.Sealed[0] != 2 {
		t.Fatalf("after a new sign-in: %+v", c)
	}
	if err := s.DeleteConnection(ctx, "anna", "spotify"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetConnection(ctx, "anna", "spotify"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}
}

func TestSignInOnceAndNotTooOld(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { return now }
	if err := s.StartSignIn(ctx, SignIn{State: "a", Person: "anna", Provider: "spotify", Sealed: []byte{1}}); err != nil {
		t.Fatal(err)
	}
	if in, err := s.TakeSignIn(ctx, "a"); err != nil || in.Person != "anna" {
		t.Fatalf("take: %+v %v", in, err)
	}
	if _, err := s.TakeSignIn(ctx, "a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("taken twice: %v", err)
	}
	_ = s.StartSignIn(ctx, SignIn{State: "b", Person: "anna", Provider: "spotify", Sealed: []byte{1}})
	now = now.Add(SignInTTL + time.Second)
	if _, err := s.TakeSignIn(ctx, "b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("too old taken: %v", err)
	}
}

func TestReopenKeepsSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "spool.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.SaveConnection(ctx, Connection{Person: "anna", Provider: "spotify", Sealed: []byte{1}})
	_ = s.Close()
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.GetConnection(ctx, "anna", "spotify"); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotsOnlyOnChangeAndKeptToTheLimit(t *testing.T) {
	ctx := context.Background()
	s := open(t)
	now := time.Unix(1_800_000_000, 0)
	s.now = func() time.Time { now = now.Add(time.Minute); return now }
	snap := func(ids ...string) Snapshot {
		var tracks []provider.Track
		for _, id := range ids {
			tracks = append(tracks, provider.Track{ID: id, Title: id})
		}
		return Snapshot{Person: "anna", Provider: "spotify", List: "p", Name: "Road trip", Tracks: tracks}
	}
	if kept, _ := s.RecordSnapshot(ctx, snap("a", "b")); !kept {
		t.Fatal("the first was not kept")
	}
	if kept, _ := s.RecordSnapshot(ctx, snap("a", "b")); kept {
		t.Error("the same list was kept twice")
	}
	if kept, _ := s.RecordSnapshot(ctx, snap("b", "a")); !kept {
		t.Error("a new order was not kept")
	}
	for i := 0; i < KeepSnapshots+5; i++ {
		_, _ = s.RecordSnapshot(ctx, snap("a", string(rune('c'+i))))
	}
	snaps, err := s.Snapshots(ctx, "anna", "spotify", "p")
	if err != nil || len(snaps) != KeepSnapshots || !snaps[0].Taken.After(snaps[1].Taken) {
		t.Fatalf("%d snapshots, %v", len(snaps), err)
	}
}
