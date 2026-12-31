// SPDX-License-Identifier: GPL-3.0-or-later

// Package engine is spool's work: it reads each person's picked lists from their providers,
// fetches the songs that are missing into a library, and keeps the person's Navidrome
// playlists and stars as the lists are.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/metadata"
	"git.ciepiela.org/dawid/navidrome-spool/internal/navidrome"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// Finder searches the sources and downloads (source.YtDlp).
type Finder interface {
	Find(ctx context.Context, sources []string, t provider.Track) ([]match.Candidate, error)
	// Download reports the download's progress, 0 to 100, to progress as it goes.
	Download(ctx context.Context, c match.Candidate, dir string, kbps int, progress func(float64)) (string, error)
}

// Navidrome is what the engine asks of Navidrome as one person (navidrome.Client).
type Navidrome interface {
	Search(ctx context.Context, query string, count int) ([]navidrome.Song, error)
	Playlists(ctx context.Context) ([]navidrome.Playlist, error)
	Playlist(ctx context.Context, id string) (navidrome.Playlist, error)
	Create(ctx context.Context, name string, songs []string) (string, error)
	Replace(ctx context.Context, id string, songs []string) error
	Describe(ctx context.Context, id, name, comment string) error
	Starred(ctx context.Context) ([]string, error)
	Star(ctx context.Context, ids ...string) error
	Unstar(ctx context.Context, ids ...string) error
}

// Engine holds what the work needs.
type Engine struct {
	Config    *config.Config
	Store     *store.Store
	Box       *secret.Box
	Providers map[string]provider.Provider
	Source    Finder
	Meta      *metadata.Fetcher
	// Navidrome returns a client signed in as the person.
	Navidrome func(person config.Person) (Navidrome, error)
	Log       *slog.Logger
	// Sleep waits (tests make it return at once).
	Sleep func(ctx context.Context, d time.Duration) error
	Now   func() time.Time

	// ProxyUp is false while the proxy fails; the queue waits for it.
	ProxyUp atomic.Bool
	wake    chan struct{}
	syncReq chan string
	mu      sync.Mutex
	lastRun map[string]time.Time // person → their last sync
	dirty   map[string]bool      // persons whose Navidrome needs a look
	locks   map[string]*sync.Mutex
	current *Current
	// activity is what the worker does when it fetches nothing (Activity).
	activity Activity
	// noted are the reasons for skipping already logged (logOnce), so a skip is logged once.
	noted map[string]bool
	// heads are the files' album tags as last read (albums.go), by path.
	heads map[string]head
}

// The worker's states, for Activity.
const (
	Starting = "starting" // looking over the libraries before the first song
	Fetching = "fetching" // a song (Fetching says which)
	Pausing  = "pausing"  // between songs, or after a chunk of them
	Idle     = "idle"     // nothing is due
	Offline  = "offline"  // the home connection does not answer
)

// Activity is what the worker does now, for the queue page.
type Activity struct {
	State string
	Until time.Time // Pausing: when the pause ends; Idle: the next try, if one waits
	Chunk bool      // Pausing after a chunk of songs, not just one
}

// Activity says what the worker does now. It waits for the home connection only while it
// has a song to fetch: with nothing due, it is idle, whatever the proxy's last answer was.
func (e *Engine) Activity() Activity {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current != nil {
		if !e.ProxyUp.Load() {
			return Activity{State: Offline}
		}
		return Activity{State: Fetching}
	}
	switch {
	case e.activity.State == "":
		return Activity{State: Starting}
	case e.activity.State == Pausing && !e.now().Before(e.activity.Until):
		return Activity{State: Idle} // the pause is over; the worker looks at the queue
	}
	return e.activity
}

func (e *Engine) setActivity(a Activity) {
	e.mu.Lock()
	e.activity = a
	e.mu.Unlock()
}

