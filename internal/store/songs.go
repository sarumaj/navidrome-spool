// SPDX-License-Identifier: GPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// Song states.
const (
	Waiting = "waiting" // to be searched and downloaded
	Review  = "review"  // no candidate scored high enough: a person picks one
	Done    = "done"    // in a library
	Failed  = "failed"  // gave up after the attempts; a person retries
	Skipped = "skipped" // a person said not to fetch it
)

// Favourites is the list name of a provider's favourites among the picks and wants.
const Favourites = ":favourites"

// Song is a song spool knows, wanted by one or more lists.
type Song struct {
	ID          int64
	Track       provider.Track
	State       string
	Owner       string // the person whose library holds the file
	Path        string // relative to the owner's library
	SourceURL   string // the upload it came from, or the one a person picked
	Score       float64
	Candidates  []match.Candidate
	Attempts    int
	LastError   string
	NextTry     time.Time
	NavidromeID string
	Updated     time.Time
}

const songColumns = `id, track, state, owner, path, source_url, score, candidates, attempts, last_error, next_try, nd_id, updated`

func scanSong(row interface{ Scan(...any) error }) (Song, error) {
	var s Song
	var track, cands string
	var next, updated int64
	if err := row.Scan(&s.ID, &track, &s.State, &s.Owner, &s.Path, &s.SourceURL, &s.Score, &cands, &s.Attempts,
		&s.LastError, &next, &s.NavidromeID, &updated); err != nil {
		return s, err
	}
	if err := json.Unmarshal([]byte(track), &s.Track); err != nil {
		return s, err
	}
	if cands != "" {
		_ = json.Unmarshal([]byte(cands), &s.Candidates)
	}
	s.NextTry, s.Updated = time.Unix(next, 0), time.Unix(updated, 0)
	return s, nil
}

// Resolve returns the song a provider's track is, by the provider's id, then by ISRC, and
// creates it (waiting) when there is none. The provider's id is remembered either way.
func (s *Store) Resolve(ctx context.Context, providerName string, t provider.Track) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT song FROM song_ids WHERE provider = ? AND provider_id = ?`, providerName, t.ID).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if t.ISRC != "" {
		err = s.db.QueryRowContext(ctx, `SELECT id FROM songs WHERE isrc = ? ORDER BY id LIMIT 1`, strings.ToUpper(t.ISRC)).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	if id == 0 && t.MBID != "" {
		err = s.db.QueryRowContext(ctx, `SELECT id FROM songs WHERE mbid = ? ORDER BY id LIMIT 1`, strings.ToLower(t.MBID)).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, err
		}
	}
	if id == 0 {
		track, err := json.Marshal(t)
		if err != nil {
			return 0, err
		}
		res, err := s.db.ExecContext(ctx, `INSERT INTO songs (isrc, mbid, track, state, updated) VALUES (?, ?, ?, ?, ?)`,
			strings.ToUpper(t.ISRC), strings.ToLower(t.MBID), string(track), Waiting, s.now().Unix())
		if err != nil {
			return 0, err
		}
		if id, err = res.LastInsertId(); err != nil {
			return 0, err
		}
	}
	_, err = s.db.ExecContext(ctx, `INSERT OR IGNORE INTO song_ids (provider, provider_id, song) VALUES (?, ?, ?)`, providerName, t.ID, id)
	return id, err
}

// AddKnown records a song found in a library (taken over): done, at its path, with its ids.
func (s *Store) AddKnown(ctx context.Context, providerName string, t provider.Track, owner, path string) (int64, error) {
	id, err := s.Resolve(ctx, providerName, t)
	if err != nil {
		return 0, err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE songs SET state = ?, owner = ?, path = ?, updated = ? WHERE id = ? AND state != ?`,
		Done, owner, path, s.now().Unix(), id, Done)
	return id, err
}

