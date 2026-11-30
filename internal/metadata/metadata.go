// SPDX-License-Identifier: GPL-3.0-or-later

// Package metadata adds to what a provider says about a song: MusicBrainz identifiers (by
// ISRC), a cover from the Cover Art Archive, synced lyrics from LRCLIB, and images by address
// (docs/design.md, Metadata). Every request goes through the metadata proxy; MusicBrainz is
// asked at most once a second, with a User-Agent naming spool and the operator's contact.
package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// Fetcher asks the metadata services.
type Fetcher struct {
	HTTP        *http.Client
	UserAgent   string // "navidrome-spool/<version> ( <contact> )"
	MusicBrainz string // https://musicbrainz.org/ws/2
	CoverArt    string // https://coverartarchive.org
	LRCLIB      string // https://lrclib.net/api
	Lyrics      bool

	mu   sync.Mutex
	last time.Time
	// plainHTTP lets tests' servers answer image requests without TLS.
	plainHTTP bool
}

// New returns a Fetcher with the services' addresses.
func New(client *http.Client, version, contact string, lyrics bool) *Fetcher {
	ua := "navidrome-spool/" + version + " ( https://git.ciepiela.org/dawid/navidrome-spool )"
	if contact != "" {
		ua = "navidrome-spool/" + version + " ( " + contact + " )"
	}
	return &Fetcher{HTTP: client, UserAgent: ua, MusicBrainz: "https://musicbrainz.org/ws/2",
		CoverArt: "https://coverartarchive.org", LRCLIB: "https://lrclib.net/api", Lyrics: lyrics}
}

var errNone = errors.New("not found")

func (f *Fetcher) get(ctx context.Context, address string, limit int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", f.UserAgent)
	req.Header.Set("Accept", "application/json, image/*;q=0.9")
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", errNone
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%s: HTTP %d", strings.SplitN(address, "?", 2)[0], resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(b)) > limit {
		return nil, "", errors.New("answer too large")
	}
	return b, resp.Header.Get("Content-Type"), nil
}

// IDs are a song's MusicBrainz identifiers; empty fields are unknown.
type IDs struct {
	Recording, Release, ReleaseGroup string
	Artists, AlbumArtists            []string
}

// waitTurn keeps to MusicBrainz's one request a second.
func (f *Fetcher) waitTurn(ctx context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if wait := time.Until(f.last.Add(1100 * time.Millisecond)); wait > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
	f.last = time.Now()
	return nil
}