// logOnce logs a skip the first time its key is seen, so the worker does not repeat it every
// round; forget lets it be logged again once things changed.
func (e *Engine) logOnce(key, msg string, args ...any) {
	e.mu.Lock()
	if e.noted == nil {
		e.noted = map[string]bool{}
	}
	seen := e.noted[key]
	e.noted[key] = true
	e.mu.Unlock()
	if !seen {
		e.log().Info(msg, args...)
	}
}

func (e *Engine) forget(key string) {
	e.mu.Lock()
	delete(e.noted, key)
	e.mu.Unlock()
}

// Current is the song the worker fetches now.
type Current struct {
	Song    store.Song
	Started time.Time
	Step    string  // searching, downloading, tagging
	Percent float64 // of the download, while downloading
}

func (e *Engine) setPercent(p float64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current != nil {
		e.current.Percent = p
	}
}

// SetFetchingForTest marks a song as being fetched (other packages' tests).
func (e *Engine) SetFetchingForTest(song *store.Song) { e.setCurrent(song, "downloading") }

// Fetching returns the song being fetched now, or nil.
func (e *Engine) Fetching() *Current {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.current == nil {
		return nil
	}
	c := *e.current
	return &c
}

func (e *Engine) setCurrent(song *store.Song, step string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if song == nil {
		e.current = nil
		return
	}
	if e.current == nil || e.current.Song.ID != song.ID {
		e.current = &Current{Song: *song, Started: e.now()}
	}
	if e.current.Step != step {
		e.current.Step, e.current.Percent = step, 0
	}
}

// Pace is the time one song takes on average in the queue, waits included: for the queue's
// estimate.
func (e *Engine) Pace() time.Duration {
	pause, chunk, chunkPause := time.Duration(e.Config.Queue.Pause), e.Config.Queue.Chunk, time.Duration(e.Config.Queue.ChunkPause)
	per := pause + 30*time.Second // a search and a download, about
	if chunk > 0 {
		per += (chunkPause - pause) / time.Duration(chunk)
	}
	return per
}

// personLock is the person's lock for their Navidrome reconcile.
func (e *Engine) personLock(person string) *sync.Mutex {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.locks == nil {
		e.locks = map[string]*sync.Mutex{}
	}
	if e.locks[person] == nil {
		e.locks[person] = &sync.Mutex{}
	}
	return e.locks[person]
}

// New returns an engine; set its fields before Run.
func New() *Engine {
	e := &Engine{wake: make(chan struct{}, 1), syncReq: make(chan string, 16), lastRun: map[string]time.Time{}, dirty: map[string]bool{}}
	e.ProxyUp.Store(true)
	return e
}

func (e *Engine) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (e *Engine) log() *slog.Logger {
	if e.Log != nil {
		return e.Log
	}
	return slog.Default()
}

// Wake makes the worker look at the queue now.
func (e *Engine) Wake() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// RequestSync asks for a person's sync soon ("" for everyone).
func (e *Engine) RequestSync(person string) {
	select {
	case e.syncReq <- person:
	default:
	}
}

// LastSync is when a person's lists were last read.
func (e *Engine) LastSync(person string) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastRun[person]
}

func (e *Engine) markDirty(person string) {
	e.mu.Lock()
	e.dirty[person] = true
	e.mu.Unlock()
}

// Conn opens a person's connection to a provider.
func (e *Engine) Conn(ctx context.Context, person, name string) (*provider.Conn, store.Connection, error) {
	c, err := e.Store.GetConnection(ctx, person, name)
	if err != nil {
		return nil, c, err
	}
	plain, err := e.Box.Open(c.Sealed, name+"/"+person)
	if err != nil {
		return nil, c, err
	}
	var token provider.Token
	if err := json.Unmarshal(plain, &token); err != nil {
		return nil, c, err
	}
	account := c.Account
	return &provider.Conn{Person: person, Token: token, Save: func(ctx context.Context, t provider.Token) error {
		return e.SaveToken(ctx, person, name, account, t)
	}}, c, nil
}

var errNeedsSignIn = errors.New("the connection needs a new sign-in")

