// SPDX-License-Identifier: GPL-3.0-or-later

// Package store keeps spool's state in one SQLite file: the people's provider connections
// (sealed) and the sign-ins in progress. Its schema grows by numbered migrations in the binary.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite" // the pure-Go driver: the binary builds with CGO_ENABLED=0
)

// migrations are applied in order, each once; a released one is never changed.
var migrations = []string{
	`CREATE TABLE connections (
		person TEXT NOT NULL,
		provider TEXT NOT NULL,
		sealed BLOB NOT NULL,
		account TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'ok',
		updated INTEGER NOT NULL,
		PRIMARY KEY (person, provider)
	);
	CREATE TABLE sign_ins (
		state TEXT PRIMARY KEY,
		person TEXT NOT NULL,
		provider TEXT NOT NULL,
		sealed BLOB NOT NULL,
		created INTEGER NOT NULL
	);`,
	// Songs and what wants them.
	`CREATE TABLE songs (
		id INTEGER PRIMARY KEY,
		isrc TEXT NOT NULL DEFAULT '',
		track TEXT NOT NULL,
		state TEXT NOT NULL,
		owner TEXT NOT NULL DEFAULT '',
		path TEXT NOT NULL DEFAULT '',
		source_url TEXT NOT NULL DEFAULT '',
		score REAL NOT NULL DEFAULT 0,
		candidates TEXT NOT NULL DEFAULT '',
		attempts INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		next_try INTEGER NOT NULL DEFAULT 0,
		nd_id TEXT NOT NULL DEFAULT '',
		updated INTEGER NOT NULL
	);
	CREATE INDEX songs_isrc ON songs (isrc) WHERE isrc != '';
	CREATE INDEX songs_state ON songs (state, next_try);
	CREATE TABLE song_ids (
		provider TEXT NOT NULL,
		provider_id TEXT NOT NULL,
		song INTEGER NOT NULL REFERENCES songs (id) ON DELETE CASCADE,
		PRIMARY KEY (provider, provider_id)
	);
	CREATE TABLE picks (
		person TEXT NOT NULL,
		provider TEXT NOT NULL,
		list TEXT NOT NULL,
		name TEXT NOT NULL,
		version TEXT NOT NULL DEFAULT '',
		synced INTEGER NOT NULL DEFAULT 0,
		nd_playlist TEXT NOT NULL DEFAULT '',
		last_error TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (person, provider, list)
	);
	CREATE TABLE wants (
		person TEXT NOT NULL,
		provider TEXT NOT NULL,
		list TEXT NOT NULL,
		position INTEGER NOT NULL,
		song INTEGER NOT NULL REFERENCES songs (id) ON DELETE CASCADE,
		PRIMARY KEY (person, provider, list, position)
	);
	CREATE INDEX wants_song ON wants (song);
	CREATE TABLE stars (
		person TEXT NOT NULL,
		song INTEGER NOT NULL,
		nd_id TEXT NOT NULL,
		PRIMARY KEY (person, song)
	);`,
	// Songs known by their MusicBrainz recording (ListenBrainz, Last.fm), and the playlists
	// people upload as files.
	`ALTER TABLE songs ADD COLUMN mbid TEXT NOT NULL DEFAULT '';
	CREATE INDEX songs_mbid ON songs (mbid) WHERE mbid != '';
	CREATE TABLE uploads (
		id INTEGER PRIMARY KEY,
		person TEXT NOT NULL,
		name TEXT NOT NULL,
		favourites INTEGER NOT NULL DEFAULT 0,
		tracks TEXT NOT NULL,
		created INTEGER NOT NULL,
		UNIQUE (person, name)
	);`,
	// The lists' history, each person's own copy of a song (library.shared: false), and the
	// uploads that come from the watched folder.
	`CREATE TABLE snapshots (
		id INTEGER PRIMARY KEY,
		person TEXT NOT NULL,
		provider TEXT NOT NULL,
		list TEXT NOT NULL,
		name TEXT NOT NULL,
		version TEXT NOT NULL,
		digest TEXT NOT NULL,
		tracks TEXT NOT NULL,
		taken INTEGER NOT NULL
	);
	CREATE INDEX snapshots_list ON snapshots (person, provider, list, taken);
	CREATE TABLE copies (
		song INTEGER NOT NULL REFERENCES songs (id) ON DELETE CASCADE,
		person TEXT NOT NULL,
		path TEXT NOT NULL,
		nd_id TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (song, person)
	);
	ALTER TABLE uploads ADD COLUMN watched INTEGER NOT NULL DEFAULT 0;`,
	// Each person's confirmation that they may keep copies of the music, with when and its
	// wording's version.
	`CREATE TABLE agreements (
		person TEXT PRIMARY KEY,
		version INTEGER NOT NULL,
		accepted INTEGER NOT NULL
	);`,
}

