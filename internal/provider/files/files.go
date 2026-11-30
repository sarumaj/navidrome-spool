// SPDX-License-Identifier: GPL-3.0-or-later

// Package files is the provider every person has: playlists they upload as files. Exportify's
// CSV (with Spotify ids and ISRCs: the way to bring in playlists Spotify no longer lets apps
// read), JSPF, XSPF and M3U. A file can be marked as favourites (docs/design.md, Files).
package files

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// MaxSize and MaxRows bound an upload.
const (
	MaxSize = 8 << 20
	MaxRows = 20000
)

// Files is the provider, reading the uploads from the store.
type Files struct {
	Store *store.Store
}

var _ provider.Builtin = (*Files)(nil)

// Name is the provider's key.
func (f *Files) Name() string { return "files" }

// Display is its name for people.
func (f *Files) Display() string { return "Files" }

// Builtin marks it as every person's, without connecting.
func (f *Files) Builtin() {}

// Account is the person.
func (f *Files) Account(_ context.Context, conn *provider.Conn) (string, error) {
	return conn.Person, nil
}

// Playlists lists the person's uploaded playlists (not those marked as favourites).
func (f *Files) Playlists(ctx context.Context, conn *provider.Conn) ([]provider.Playlist, error) {
	ups, err := f.Store.Uploads(ctx, conn.Person, false)
	if err != nil {
		return nil, err
	}
	var out []provider.Playlist
	for _, u := range ups {
		if !u.Favourites {
			out = append(out, provider.Playlist{ID: strconv.FormatInt(u.ID, 10), Name: u.Name, Owner: conn.Person,
				Version: strconv.FormatInt(u.Created.Unix(), 10), Total: u.Count, Readable: true})
		}
	}
	return out, nil
}

// Items lists an uploaded playlist's songs.
func (f *Files) Items(ctx context.Context, conn *provider.Conn, playlistID string) ([]provider.Track, error) {
	ups, err := f.Store.Uploads(ctx, conn.Person, true)
	if err != nil {
		return nil, err
	}
	for _, u := range ups {
		if strconv.FormatInt(u.ID, 10) == playlistID {
			return u.Tracks, nil
		}
	}
	return nil, provider.ErrNotFound
}

// Favourites are the songs of every upload marked as favourites.
func (f *Files) Favourites(ctx context.Context, conn *provider.Conn) ([]provider.Track, error) {
	ups, err := f.Store.Uploads(ctx, conn.Person, true)
	if err != nil {
		return nil, err
	}
	var out []provider.Track
	for _, u := range ups {
		if u.Favourites {
			out = append(out, u.Tracks...)
		}
	}
	return out, nil
}

// Parse reads a playlist file by its name's extension (or its content): .csv (Exportify),
// .jspf/.json, .xspf, .m3u/.m3u8. It returns the playlist's title where the file has one.
func Parse(name string, r io.Reader) (title string, tracks []provider.Track, err error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxSize+1))
	if err != nil {
		return "", nil, err
	}
	if len(data) > MaxSize {
		return "", nil, fmt.Errorf("the file is larger than %d MB", MaxSize>>20)
	}
	data = bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}) // a byte order mark
	switch strings.ToLower(path.Ext(name)) {
	case ".csv":
		tracks, err = parseCSV(data)
	case ".jspf", ".json":
		title, tracks, err = parseJSPF(data)
	case ".xspf", ".xml":
		title, tracks, err = parseXSPF(data)
	case ".m3u", ".m3u8":
		tracks, err = parseM3U(data)
	default:
		return "", nil, errors.New("not a playlist file this reads: .csv (Exportify), .jspf, .xspf, .m3u")
	}
	if err != nil {
		return "", nil, err
	}
	if len(tracks) > MaxRows {
		return "", nil, fmt.Errorf("more than %d songs", MaxRows)
	}
	if len(tracks) == 0 {
		return "", nil, errors.New("the file lists no songs")
	}
	return title, tracks, nil
}

// identity makes a track's id: the Spotify id where the file has it, else its words.
func identity(t *provider.Track) {
	if t.ID == "" {
		t.ID = strings.ToLower(strings.Join(t.Artists, ", ") + " - " + t.Title)
	}
	if t.Title == "" {
		t.Unavailable = "no title"
	}
}

// parseCSV reads Exportify's columns by their names (in any order, others ignored).
func parseCSV(data []byte) ([]provider.Track, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("not a CSV file: %w", err)
	}
	col := map[string]int{}
	for i, h := range header {
		col[strings.ToLower(strings.TrimSpace(h))] = i
	}
	get := func(row []string, names ...string) string {
		for _, n := range names {
			if i, ok := col[n]; ok && i < len(row) {
				return strings.TrimSpace(row[i])
			}
		}
		return ""
	}
	if _, ok := col["track name"]; !ok {
		return nil, errors.New("not an Exportify CSV: no column Track Name")
	}
	var out []provider.Track
	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("the CSV: %w", err)
		}
		t := provider.Track{Title: get(row, "track name"), Album: get(row, "album name"),
			ReleaseDate: get(row, "album release date", "release date"), CoverURL: get(row, "album image url"),
			ISRC: get(row, "isrc")}
		t.Artists = splitArtists(get(row, "artist name(s)", "artist name", "artists"))
		t.AlbumArtists = splitArtists(get(row, "album artist name(s)"))
		t.TrackNumber, _ = strconv.Atoi(get(row, "track number"))
		t.DiscNumber, _ = strconv.Atoi(get(row, "disc number"))
		if ms, err := strconv.Atoi(get(row, "track duration (ms)", "duration (ms)")); err == nil {
			t.Duration = time.Duration(ms) * time.Millisecond
		}
		if added, err := time.Parse(time.RFC3339, get(row, "added at")); err == nil {
			t.AddedAt = added
		}
		if uri := get(row, "track uri", "spotify id"); uri != "" {
			if strings.HasPrefix(uri, "spotify:local:") {
				t.Unavailable = "a local file"
			}
			t.ID = "spotify:" + uri[strings.LastIndex(uri, ":")+1:]
		}
		identity(&t)
		out = append(out, t)
	}
	return out, nil
}