// Song returns one song.
func (s *Store) Song(ctx context.Context, id int64) (Song, error) {
	song, err := scanSong(s.db.QueryRowContext(ctx, `SELECT `+songColumns+` FROM songs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return song, ErrNotFound
	}
	return song, err
}

// wantedBy is the one test of whether a song is wanted, in an EXISTS on songs, followed by
// the person's two arguments ("" for anyone): a list's want of it whose list its person still
// keeps (a pick). Wants of people no longer configured are removed by PruneWants, so a wanted
// song is always wanted through a configured person. Every count and line of the queue uses
// it, and so does the worker: what the queue shows is what it fetches.
const wantedBy = `SELECT 1 FROM wants JOIN picks USING (person, provider, list)
	WHERE wants.song = songs.id AND (? = '' OR wants.person = ?)`

// NextWaiting returns the waiting song to fetch next: one some kept list wants, whose time has
// come, the longest waiting first.
func (s *Store) NextWaiting(ctx context.Context) (Song, error) {
	song, err := scanSong(s.db.QueryRowContext(ctx, `SELECT `+songColumns+` FROM songs
		WHERE state = ? AND next_try <= ? AND EXISTS (`+wantedBy+`)
		ORDER BY next_try, id LIMIT 1`, Waiting, s.now().Unix(), "", ""))
	if errors.Is(err, sql.ErrNoRows) {
		return song, ErrNotFound
	}
	return song, err
}

// UpdateSong writes a song's state and what came with it.
func (s *Store) UpdateSong(ctx context.Context, song Song) error {
	var cands []byte
	if len(song.Candidates) > 0 {
		var err error
		if cands, err = json.Marshal(song.Candidates); err != nil {
			return err
		}
	}
	track, err := json.Marshal(song.Track)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE songs SET track = ?, isrc = ?, mbid = ?, state = ?, owner = ?, path = ?, source_url = ?,
		score = ?, candidates = ?, attempts = ?, last_error = ?, next_try = ?, nd_id = ?, updated = ? WHERE id = ?`,
		string(track), strings.ToUpper(song.Track.ISRC), strings.ToLower(song.Track.MBID), song.State, song.Owner, song.Path, song.SourceURL, song.Score, string(cands), song.Attempts,
		song.LastError, song.NextTry.Unix(), song.NavidromeID, s.now().Unix(), song.ID)
	return err
}

// FirstWanter is the person whose list wanted the song first (the earliest pick), who gets the
// file in their library.
func (s *Store) FirstWanter(ctx context.Context, song int64) (person, providerName string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT wants.person, wants.provider FROM wants
		JOIN picks USING (person, provider, list) WHERE wants.song = ? ORDER BY picks.rowid LIMIT 1`, song).Scan(&person, &providerName)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return person, providerName, err
}

// Pick is a list a person chose to keep: a playlist, or their favourites (Favourites).
type Pick struct {
	Person, Provider, List, Name string
	Version                      string
	Synced                       time.Time
	NavidromePlaylist            string
	LastError                    string
}

// Picks returns a person's picks ("" for everyone's).
func (s *Store) Picks(ctx context.Context, person string) ([]Pick, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT person, provider, list, name, version, synced, nd_playlist, last_error
		FROM picks WHERE ? = '' OR person = ? ORDER BY person, provider, rowid`, person, person)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Pick
	for rows.Next() {
		var p Pick
		var synced int64
		if err := rows.Scan(&p.Person, &p.Provider, &p.List, &p.Name, &p.Version, &synced, &p.NavidromePlaylist, &p.LastError); err != nil {
			return nil, err
		}
		p.Synced = time.Unix(synced, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetPicks makes the person's picks at a provider exactly these lists (id to name), keeping
// what is known of those that stay. Lists no longer picked lose their wants, and so does any
// list of the provider that has wants without a pick; their Navidrome playlists stay as they
// are.
func (s *Store) SetPicks(ctx context.Context, person, providerName string, lists map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `SELECT list FROM picks WHERE person = ? AND provider = ?`, person, providerName)
	if err != nil {
		return err
	}
	var old []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			_ = rows.Close()
			return err
		}
		old = append(old, l)
	}
	_ = rows.Close()
	for _, l := range old {
		if _, keep := lists[l]; !keep {
			if _, err := tx.ExecContext(ctx, `DELETE FROM picks WHERE person = ? AND provider = ? AND list = ?`, person, providerName, l); err != nil {
				return err
			}
		}
	}
	for l, name := range lists {
		if _, err := tx.ExecContext(ctx, `INSERT INTO picks (person, provider, list, name) VALUES (?, ?, ?, ?)
			ON CONFLICT (person, provider, list) DO UPDATE SET name = excluded.name`, person, providerName, l, name); err != nil {
			return err
		}
	}
	// By what is left picked, not by what was: wants whose pick went another way (an older
	// version's sync that wrote them after their list was unticked) go too.
	if _, err := tx.ExecContext(ctx, `DELETE FROM wants WHERE person = ? AND provider = ? AND NOT EXISTS
		(SELECT 1 FROM picks WHERE picks.person = wants.person AND picks.provider = wants.provider AND picks.list = wants.list)`,
		person, providerName); err != nil {
		return err
	}
	return tx.Commit()
}