// ErrNotFound is returned when there is no such row.
var ErrNotFound = errors.New("not found")

// Store is the database.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Open opens (or creates) the database at path and brings its schema up to date.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	// One writer at a time is SQLite's rule; one connection keeps it simple and safe.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// DB is the database itself, for tests that set up what no method makes.
func (s *Store) DB() *sql.DB { return s.db }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	var version int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("the database is of a newer navidrome-spool (schema %d, this one knows %d)", version, len(migrations))
	}
	for i := version; i < len(migrations); i++ {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1)); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Ping checks that the database answers.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// Connection is a person's connection to a provider; Sealed holds its tokens.
type Connection struct {
	Person   string
	Provider string
	Sealed   []byte
	Account  string // the provider's name for the account, shown to the person
	Status   string // ok, or needs-sign-in
	Updated  time.Time
}

// Connection statuses.
const (
	StatusOK          = "ok"
	StatusNeedsSignIn = "needs-sign-in"
)

// SaveConnection creates or replaces a connection.
func (s *Store) SaveConnection(ctx context.Context, c Connection) error {
	if c.Status == "" {
		c.Status = StatusOK
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO connections (person, provider, sealed, account, status, updated)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (person, provider) DO UPDATE SET sealed = excluded.sealed, account = excluded.account,
			status = excluded.status, updated = excluded.updated`,
		c.Person, c.Provider, c.Sealed, c.Account, c.Status, s.now().Unix())
	return err
}

// SetStatus changes a connection's status only.
func (s *Store) SetStatus(ctx context.Context, person, provider, status string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE connections SET status = ?, updated = ? WHERE person = ? AND provider = ?`,
		status, s.now().Unix(), person, provider)
	return err
}

// GetConnection returns the person's connection to the provider, or ErrNotFound.
func (s *Store) GetConnection(ctx context.Context, person, provider string) (Connection, error) {
	c := Connection{Person: person, Provider: provider}
	var updated int64
	err := s.db.QueryRowContext(ctx, `SELECT sealed, account, status, updated FROM connections WHERE person = ? AND provider = ?`,
		person, provider).Scan(&c.Sealed, &c.Account, &c.Status, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	c.Updated = time.Unix(updated, 0)
	return c, err
}

// DeleteConnection removes the person's connection to the provider.
func (s *Store) DeleteConnection(ctx context.Context, person, provider string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM connections WHERE person = ? AND provider = ?`, person, provider)
	return err
}

// SignInTTL is how long a started sign-in may take before its state is refused.
const SignInTTL = 10 * time.Minute

// SignIn is a provider sign-in in progress: its state parameter, who started it, and its
// sealed secret (the PKCE verifier).
type SignIn struct {
	State    string
	Person   string
	Provider string
	Sealed   []byte
}

// StartSignIn records a sign-in and removes those older than SignInTTL.
func (s *Store) StartSignIn(ctx context.Context, in SignIn) error {
	now := s.now()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sign_ins WHERE created < ?`, now.Add(-SignInTTL).Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO sign_ins (state, person, provider, sealed, created) VALUES (?, ?, ?, ?, ?)`,
		in.State, in.Person, in.Provider, in.Sealed, now.Unix())
	return err
}

// TakeSignIn returns and removes the sign-in of that state, or ErrNotFound when there is none
// or it is older than SignInTTL. A state is good for one callback only.
func (s *Store) TakeSignIn(ctx context.Context, state string) (SignIn, error) {
	in := SignIn{State: state}
	var created int64
	err := s.db.QueryRowContext(ctx, `DELETE FROM sign_ins WHERE state = ? RETURNING person, provider, sealed, created`, state).
		Scan(&in.Person, &in.Provider, &in.Sealed, &created)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && s.now().Sub(time.Unix(created, 0)) > SignInTTL) {
		return SignIn{}, ErrNotFound
	}
	return in, err
}
