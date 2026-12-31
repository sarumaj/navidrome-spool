// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
)

// DoneSongs returns every song spool has filed: done, with a path in its owner's library.
func (s *Store) DoneSongs(ctx context.Context) ([]Song, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+songColumns+` FROM songs WHERE state = ? AND path != '' ORDER BY id`, Done)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Song
	for rows.Next() {
		song, err := scanSong(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, song)
	}
	return out, rows.Err()
}

// WantCounts says how many entries of kept lists want each song.
func (s *Store) WantCounts(ctx context.Context) (map[int64]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT song, COUNT(*) FROM wants JOIN picks USING (person, provider, list) GROUP BY song`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]int{}
	for rows.Next() {
		var song int64
		var n int
		if err := rows.Scan(&song, &n); err != nil {
			return nil, err
		}
		out[song] = n
	}
	return out, rows.Err()
}

// Dropped is what a merge leaves on disk: the dropped song's file in its owner's library, and
// each person's copy of it.
type Dropped struct {
	Song   Song
	Copies []Copy
}

// Merge makes the song drop one with keep, in one transaction: the providers' ids that named
// drop name keep (a later sync finds keep), the lists that wanted drop want keep (once per
// list), its stars become keep's where the person has none on keep (reconcile stars keep's
// file), and drop with its copies' rows is deleted. The files are the caller's to move.
func (s *Store) Merge(ctx context.Context, keep, drop int64) (Dropped, error) {
	var out Dropped
	song, err := s.Song(ctx, drop)
	if err != nil {
		return out, err
	}
	if _, err := s.Song(ctx, keep); err != nil {
		return out, err
	}
	copies, err := s.Copies(ctx, drop)
	if err != nil {
		return out, err
	}
	out.Song = song
	for _, c := range copies {
		out.Copies = append(out.Copies, c)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{
		`UPDATE song_ids SET song = ?1 WHERE song = ?2`,
		`UPDATE wants SET song = ?1 WHERE song = ?2`,
		// A list that had both keeps its first.
		`DELETE FROM wants WHERE song = ?1 AND rowid IN (
			SELECT w.rowid FROM wants w JOIN wants e
			ON e.person = w.person AND e.provider = w.provider AND e.list = w.list AND e.song = w.song
			AND e.position < w.position WHERE w.song = ?1)`,
		`UPDATE OR IGNORE stars SET song = ?1 WHERE song = ?2`,
		`DELETE FROM stars WHERE song = ?2`,
		`DELETE FROM copies WHERE song = ?2`,
		`DELETE FROM songs WHERE id = ?2`,
	} {
		if _, err := tx.ExecContext(ctx, q, keep, drop); err != nil {
			return out, err
		}
	}
	return out, tx.Commit()
}