// UpdatePick records a list's sync: its version, Navidrome playlist and last error.
func (s *Store) UpdatePick(ctx context.Context, p Pick) error {
	_, err := s.db.ExecContext(ctx, `UPDATE picks SET name = ?, version = ?, synced = ?, nd_playlist = ?, last_error = ?
		WHERE person = ? AND provider = ? AND list = ?`, p.Name, p.Version, p.Synced.Unix(), p.NavidromePlaylist, p.LastError,
		p.Person, p.Provider, p.List)
	return err
}

// SetWants replaces a list's songs, in order.
func (s *Store) SetWants(ctx context.Context, person, providerName, list string, songs []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM wants WHERE person = ? AND provider = ? AND list = ?`, person, providerName, list); err != nil {
		return err
	}
	// A list unticked while it was read keeps no wants.
	var picked int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM picks WHERE person = ? AND provider = ? AND list = ?`, person, providerName, list).Scan(&picked); err != nil {
		return err
	}
	if picked == 0 {
		return tx.Commit()
	}
	for i, id := range songs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO wants (person, provider, list, position, song) VALUES (?, ?, ?, ?, ?)`,
			person, providerName, list, i, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Wanted returns a list's songs in order.
func (s *Store) Wanted(ctx context.Context, person, providerName, list string) ([]Song, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+prefixed("songs.", songColumns)+` FROM wants JOIN songs ON songs.id = wants.song
		WHERE wants.person = ? AND wants.provider = ? AND wants.list = ? ORDER BY wants.position`, person, providerName, list)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

func prefixed(prefix, columns string) string {
	parts := strings.Split(columns, ", ")
	for i, p := range parts {
		parts[i] = prefix + p
	}
	return strings.Join(parts, ", ")
}

func collect(rows *sql.Rows) ([]Song, error) {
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

// SongsOf returns the songs a person's kept lists want ("" for anyone's) in the given states
// (none: all), the most recently changed first, at most limit.
func (s *Store) SongsOf(ctx context.Context, person string, states []string, limit int) ([]Song, error) {
	query := `SELECT ` + songColumns + ` FROM songs WHERE EXISTS (` + wantedBy + `)`
	args := []any{person, person}
	if len(states) > 0 {
		query += ` AND state IN (?` + strings.Repeat(", ?", len(states)-1) + `)`
		for _, st := range states {
			args = append(args, st)
		}
	}
	query += ` ORDER BY updated DESC, id DESC LIMIT ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	return collect(rows)
}

// Counts returns how many wanted songs are in each state, for a person ("" for everyone).
func (s *Store) Counts(ctx context.Context, person string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT state, COUNT(*) FROM songs WHERE EXISTS (`+wantedBy+`) GROUP BY state`, person, person)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// Wants says whether a person's kept lists want the song (a person may act only on their
// songs).
func (s *Store) Wants(ctx context.Context, person string, song int64) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM songs WHERE id = ? AND EXISTS (`+wantedBy+`)`, song, person, person).Scan(&n)
	return n > 0 && person != "", err
}

