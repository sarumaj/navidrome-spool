// SPDX-License-Identifier: GPL-3.0-or-later

package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/library"
	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/metadata"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/source"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
	"git.ciepiela.org/dawid/navidrome-spool/internal/tags"
)

// staging is where downloads wait for their tags, inside the library's volume (not /tmp,
// which may be a RAM disk counted as memory).
const staging = ".spool/tmp"

// reviewCandidates is how many candidates a song waiting for review keeps.
const reviewCandidates = 6

// worker fetches the waiting songs one at a time, paced, until ctx ends.
func (e *Engine) worker(ctx context.Context) {
	done := 0
	for ctx.Err() == nil {
		song, err := e.Store.NextWaiting(ctx)
		if errors.Is(err, store.ErrNotFound) {
			next, _, _ := e.Store.NextDue(ctx)
			e.setActivity(Activity{State: Idle, Until: next})
			select {
			case <-ctx.Done():
				return
			case <-e.wake:
			case <-time.After(time.Minute):
			}
			continue
		}
		if err != nil {
			e.log().Error("queue", "error", err)
			_ = e.sleep(ctx, time.Minute)
			continue
		}
		fetched := e.Fetch(ctx, song)
		e.setCurrent(nil, "")
		if !fetched {
			continue
		}
		done++
		pause, chunk := time.Duration(e.Config.Queue.Pause), false
		if e.Config.Queue.Chunk > 0 && done%e.Config.Queue.Chunk == 0 {
			pause, chunk = time.Duration(e.Config.Queue.ChunkPause), true
		}
		e.setActivity(Activity{State: Pausing, Until: e.now().Add(pause), Chunk: chunk})
		_ = e.sleep(ctx, pause)
	}
}

// Fetch searches, downloads, tags and files one song; it says whether it went to a source
// (so that the queue pauses after it).
func (e *Engine) Fetch(ctx context.Context, song store.Song) bool {
	ownerName, providerName, err := e.Store.FirstWanter(ctx, song.ID)
	owner, ok := e.Config.Person(ownerName)
	if err != nil || !ok {
		// Nobody configured wants it any more (a person removed, a list unticked meanwhile): it
		// waits an hour instead of coming back at once and holding the queue.
		song.NextTry = e.now().Add(time.Hour)
		song.LastError = "no list of a configured person wants it"
		if err := e.Store.UpdateSong(ctx, song); err != nil {
			e.log().Error("save", "error", err)
		}
		e.logOnce(fmt.Sprintf("nobody/%d", song.ID), "skipped: no kept list of a configured person wants it",
			"song", song.ID, "title", song.Track.Title)
		return false
	}
	log := e.log().With("song", song.ID, "title", song.Track.Title)
	if agreed, err := e.Store.Agreed(ctx, owner.Name); err != nil || !agreed {
		// Nothing is fetched before the person confirmed they may keep it (the library page asks).
		song.NextTry = e.now().Add(time.Hour)
		song.LastError = "waiting for " + owner.Name + "'s confirmation on the library page"
		_ = e.Store.UpdateSong(ctx, song)
		e.logOnce("agree/"+owner.Name, "skipped: waiting for the person's confirmation on the library page",
			"person", owner.Name, "song", song.ID)
		return false
	}
	e.forget("agree/" + owner.Name)
	e.forget(fmt.Sprintf("nobody/%d", song.ID))
	e.setCurrent(&song, "searching")
	// What the provider left out (an album, a length, an ISRC), from MusicBrainz, before the
	// search: it scores better and files better.
	if e.Meta != nil && (song.Track.Album == "" || song.Track.Duration == 0 || (song.Track.ISRC == "" && song.Track.MBID != "")) {
		if enriched, err := e.Meta.Enrich(ctx, song.Track); err != nil {
			log.Info("musicbrainz", "error", err)
		} else {
			song.Track = enriched
		}
	}
	var cands []match.Candidate
	if song.SourceURL != "" {
		// A person picked the upload.
		cands = []match.Candidate{{Source: "picked", URL: song.SourceURL, Score: 100}}
	} else {
		cands, err = e.Source.Find(ctx, e.Config.Sources, song.Track)
		if e.proxyDown(ctx, err) {
			return false
		}
		if err != nil {
			e.failed(ctx, song, err)
			return true
		}
		if len(cands) == 0 || cands[0].Score < e.Config.Match.Auto {
			song.State, song.Candidates = store.Review, cands[:min(len(cands), reviewCandidates)]
			if len(cands) > 0 {
				song.Score = cands[0].Score
			}
			song.LastError = "no upload scored high enough"
			if err := e.Store.UpdateSong(ctx, song); err != nil {
				log.Error("save", "error", err)
			}
			log.Info("review", "best", song.Score)
			return true
		}
	}
	dir := filepath.Join(owner.Library, staging)
	e.setCurrent(&song, "downloading")
	var file string
	var used match.Candidate
	for i, c := range cands {
		if i >= 3 || c.Score < e.Config.Match.Auto {
			break
		}
		file, err = e.Source.Download(ctx, c, dir, e.Config.Audio.Bitrate, e.setPercent)
		if e.proxyDown(ctx, err) {
			return false
		}
		if err == nil {
			used = c
			break
		}
		log.Info("candidate failed", "url", c.URL, "error", err)
		if !errors.Is(err, source.ErrSource) {
			break
		}
		_ = e.sleep(ctx, 5*time.Second)
	}
	if file == "" {
		e.failed(ctx, song, err)
		return true
	}
	e.setCurrent(&song, "tagging")
	path, err := e.finish(ctx, song, owner, providerName, file, used)
	if err != nil {
		_ = os.Remove(file)
		e.failed(ctx, song, err)
		return true
	}
	song.State, song.Owner, song.Path, song.SourceURL, song.Score = store.Done, owner.Name, path, used.URL, used.Score
	song.Candidates, song.LastError, song.NavidromeID = nil, "", ""
	if err := e.Store.UpdateSong(ctx, song); err != nil {
		log.Error("save", "error", err)
	}
	log.Info("fetched", "path", path, "source", used.Source, "score", int(used.Score))
	if err := e.ensureCopies(ctx, song); err != nil {
		log.Warn("copies", "error", err)
	}
	e.markWanters(ctx, song.ID)
	return true
}

