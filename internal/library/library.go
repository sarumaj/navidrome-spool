// SPDX-License-Identifier: GPL-3.0-or-later

// Package library lays songs out in a person's library folder, in TrackKeep's layout, so that
// a TrackKeep library fits as it is (docs/design.md, Library layout):
//
//	<Album Artist>/<Album Artist> - <Album> (<Year>)/<Album Artist> - <Album> (<Year>) - <NN> - <Title>.opus
package library

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// maxPart is the longest file or folder name, in bytes, before the extension.
const maxPart = 200

// Clean makes a name safe as one path part: no separators or characters Windows and SMB
// refuse, no control characters, no leading dots, no trailing dots or spaces, at most maxPart
// bytes (cut at a character).
func Clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '/' || r == '\\':
			b.WriteString("-")
		case r == ':':
			b.WriteString(" -")
		case strings.ContainsRune(`<>"|?*`, r):
			b.WriteRune('_')
		case unicode.IsControl(r):
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	out = strings.TrimLeft(out, ".")
	if len(out) > maxPart {
		cut := maxPart
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut]
	}
	out = strings.TrimRight(out, ". ")
	if out == "" {
		return "_"
	}
	return out
}

func year(date string) string {
	if len(date) >= 4 {
		return date[:4]
	}
	return ""
}

// Path is the song's path in the library, relative to it.
func Path(t provider.Track) string {
	artist := "Unknown Artist"
	switch {
	case len(t.AlbumArtists) > 0:
		artist = t.AlbumArtists[0]
	case len(t.Artists) > 0:
		artist = t.Artists[0]
	}
	album := t.Album
	if album == "" {
		album = t.Title // a single without an album: a folder of its own
	}
	head := artist + " - " + album
	if y := year(t.ReleaseDate); y != "" {
		head += " (" + y + ")"
	}
	number := fmt.Sprintf("%02d", max(t.TrackNumber, 1))
	if t.DiscNumber > 1 || t.DiscTotal > 1 {
		number = fmt.Sprintf("%d-%02d", max(t.DiscNumber, 1), max(t.TrackNumber, 1))
	}
	file := Clean(head + " - " + number + " - " + t.Title)
	return filepath.Join(Clean(artist), Clean(head), file+".opus")
}

// Inside joins a relative path to the library and refuses one that would leave it.
func Inside(library, relative string) (string, error) {
	full := filepath.Join(library, relative)
	if !strings.HasPrefix(full, filepath.Clean(library)+string(filepath.Separator)) {
		return "", fmt.Errorf("%q leaves the library", relative)
	}
	return full, nil
}