// PruneWants removes the wants that no longer count: of a list that is not picked any more,
// or of a person who is not among people (the configured ones). It returns how many went.
// The songs stay, with their files; they are just not wanted, so not in line. The picks of a
// person not configured are kept, but forget their last read, so that the person's lists are
// read again (and wanted again) when they come back.
func (s *Store) PruneWants(ctx context.Context, people []string) (int64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	query := `DELETE FROM wants WHERE NOT EXISTS (SELECT 1 FROM picks
		WHERE picks.person = wants.person AND picks.provider = wants.provider AND picks.list = wants.list)`
	args := make([]any, 0, len(people))
	if len(people) > 0 {
		in := ` person NOT IN (?` + strings.Repeat(", ?", len(people)-1) + `)`
		for _, p := range people {
			args = append(args, p)
		}
		query += ` OR` + in
		if _, err := tx.ExecContext(ctx, `UPDATE picks SET version = '', synced = 0 WHERE`+in, args...); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// NextDue is when the earliest waiting song that is wanted but not due yet comes up; false
// when none waits for a later try.
func (s *Store) NextDue(ctx context.Context) (time.Time, bool, error) {
	var next sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MIN(next_try) FROM songs WHERE state = ? AND next_try > ? AND EXISTS (`+wantedBy+`)`,
		Waiting, s.now().Unix(), "", "").Scan(&next)
	if err != nil || !next.Valid {
		return time.Time{}, false, err
	}
	return time.Unix(next.Int64, 0), true, nil
}

// Stars returns the songs spool starred for a person: song id to Navidrome id.
func (s *Store) Stars(ctx context.Context, person string) (map[int64]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT song, nd_id FROM stars WHERE person = ?`, person)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var nd string
		if err := rows.Scan(&id, &nd); err != nil {
			return nil, err
		}
		out[id] = nd
	}
	return out, rows.Err()
}

// SetStar records that spool starred (true) or unstarred (false) a song for a person.
func (s *Store) SetStar(ctx context.Context, person string, song int64, navidromeID string, starred bool) error {
	var err error
	if starred {
		_, err = s.db.ExecContext(ctx, `INSERT OR REPLACE INTO stars (person, song, nd_id) VALUES (?, ?, ?)`, person, song, navidromeID)
	} else {
		_, err = s.db.ExecContext(ctx, `DELETE FROM stars WHERE person = ? AND song = ?`, person, song)
	}
	return err
}

// Retry puts failed or skipped songs back in the queue (ids none: all of the person's failed).
func (s *Store) Retry(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE songs SET state = ?, attempts = 0, next_try = 0, last_error = '', updated = ?
		WHERE id = ? AND state IN (?, ?, ?)`, Waiting, s.now().Unix(), id, Failed, Skipped, Review)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("song %d cannot be retried now", id)
	}
	return nil
}

// Upload is a playlist a person uploaded as a file.
type Upload struct {
	ID         int64
	Person     string
	Name       string
	Favourites bool // its songs are favourites, not a playlist
	Tracks     []provider.Track
	Count      int
	Created    time.Time
}

// SaveUpload adds a person's upload, or replaces the one of the same name; it returns its id.
func (s *Store) SaveUpload(ctx context.Context, u Upload) (int64, error) {
	tracks, err := json.Marshal(u.Tracks)
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO uploads (person, name, favourites, tracks, created) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (person, name) DO UPDATE SET favourites = excluded.favourites, tracks = excluded.tracks, created = excluded.created
		RETURNING id`, u.Person, u.Name, u.Favourites, string(tracks), s.now().Unix()).Scan(&id)
	return id, err
}