type credit struct {
	Name   string `json:"name"`
	Artist struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"artist"`
	JoinPhrase string `json:"joinphrase"`
}

type mbRecording struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Length   int      `json:"length"`
	Score    int      `json:"score"`
	ISRCs    []string `json:"isrcs"`
	Credit   []credit `json:"artist-credit"`
	Releases []struct {
		ID     string   `json:"id"`
		Title  string   `json:"title"`
		Status string   `json:"status"`
		Date   string   `json:"date"`
		Credit []credit `json:"artist-credit"`
		Group  struct {
			ID   string `json:"id"`
			Type string `json:"primary-type"`
		} `json:"release-group"`
	} `json:"releases"`
}

// recordings asks MusicBrainz for the song's recordings: by its MusicBrainz id, else by ISRC.
func (f *Fetcher) recordings(ctx context.Context, t provider.Track) ([]mbRecording, error) {
	const inc = "artist-credits+releases+release-groups+isrcs"
	var address string
	switch {
	case t.MBID != "":
		address = f.MusicBrainz + "/recording/" + url.PathEscape(strings.ToLower(t.MBID)) + "?fmt=json&inc=" + inc
	case t.ISRC != "":
		address = f.MusicBrainz + "/isrc/" + url.PathEscape(strings.ToUpper(t.ISRC)) + "?fmt=json&inc=" + inc
	default:
		return nil, nil
	}
	if err := f.waitTurn(ctx); err != nil {
		return nil, err
	}
	b, _, err := f.get(ctx, address, 4<<20)
	if errors.Is(err, errNone) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if t.MBID != "" {
		var r mbRecording
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		return []mbRecording{r}, nil
	}
	var body struct {
		Recordings []mbRecording `json:"recordings"`
	}
	err = json.Unmarshal(b, &body)
	return body.Recordings, err
}

// search finds a recording by its artist and title (and length): for songs a provider names
// without an ISRC or a MusicBrainz id (a playlist file, Last.fm). Only a sure hit counts.
func (f *Fetcher) search(ctx context.Context, t provider.Track) ([]mbRecording, error) {
	if t.Title == "" || len(t.Artists) == 0 {
		return nil, nil
	}
	quote := func(s string) string { return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"` }
	q := "recording:" + quote(t.Title) + " AND artist:" + quote(t.Artists[0])
	if err := f.waitTurn(ctx); err != nil {
		return nil, err
	}
	b, _, err := f.get(ctx, f.MusicBrainz+"/recording?fmt=json&limit=10&query="+url.QueryEscape(q), 4<<20)
	if err != nil {
		if errors.Is(err, errNone) {
			return nil, nil
		}
		return nil, err
	}
	var body struct {
		Recordings []mbRecording `json:"recordings"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return nil, err
	}
	var sure []mbRecording
	title := strings.Join(match.Normalise(t.Title), " ")
	for _, r := range body.Recordings {
		if r.Score >= 90 && strings.Join(match.Normalise(r.Title), " ") == title &&
			(t.Duration == 0 || r.Length == 0 || (time.Duration(r.Length)*time.Millisecond-t.Duration).Abs() <= 5*time.Second) {
			sure = append(sure, r)
		}
	}
	return sure, nil
}

// pick chooses the recording whose length fits the track and the release whose title is the
// album's (an official album first); ok is false when there is none.
func pick(t provider.Track, recs []mbRecording) (rec mbRecording, ids IDs, release int, ok bool) {
	var best *mbRecording
	for i, r := range recs {
		if best == nil || closer(t, r, *best) {
			best = &recs[i]
		}
	}
	if best == nil {
		return rec, ids, -1, false
	}
	ids = IDs{Recording: best.ID}
	for _, c := range best.Credit {
		ids.Artists = append(ids.Artists, c.Artist.ID)
	}
	album := strings.Join(match.Normalise(t.Album), " ")
	score, release := -1, -1
	for i, rel := range best.Releases {
		s := 0
		if album != "" && strings.Join(match.Normalise(rel.Title), " ") == album {
			s += 8
		}
		if rel.Status == "Official" {
			s += 2
		}
		if rel.Group.Type == "Album" {
			s += 2
		}
		if len(t.ReleaseDate) >= 4 && strings.HasPrefix(rel.Date, t.ReleaseDate[:4]) {
			s++
		}
		if s > score {
			score, release = s, i
			ids.Release, ids.ReleaseGroup = rel.ID, rel.Group.ID
			ids.AlbumArtists = nil
			for _, c := range rel.Credit {
				ids.AlbumArtists = append(ids.AlbumArtists, c.Artist.ID)
			}
		}
	}
	return *best, ids, release, true
}

// Lookup looks the song up in MusicBrainz (by its MusicBrainz id, else its ISRC) and returns
// the identifiers of the recording whose length fits and of the release that is its album;
// ok is false when MusicBrainz does not know it.
func (f *Fetcher) Lookup(ctx context.Context, t provider.Track) (IDs, bool, error) {
	recs, err := f.recordings(ctx, t)
	if err != nil || len(recs) == 0 {
		return IDs{}, false, err
	}
	_, ids, _, ok := pick(t, recs)
	return ids, ok, nil
}

// Enrich fills in what a provider left out (album, artists, length, ISRC, date, the MusicBrainz
// id) from MusicBrainz: by the song's MusicBrainz id or ISRC, else a sure hit of a search by
// artist and title. What the provider gave is kept.
func (f *Fetcher) Enrich(ctx context.Context, t provider.Track) (provider.Track, error) {
	recs, err := f.recordings(ctx, t)
	if err == nil && len(recs) == 0 && t.MBID == "" && t.ISRC == "" {
		recs, err = f.search(ctx, t)
	}
	if err != nil || len(recs) == 0 {
		return t, err
	}
	rec, _, release, ok := pick(t, recs)
	if !ok {
		return t, nil
	}
	if t.MBID == "" {
		t.MBID = rec.ID
	}
	if t.Title == "" {
		t.Title = rec.Title
	}
	if len(t.Artists) == 0 {
		for _, c := range rec.Credit {
			name := c.Name
			if name == "" {
				name = c.Artist.Name
			}
			t.Artists = append(t.Artists, name)
		}
	}
	if t.Duration == 0 && rec.Length > 0 {
		t.Duration = time.Duration(rec.Length) * time.Millisecond
	}
	if t.ISRC == "" && len(rec.ISRCs) > 0 {
		t.ISRC = rec.ISRCs[0]
	}
	if release >= 0 {
		rel := rec.Releases[release]
		if t.Album == "" {
			t.Album = rel.Title
		}
		if t.ReleaseDate == "" {
			t.ReleaseDate = rel.Date
		}
		if len(t.AlbumArtists) == 0 {
			for _, c := range rel.Credit {
				name := c.Name
				if name == "" {
					name = c.Artist.Name
				}
				t.AlbumArtists = append(t.AlbumArtists, name)
			}
		}
	}
	return t, nil
}

// closer says whether a is a better fit for the track than b: its length nearer.
func closer(t provider.Track, a, b mbRecording) bool {
	d := func(r mbRecording) time.Duration {
		if r.Length == 0 {
			return time.Hour
		}
		return (time.Duration(r.Length)*time.Millisecond - t.Duration).Abs()
	}
	return d(a) < d(b)
}

// Image fetches an image (JPEG or PNG, 10 MB at most) and returns it with its type.
func (f *Fetcher) Image(ctx context.Context, address string) ([]byte, string, error) {
	u, err := url.Parse(address)
	if err != nil || (u.Scheme != "https" && (!f.plainHTTP || u.Scheme != "http")) {
		return nil, "", fmt.Errorf("not an https image address: %q", address)
	}
	b, kind, err := f.get(ctx, address, 10<<20)
	if err != nil {
		return nil, "", err
	}
	switch {
	case len(b) > 3 && b[0] == 0xff && b[1] == 0xd8:
		kind = "image/jpeg"
	case len(b) > 8 && string(b[1:4]) == "PNG":
		kind = "image/png"
	default:
		return nil, "", fmt.Errorf("not a JPEG or PNG image (%s)", kind)
	}
	return b, kind, nil
}

// Cover returns the release's front cover from the Cover Art Archive at up to 1200 px, or
// none.
func (f *Fetcher) Cover(ctx context.Context, release string) ([]byte, string, error) {
	if release == "" {
		return nil, "", errNone
	}
	return f.Image(ctx, f.CoverArt+"/release/"+url.PathEscape(release)+"/front-1200")
}

// LyricsFor returns the song's synced lyrics (LRC), else its plain lyrics, else "".
func (f *Fetcher) LyricsFor(ctx context.Context, t provider.Track) (string, error) {
	if !f.Lyrics || len(t.Artists) == 0 {
		return "", nil
	}
	q := url.Values{"artist_name": {t.Artists[0]}, "track_name": {t.Title}, "album_name": {t.Album},
		"duration": {fmt.Sprint(int(t.Duration.Round(time.Second).Seconds()))}}
	b, _, err := f.get(ctx, f.LRCLIB+"/get?"+q.Encode(), 1<<20)
	if errors.Is(err, errNone) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var body struct {
		Synced       string `json:"syncedLyrics"`
		Plain        string `json:"plainLyrics"`
		Instrumental bool   `json:"instrumental"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return "", err
	}
	if body.Synced != "" {
		return body.Synced, nil
	}
	return body.Plain, nil
}

// IsNone says whether an error only means the service has nothing.
func IsNone(err error) bool { return errors.Is(err, errNone) }
