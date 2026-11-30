// SPDX-License-Identifier: GPL-3.0-or-later

package library

import (
	"strings"
	"testing"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

func TestPath(t *testing.T) {
	for _, c := range []struct {
		track provider.Track
		want  string
	}{
		{provider.Track{Title: "Bad Guy", Album: "When We All Fall Asleep, Where Do We Go?", AlbumArtists: []string{"Billie Eilish"}, TrackNumber: 2, ReleaseDate: "2019-03-29"},
			"Billie Eilish/Billie Eilish - When We All Fall Asleep, Where Do We Go_ (2019)/Billie Eilish - When We All Fall Asleep, Where Do We Go_ (2019) - 02 - Bad Guy.opus"},
		{provider.Track{Title: "Intro", Album: "Live", Artists: []string{"AC/DC"}, TrackNumber: 1, DiscNumber: 2, ReleaseDate: "1992"},
			"AC-DC/AC-DC - Live (1992)/AC-DC - Live (1992) - 2-01 - Intro.opus"},
		{provider.Track{Title: "Single: Part 1", Artists: []string{"..Dots"}},
			"Dots/Dots - Single - Part 1/Dots - Single - Part 1 - 01 - Single - Part 1.opus"},
		{provider.Track{Title: "x"}, "Unknown Artist/Unknown Artist - x/Unknown Artist - x - 01 - x.opus"},
	} {
		if got := Path(c.track); got != c.want {
			t.Errorf("got  %q\nwant %q", got, c.want)
		}
	}
}

func TestCleanCutsAtACharacter(t *testing.T) {
	got := Clean(strings.Repeat("ż", 150))
	if len(got) > maxPart || !strings.HasPrefix(strings.Repeat("ż", 150), got) {
		t.Errorf("%d bytes: %q", len(got), got)
	}
	if Clean("../..") != "-" || Clean("  a  b. ") != "a b" || Clean("...") != "_" {
		t.Errorf("%q %q", Clean("../.."), Clean("  a  b. "))
	}
}

func TestInside(t *testing.T) {
	if _, err := Inside("/music/anna", "A/B.opus"); err != nil {
		t.Error(err)
	}
	if _, err := Inside("/music/anna", "../ben/x.opus"); err == nil {
		t.Error("left the library")
	}
}