// OpenConn opens the person's connection to a provider for work: a provider everyone has
// (files) needs none; one waiting for a new sign-in is errNeedsSignIn.
func (e *Engine) OpenConn(ctx context.Context, person, name string) (*provider.Conn, error) {
	if _, ok := e.Providers[name].(provider.Builtin); ok {
		return &provider.Conn{Person: person}, nil
	}
	conn, c, err := e.Conn(ctx, person, name)
	if err == nil && c.Status == store.StatusNeedsSignIn {
		return nil, errNeedsSignIn
	}
	return conn, err
}

// SaveToken stores a person's token for a provider, sealed.
func (e *Engine) SaveToken(ctx context.Context, person, name, account string, t provider.Token) error {
	plain, err := json.Marshal(t)
	if err != nil {
		return err
	}
	sealed, err := e.Box.Seal(plain, name+"/"+person)
	if err != nil {
		return err
	}
	return e.Store.SaveConnection(ctx, store.Connection{Person: person, Provider: name, Sealed: sealed, Account: account})
}

// SignInLost marks a connection as needing a new sign-in when the provider refused it.
func (e *Engine) SignInLost(ctx context.Context, person, name string, err error) {
	if errors.Is(err, provider.ErrSignIn) {
		if e2 := e.Store.SetStatus(ctx, person, name, store.StatusNeedsSignIn); e2 != nil {
			e.log().Error("status", "person", person, "provider", name, "error", e2)
		}
	}
}

// Run syncs everyone every interval (and when asked), fetches the queue's songs and keeps
// Navidrome up to date, until ctx ends.
func (e *Engine) Run(ctx context.Context) {
	e.pruneWants(ctx)
	for _, p := range e.Config.People {
		if err := e.Adopt(ctx, p); err != nil {
			e.log().Warn("adopt", "person", p.Name, "error", err)
		}
	}
	if n, err := e.EmbedLyrics(ctx); err != nil {
		e.log().Warn("lyrics into the files", "retagged", n, "error", err)
	} else if n > 0 {
		e.log().Info("lyrics into the files", "retagged", n)
	}
	go e.scheduler(ctx)
	go e.reconciler(ctx)
	e.worker(ctx)
}

func (e *Engine) scheduler(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		due := []string{}
		for _, p := range e.Config.People {
			if e.now().Sub(e.LastSync(p.Name)) >= time.Duration(e.Config.Sync.Interval) {
				due = append(due, p.Name)
			}
		}
		for _, name := range due {
			e.syncOne(ctx, name)
		}
		select {
		case <-ctx.Done():
			return
		case name := <-e.syncReq:
			if name == "" {
				for _, p := range e.Config.People {
					e.syncOne(ctx, p.Name)
				}
			} else {
				e.syncOne(ctx, name)
			}
		case <-tick.C:
		}
	}
}

func (e *Engine) syncOne(ctx context.Context, name string) {
	p, ok := e.Config.Person(name)
	if !ok {
		return
	}
	if err := e.SyncPerson(ctx, p); err != nil && ctx.Err() == nil {
		e.log().Warn("sync", "person", name, "error", err)
	}
	e.mu.Lock()
	e.lastRun[name] = e.now()
	e.mu.Unlock()
}

func (e *Engine) reconciler(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		e.mu.Lock()
		persons := e.dirty
		e.dirty = map[string]bool{}
		e.mu.Unlock()
		for name := range persons {
			p, ok := e.Config.Person(name)
			if !ok {
				continue
			}
			pending, err := e.Reconcile(ctx, p)
			if err != nil {
				e.log().Warn("navidrome", "person", name, "error", err)
			}
			if err != nil || pending > 0 {
				e.markDirty(name) // a song Navidrome has not scanned yet: again in a minute
			}
		}
	}
}