func (e *Engine) markWanters(ctx context.Context, song int64) {
	for _, p := range e.Config.People {
		if ok, _ := e.Store.Wants(ctx, p.Name, song); ok {
			e.markDirty(p.Name)
		}
	}
}

// proxyDown waits a minute when the proxy fails, so that songs are not failed for it.
func (e *Engine) proxyDown(ctx context.Context, err error) bool {
	if !errors.Is(err, source.ErrProxy) {
		e.ProxyUp.Store(true)
		return false
	}
	if e.ProxyUp.Swap(false) {
		e.log().Warn("the proxy fails; the queue waits", "error", err)
	}
	_ = e.sleep(ctx, time.Minute)
	return true
}

// failed counts an attempt and waits longer each time; after max_attempts the song waits for
// a person.
func (e *Engine) failed(ctx context.Context, song store.Song, err error) {
	if ctx.Err() != nil {
		return // spool is stopping: not the song's fault
	}
	song.Attempts++
	msg := "unknown"
	if err != nil {
		msg = err.Error()
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	song.LastError = msg
	song.NextTry = e.now().Add(time.Duration(song.Attempts*song.Attempts) * 10 * time.Minute)
	if song.Attempts >= e.Config.Queue.MaxAttempts {
		song.State = store.Failed
	}
	if err := e.Store.UpdateSong(ctx, song); err != nil {
		e.log().Error("save", "error", err)
	}
	e.log().Info("fetch failed", "song", song.ID, "attempts", song.Attempts, "error", msg)
}

// finish tags the downloaded file and moves it into the owner's library, with the album's cover,
// the artist's picture and the lyrics beside it; it returns the path relative to the library.
func (e *Engine) finish(ctx context.Context, song store.Song, owner config.Person, providerName, file string, used match.Candidate) (string, error) {
	t := song.Track
	c := tags.Comments{}
	c.Set("TITLE", t.Title)
	c.Set("ARTIST", strings.Join(t.Artists, "; "))
	c.Set("ARTISTS", t.Artists...)
	c.Set("ALBUM", t.Album)
	albumArtists := t.AlbumArtists
	if len(albumArtists) == 0 {
		albumArtists = t.Artists[:min(1, len(t.Artists))]
	}
	c.Set("ALBUMARTIST", strings.Join(albumArtists, "; "))
	if t.TrackNumber > 0 {
		c.Set("TRACKNUMBER", strconv.Itoa(t.TrackNumber))
	}
	if t.TrackTotal > 0 {
		c.Set("TRACKTOTAL", strconv.Itoa(t.TrackTotal))
	}
	if t.DiscNumber > 0 {
		c.Set("DISCNUMBER", strconv.Itoa(t.DiscNumber))
	}
	c.Set("DATE", t.ReleaseDate)
	c.Set("ORIGINALDATE", t.ReleaseDate)
	c.Set("ISRC", strings.ToUpper(t.ISRC))
	if len(albumArtists) == 1 && strings.EqualFold(albumArtists[0], "Various Artists") {
		c.Set("COMPILATION", "1")
	}
	c.Set("SPOOL_"+strings.ToUpper(providerName)+"_TRACK_ID", t.ID)
	c.Set("SPOOL_SOURCE", used.URL)

	var cover []byte
	var coverType string
	if e.Meta != nil {
		ids, found, err := e.Meta.Lookup(ctx, t)
		if err != nil {
			e.log().Info("musicbrainz", "song", song.ID, "error", err)
		}
		if found {
			c.Set("MUSICBRAINZ_TRACKID", ids.Recording)
			c.Set("MUSICBRAINZ_ALBUMID", ids.Release)
			c.Set("MUSICBRAINZ_RELEASEGROUPID", ids.ReleaseGroup)
			c.Set("MUSICBRAINZ_ARTISTID", ids.Artists...)
			c.Set("MUSICBRAINZ_ALBUMARTISTID", ids.AlbumArtists...)
			cover, coverType, err = e.Meta.Cover(ctx, ids.Release)
			if err != nil && !metadata.IsNone(err) {
				e.log().Info("cover art archive", "song", song.ID, "error", err)
			}
		}
		if cover == nil && t.CoverURL != "" {
			if cover, coverType, err = e.Meta.Image(ctx, t.CoverURL); err != nil {
				e.log().Info("cover", "song", song.ID, "error", err)
			}
		}
	}
	if cover != nil {
		c.Set("METADATA_BLOCK_PICTURE", tags.Picture(coverType, cover, 0, 0))
	}
	// The lyrics in the file too: Navidrome's web player shows only those (and only synced
	// ones); the apps get the .lrc beside it.
	var lyrics string
	if e.Meta != nil {
		var err error
		if lyrics, err = e.Meta.LyricsFor(ctx, t); err != nil {
			e.log().Info("lyrics", "song", song.ID, "error", err)
		}
		c.Set("LYRICS", lyrics)
	}
	if e.Config.ReplayGain.Enabled {
		if l, err := tags.Measure(ctx, e.Config.ReplayGain.FFmpeg, file); err != nil {
			e.log().Info("replaygain", "song", song.ID, "error", err)
		} else {
			c.SetReplayGain(l)
		}
	}
	if err := tags.Write(file, c); err != nil {
		return "", err
	}

	rel := library.Path(t)
	full, err := library.Inside(owner.Library, rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil { //nolint:gosec // music is read by Navidrome
		return "", err
	}
	for n := 2; ; n++ {
		_, err := os.Stat(full)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		if n > 1000 {
			return "", fmt.Errorf("no free name for %s", rel)
		}
		// Another song of the same name: keep both.
		rel = strings.TrimSuffix(library.Path(t), ".opus") + fmt.Sprintf(" (%d).opus", n)
		full = filepath.Join(owner.Library, rel)
	}
	if err := os.Rename(file, full); err != nil {
		return "", err
	}
	_ = os.Chmod(full, 0o644) //nolint:gosec // read by Navidrome
	if cover != nil {
		name := "cover.jpg"
		if coverType == "image/png" {
			name = "cover.png"
		}
		writeIfMissing(filepath.Join(filepath.Dir(full), name), cover)
	}
	if lyrics != "" {
		writeIfMissing(strings.TrimSuffix(full, ".opus")+".lrc", []byte(lyrics))
	}
	if e.Meta != nil {
		e.artistImage(ctx, owner, providerName, t, filepath.Dir(filepath.Dir(full)))
	}
	return rel, nil
}

// artistImage saves the artist's picture as artist.jpg in the artist's folder, once.
func (e *Engine) artistImage(ctx context.Context, owner config.Person, providerName string, t provider.Track, dir string) {
	path := filepath.Join(dir, "artist.jpg")
	if _, err := os.Stat(path); err == nil || len(t.ArtistIDs) == 0 {
		return
	}
	imager, ok := e.Providers[providerName].(provider.ArtistImager)
	if !ok {
		return
	}
	conn, err := e.OpenConn(ctx, owner.Name, providerName)
	if err != nil {
		return
	}
	address, err := imager.ArtistImage(ctx, conn, t.ArtistIDs[0])
	if err != nil || address == "" {
		return
	}
	img, kind, err := e.Meta.Image(ctx, address)
	if err != nil || kind != "image/jpeg" {
		return
	}
	writeIfMissing(path, img)
}

func writeIfMissing(path string, data []byte) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) //nolint:gosec // read by Navidrome
	if err != nil {
		return
	}
	_, _ = f.Write(data)
	_ = f.Close()
}

