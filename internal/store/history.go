// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// KeepSnapshots is how many versions of a list are kept.
const KeepSnapshots = 30

// Snapshot is a list as it was read once.
type Snapshot struct {
	ID                           int64
	Person, Provider, List, Name string
	Version                      string
	Tracks                       []provider.Track
	Taken                        time.Time
}

func digest(tracks []provider.Track) string {
	h := sha256.New()
	for _, t := range tracks {
		h.Write([]byte(t.ID + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// RecordSnapshot keeps the list as read when its songs differ from the last snapshot's (the
// order counts), and drops the oldest beyond KeepSnapshots. It says whether it kept one.
func (s *Store) RecordSnapshot(ctx context.Context, snap Snapshot) (bool, error) {
	sum := digest(snap.Tracks)
	var last string
	err := s.db.QueryRowContext(ctx, `SELECT digest FROM snapshots WHERE person = ? AND provider = ? AND list = ?
		ORDER BY taken DESC, id DESC LIMIT 1`, snap.Person, snap.Provider, snap.List).Scan(&last)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if last == sum {
		return false, nil
	}
	// Only what a list needs to be read again or compared: the cover addresses stay.
	tracks, err := json.Marshal(snap.Tracks)
	if err != nil {
		return false, err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO snapshots (person, provider, list, name, version, digest, tracks, taken)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, snap.Person, snap.Provider, snap.List, snap.Name, snap.Version, sum, string(tracks), s.now().Unix()); err != nil {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM snapshots WHERE person = ? AND provider = ? AND list = ? AND id NOT IN
		(SELECT id FROM snapshots WHERE person = ? AND provider = ? AND list = ? ORDER BY taken DESC, id DESC LIMIT ?)`,
		snap.Person, snap.Provider, snap.List, snap.Person, snap.Provider, snap.List, KeepSnapshots)
	return true, err
}

// Snapshots returns a list's snapshots, the newest first, with their tracks.
func (s *Store) Snapshots(ctx context.Context, person, providerName, list string) ([]Snapshot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, version, tracks, taken FROM snapshots
		WHERE person = ? AND provider = ? AND list = ? ORDER BY taken DESC, id DESC`, person, providerName, list)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Snapshot
	for rows.Next() {
		snap := Snapshot{Person: person, Provider: providerName, List: list}
		var tracks string
		var taken int64
		if err := rows.Scan(&snap.ID, &snap.Name, &snap.Version, &tracks, &taken); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(tracks), &snap.Tracks); err != nil {
			return nil, err
		}
		snap.Taken = time.Unix(taken, 0)
		out = append(out, snap)
	}
	return out, rows.Err()
}

// Copy is a person's own copy of a song, in their library (library.shared: false).
type Copy struct {
	Song        int64
	Person      string
	Path        string
	NavidromeID string
}

// Copies returns a song's copies.
func (s *Store) Copies(ctx context.Context, song int64) (map[string]Copy, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT person, path, nd_id FROM copies WHERE song = ?`, song)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]Copy{}
	for rows.Next() {
		c := Copy{Song: song}
		if err := rows.Scan(&c.Person, &c.Path, &c.NavidromeID); err != nil {
			return nil, err
		}
		out[c.Person] = c
	}
	return out, rows.Err()
}

// SaveCopy records a person's copy of a song (or its Navidrome id).
func (s *Store) SaveCopy(ctx context.Context, c Copy) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO copies (song, person, path, nd_id) VALUES (?, ?, ?, ?)
		ON CONFLICT (song, person) DO UPDATE SET path = excluded.path, nd_id = excluded.nd_id`, c.Song, c.Person, c.Path, c.NavidromeID)
	return err
}

// Wanters are the people whose lists want the song.
func (s *Store) Wanters(ctx context.Context, song int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT person FROM wants WHERE song = ? ORDER BY person`, song)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetWatched marks an upload as coming from the watched folder.
func (s *Store) SetWatched(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE uploads SET watched = 1 WHERE id = ?`, id)
	return err
}

// WatchedUploads returns a person's uploads from the watched folder: name to id.
func (s *Store) WatchedUploads(ctx context.Context, person string) (map[string]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, id FROM uploads WHERE person = ? AND watched = 1`, person)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int64{}
	for rows.Next() {
		var name string
		var id int64
		if err := rows.Scan(&name, &id); err != nil {
			return nil, err
		}
		out[name] = id
	}
	return out, rows.Err()
}