// SyncPerson reads the person's picked lists from each of their providers, records what they
// want, and brings Navidrome up to date with what is there.
func (e *Engine) SyncPerson(ctx context.Context, person config.Person) error {
	if err := e.ScanWatched(ctx, person); err != nil {
		e.log().Warn("watched folder", "person", person.Name, "error", err)
	}
	picks, err := e.Store.Picks(ctx, person.Name)
	if err != nil {
		return err
	}
	byProvider := map[string][]store.Pick{}
	for _, p := range picks {
		byProvider[p.Provider] = append(byProvider[p.Provider], p)
	}
	var firstErr error
	for name, ps := range byProvider {
		if err := e.syncProvider(ctx, person, name, ps); err != nil {
			e.SignInLost(ctx, person.Name, name, err)
			firstErr = errors.Join(firstErr, fmt.Errorf("%s: %w", name, err))
		}
	}
	e.pruneWants(ctx)
	e.Wake()
	if err := e.copyWanted(ctx, person); err != nil {
		firstErr = errors.Join(firstErr, err)
	}
	if _, err := e.Reconcile(ctx, person); err != nil {
		firstErr = errors.Join(firstErr, err)
		e.markDirty(person.Name)
	}
	return firstErr
}

// pruneWants removes the wants no kept list of a configured person has any more, so that
// their songs leave the queue (the songs and their files stay).
func (e *Engine) pruneWants(ctx context.Context) {
	people := make([]string, 0, len(e.Config.People))
	for _, p := range e.Config.People {
		people = append(people, p.Name)
	}
	n, err := e.Store.PruneWants(ctx, people)
	if err != nil {
		e.log().Warn("prune wants", "error", err)
	} else if n > 0 {
		e.log().Info("songs of lists no longer kept leave the queue", "entries", n)
	}
}

func (e *Engine) syncProvider(ctx context.Context, person config.Person, name string, picks []store.Pick) error {
	p, ok := e.Providers[name]
	if !ok {
		return nil
	}
	conn, err := e.OpenConn(ctx, person.Name, name)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, errNeedsSignIn) {
		return nil
	}
	if err != nil {
		return err
	}
	var lists map[string]provider.Playlist
	for _, pick := range picks {
		var tracks []provider.Track
		if pick.List == store.Favourites {
			tracks, err = p.Favourites(ctx, conn)
		} else {
			if lists == nil {
				all, err := p.Playlists(ctx, conn)
				if err != nil {
					return err
				}
				lists = map[string]provider.Playlist{}
				for _, l := range all {
					lists[l.ID] = l
				}
			}
			l, found := lists[pick.List]
			switch {
			case !found:
				pick.LastError = "the playlist is gone at " + p.Display()
			case !l.Readable:
				pick.LastError = l.Why
			case l.Version != "" && l.Version == pick.Version && e.now().Sub(pick.Synced) < 24*time.Hour:
				continue // unchanged since the last read
			default:
				pick.Name = l.Name
				tracks, err = p.Items(ctx, conn, l.ID)
				pick.Version = l.Version
			}
			if !found || !l.Readable {
				pick.Synced = e.now()
				if err := e.Store.UpdatePick(ctx, pick); err != nil {
					return err
				}
				continue
			}
		}
		if errors.Is(err, provider.ErrSignIn) {
			return err
		}
		if err != nil {
			pick.LastError = err.Error()
			_ = e.Store.UpdatePick(ctx, pick)
			continue
		}
		ids := make([]int64, 0, len(tracks))
		seen := map[int64]bool{}
		for _, t := range tracks {
			if t.Unavailable != "" || t.ID == "" {
				continue
			}
			id, err := e.Store.Resolve(ctx, name, t)
			if err != nil {
				return err
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if err := e.Store.SetWants(ctx, person.Name, name, pick.List, ids); err != nil {
			return err
		}
		if _, err := e.Store.RecordSnapshot(ctx, store.Snapshot{Person: person.Name, Provider: name, List: pick.List,
			Name: pick.Name, Version: pick.Version, Tracks: tracks}); err != nil {
			return err
		}
		pick.LastError, pick.Synced = "", e.now()
		if err := e.Store.UpdatePick(ctx, pick); err != nil {
			return err
		}
	}
	return nil
}