// Adopt takes the songs already in a person's library: files spool tagged with a provider's id
// (SPOOL_<PROVIDER>_TRACK_ID), so that a database lost or started anew does not fetch them again.
func (e *Engine) Adopt(ctx context.Context, person config.Person) error {
	found := 0
	err := filepath.WalkDir(person.Library, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // an unreadable folder is skipped, not the walk
		}
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && path != person.Library {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".opus") {
			return nil
		}
		c, err := tags.Read(path)
		if err != nil {
			return nil //nolint:nilerr // not an Opus file spool can read: left alone
		}
		ids := identities(c)
		if len(ids) == 0 {
			return nil
		}
		rel, err := filepath.Rel(person.Library, path)
		if err != nil {
			return nil //nolint:nilerr // cannot happen inside the walk
		}
		t := provider.Track{Title: c.Get("TITLE"), Album: c.Get("ALBUM"), ISRC: c.Get("ISRC"),
			MBID: c.Get("MUSICBRAINZ_TRACKID"), Artists: c["ARTISTS"]}
		if len(t.Artists) == 0 && c.Get("ARTIST") != "" {
			t.Artists = strings.Split(c.Get("ARTIST"), "; ")
		}
		for providerName, id := range ids {
			t.ID = id
			song, err := e.Store.AddKnown(ctx, providerName, t, person.Name, rel)
			if err != nil {
				return err
			}
			// Without shared libraries, a song another person's library holds is this one's copy.
			if !e.Config.Shared() {
				if s, err := e.Store.Song(ctx, song); err == nil && s.Owner != person.Name {
					if err := e.Store.SaveCopy(ctx, store.Copy{Song: song, Person: person.Name, Path: rel}); err != nil {
						return err
					}
				}
			}
		}
		found++
		return ctx.Err()
	})
	if found > 0 {
		e.log().Info("adopted", "person", person.Name, "songs", found)
	}
	return err
}

// identities are the provider ids a file's tags name: SPOOL_<PROVIDER>_TRACK_ID.
func identities(c tags.Comments) map[string]string {
	ids := map[string]string{}
	for field, values := range c {
		if name, ok := strings.CutPrefix(field, "SPOOL_"); ok && strings.HasSuffix(name, "_TRACK_ID") && len(values) > 0 {
			ids[strings.ToLower(strings.TrimSuffix(name, "_TRACK_ID"))] = values[0]
		}
	}
	return ids
}