// Uploads returns a person's uploads, without their tracks unless withTracks.
func (s *Store) Uploads(ctx context.Context, person string, withTracks bool) ([]Upload, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, favourites, tracks, created FROM uploads WHERE person = ? ORDER BY name`, person)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Upload
	for rows.Next() {
		u := Upload{Person: person}
		var tracks string
		var created int64
		if err := rows.Scan(&u.ID, &u.Name, &u.Favourites, &tracks, &created); err != nil {
			return nil, err
		}
		u.Created = time.Unix(created, 0)
		if err := json.Unmarshal([]byte(tracks), &u.Tracks); err != nil {
			return nil, err
		}
		u.Count = len(u.Tracks)
		if !withTracks {
			u.Tracks = nil
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// DeleteUpload removes one of the person's uploads.
func (s *Store) DeleteUpload(ctx context.Context, person string, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM uploads WHERE person = ? AND id = ?`, person, id)
	return err
}

// AddPick picks one more list for a person (an upload they just made), keeping the others.
func (s *Store) AddPick(ctx context.Context, person, providerName, list, name string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO picks (person, provider, list, name) VALUES (?, ?, ?, ?)
		ON CONFLICT (person, provider, list) DO UPDATE SET name = excluded.name`, person, providerName, list, name)
	return err
}

// DropFilesFavourites drops the files' favourites pick of a person (and its wants) when none
// of their uploads is a favourites file any more, in one step with that check.
func (s *Store) DropFilesFavourites(ctx context.Context, person string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM uploads WHERE person = ? AND favourites != 0`, person).Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	for _, q := range []string{
		`DELETE FROM picks WHERE person = ? AND provider = 'files' AND list = ?`,
		`DELETE FROM wants WHERE person = ? AND provider = 'files' AND list = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, person, Favourites); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RemovePick drops one of a person's picks and its wants, together.
func (s *Store) RemovePick(ctx context.Context, person, providerName, list string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM picks WHERE person = ? AND provider = ? AND list = ?`, person, providerName, list); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM wants WHERE person = ? AND provider = ? AND list = ?`, person, providerName, list); err != nil {
		return err
	}
	return tx.Commit()
}

// ListCounts are a person's picked lists' songs by state: list key (provider + "/" + list) to
// state to count.
func (s *Store) ListCounts(ctx context.Context, person string) (map[string]map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT wants.provider, wants.list, songs.state, COUNT(*) FROM wants
		JOIN picks USING (person, provider, list) JOIN songs ON songs.id = wants.song
		WHERE wants.person = ? GROUP BY wants.provider, wants.list, songs.state`, person)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]map[string]int{}
	for rows.Next() {
		var p, l, st string
		var n int
		if err := rows.Scan(&p, &l, &st, &n); err != nil {
			return nil, err
		}
		key := p + "/" + l
		if out[key] == nil {
			out[key] = map[string]int{}
		}
		out[key][st] = n
	}
	return out, rows.Err()
}

// StatesOf returns the state of the songs a provider's ids are (only those spool knows).
func (s *Store) StatesOf(ctx context.Context, providerName string, ids []string) (map[string]Song, error) {
	out := map[string]Song{}
	for _, id := range ids {
		song, err := scanSong(s.db.QueryRowContext(ctx, `SELECT `+prefixed("songs.", songColumns)+` FROM song_ids
			JOIN songs ON songs.id = song_ids.song WHERE song_ids.provider = ? AND song_ids.provider_id = ?`, providerName, id))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[id] = song
	}
	return out, nil
}

// Waiting counts the songs in line now (their time has come) and those waiting for a later try,
// of the lists of a person ("" for everyone's).
func (s *Store) Waiting(ctx context.Context, person string) (now, later int, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT
		COALESCE(SUM(CASE WHEN next_try <= ? THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN next_try > ? THEN 1 ELSE 0 END), 0)
		FROM songs WHERE state = ? AND EXISTS (`+wantedBy+`)`,
		s.now().Unix(), s.now().Unix(), Waiting, person, person).Scan(&now, &later)
	return now, later, err
}