// splitArtists splits Exportify's artists ("A,B" or "A;B"); a name with a comma of its own
// (", The") cannot be told apart, which only costs a little of the match's score.
func splitArtists(s string) []string {
	if s == "" {
		return nil
	}
	sep := ","
	if strings.Contains(s, ";") {
		sep = ";"
	}
	var out []string
	for _, a := range strings.Split(s, sep) {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

func mbidFrom(identifiers []string) string {
	for _, id := range identifiers {
		if i := strings.Index(id, "/recording/"); i >= 0 {
			return strings.Trim(id[i+len("/recording/"):], "/")
		}
	}
	return ""
}

func parseJSPF(data []byte) (string, []provider.Track, error) {
	var doc struct {
		Playlist struct {
			Title string `json:"title"`
			Track []struct {
				Title      string          `json:"title"`
				Creator    string          `json:"creator"`
				Album      string          `json:"album"`
				Duration   int             `json:"duration"`
				Identifier json.RawMessage `json:"identifier"`
			} `json:"track"`
		} `json:"playlist"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", nil, fmt.Errorf("not a JSPF file: %w", err)
	}
	var out []provider.Track
	for _, x := range doc.Playlist.Track {
		var ids []string
		if json.Unmarshal(x.Identifier, &ids) != nil {
			var one string
			if json.Unmarshal(x.Identifier, &one) == nil {
				ids = []string{one}
			}
		}
		t := provider.Track{Title: x.Title, Album: x.Album, Duration: time.Duration(x.Duration) * time.Millisecond, MBID: mbidFrom(ids)}
		if x.Creator != "" {
			t.Artists = []string{x.Creator}
		}
		t.ID = t.MBID
		identity(&t)
		out = append(out, t)
	}
	return doc.Playlist.Title, out, nil
}

func parseXSPF(data []byte) (string, []provider.Track, error) {
	var doc struct {
		Title  string `xml:"title"`
		Tracks []struct {
			Title      string   `xml:"title"`
			Creator    string   `xml:"creator"`
			Album      string   `xml:"album"`
			Duration   int      `xml:"duration"`
			Identifier []string `xml:"identifier"`
		} `xml:"trackList>track"`
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	if err := d.Decode(&doc); err != nil {
		return "", nil, fmt.Errorf("not an XSPF file: %w", err)
	}
	var out []provider.Track
	for _, x := range doc.Tracks {
		t := provider.Track{Title: strings.TrimSpace(x.Title), Album: strings.TrimSpace(x.Album),
			Duration: time.Duration(x.Duration) * time.Millisecond, MBID: mbidFrom(x.Identifier)}
		if c := strings.TrimSpace(x.Creator); c != "" {
			t.Artists = []string{c}
		}
		t.ID = t.MBID
		identity(&t)
		out = append(out, t)
	}
	return strings.TrimSpace(doc.Title), out, nil
}

// parseM3U reads "#EXTINF:<seconds>,<artist> - <title>" lines; an entry without one is named by
// its file name. The paths and addresses are only names: nothing is fetched from them.
func parseM3U(data []byte) ([]provider.Track, error) {
	var out []provider.Track
	var pending *provider.Track
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			info := strings.TrimPrefix(line, "#EXTINF:")
			seconds, name, _ := strings.Cut(info, ",")
			t := provider.Track{}
			if n, err := strconv.Atoi(strings.Fields(seconds + " ")[0]); err == nil && n > 0 {
				t.Duration = time.Duration(n) * time.Second
			}
			artist, title, found := strings.Cut(name, " - ")
			if found {
				t.Artists, t.Title = []string{strings.TrimSpace(artist)}, strings.TrimSpace(title)
			} else {
				t.Title = strings.TrimSpace(name)
			}
			pending = &t
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			t := provider.Track{}
			if pending != nil {
				t, pending = *pending, nil
			}
			if t.Title == "" {
				base := path.Base(strings.ReplaceAll(line, "\\", "/"))
				base = strings.TrimSuffix(base, path.Ext(base))
				if artist, title, found := strings.Cut(base, " - "); found {
					t.Artists, t.Title = []string{strings.TrimSpace(artist)}, strings.TrimSpace(title)
				} else {
					t.Title = base
				}
			}
			identity(&t)
			out = append(out, t)
		}
	}
	return out, sc.Err()
}
