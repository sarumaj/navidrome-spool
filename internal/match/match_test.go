// SPDX-License-Identifier: GPL-3.0-or-later

package match

import (
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

func track(title, album string, seconds int, artists ...string) provider.Track {
	return provider.Track{Title: title, Album: album, Artists: artists, Duration: time.Duration(seconds) * time.Second, ReleaseDate: "2019-05-17"}
}

func TestNormalise(t *testing.T) {
	if got := strings.Join(Normalise("Beyoncé – Halo (Official Video) [HD] Don't"), " "); got != "beyonce halo official video hd dont" {
		t.Errorf("got %q", got)
	}
	if got := strings.Join(Normalise("Łódź Żółć Øresund"), " "); got != "lodz zolc oresund" {
		t.Errorf("got %q", got)
	}
}

// The candidate first in each case must score highest, and the right one must reach Auto.
func TestBestPicksTheSong(t *testing.T) {
	cases := []struct {
		name  string
		track provider.Track
		cands []Candidate
		auto  bool
	}{
		{
			name:  "topic upload over a lyric video and a live take",
			track: track("Bad Guy", "When We All Fall Asleep, Where Do We Go?", 194, "Billie Eilish"),
			cands: []Candidate{
				{Source: "youtube", Title: "Bad Guy", Channel: "Billie Eilish - Topic", Duration: 194 * time.Second},
				{Source: "youtube", Title: "Billie Eilish - bad guy (Lyrics)", Channel: "Lyrics Hub", Duration: 196 * time.Second},
				{Source: "youtube", Title: "Billie Eilish - bad guy (Live at Coachella)", Channel: "Billie Eilish", Duration: 230 * time.Second},
			},
			auto: true,
		},
		{
			name:  "the original over a remix",
			track: track("Blinding Lights", "After Hours", 200, "The Weeknd"),
			cands: []Candidate{
				{Source: "youtube", Title: "The Weeknd - Blinding Lights (Official Audio)", Channel: "TheWeekndVEVO", Duration: 202 * time.Second},
				{Source: "youtube", Title: "The Weeknd - Blinding Lights (Chromatics Remix)", Channel: "The Weeknd", Duration: 200 * time.Second},
			},
			auto: true,
		},
		{
			name:  "a remix the track is",
			track: track("Blinding Lights - Chromatics Remix", "Blinding Lights (Remixes)", 377, "The Weeknd", "Chromatics"),
			cands: []Candidate{
				{Source: "youtube", Title: "The Weeknd - Blinding Lights (Chromatics Remix)", Channel: "The Weeknd", Duration: 377 * time.Second},
				{Source: "youtube", Title: "The Weeknd - Blinding Lights (Official Audio)", Channel: "TheWeekndVEVO", Duration: 202 * time.Second},
			},
			auto: true,
		},
		{
			name:  "featured artist left out of the upload",
			track: track("Señorita", "Shawn Mendes (Deluxe)", 191, "Shawn Mendes", "Camila Cabello"),
			cands: []Candidate{
				{Source: "youtube_music", Title: "Señorita", Artists: []string{"Shawn Mendes", "Camila Cabello"}, Duration: 191 * time.Second},
				{Source: "youtube", Title: "Senorita (cover) - Shawn Mendes", Channel: "Some Singer", Duration: 185 * time.Second},
			},
			auto: true,
		},
		{
			name:  "nothing close enough",
			track: track("Quiet Song", "Quiet Album", 240, "Unknown Duo"),
			cands: []Candidate{
				{Source: "youtube", Title: "Loud Song - Other Band", Channel: "Other Band", Duration: 180 * time.Second},
			},
			auto: false,
		},
	}
	for _, c := range cases {
		best := Best(c.track, c.cands)
		if best[0].Title != c.cands[0].Title || best[0].Channel != c.cands[0].Channel {
			t.Errorf("%s: best %q (%.0f), want %q; all: %v", c.name, best[0].Title, best[0].Score, c.cands[0].Title, best)
		}
		if (best[0].Score >= Auto) != c.auto {
			t.Errorf("%s: score %.0f, auto %v", c.name, best[0].Score, c.auto)
		}
	}
}

func TestUploadedBeforeRelease(t *testing.T) {
	tr := track("Song", "Album", 200, "Artist")
	early := Candidate{Source: "youtube", Title: "Artist - Song", Channel: "Someone", Duration: 200 * time.Second, Uploaded: time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC)}
	late := early
	late.Uploaded = time.Date(2019, 6, 1, 0, 0, 0, 0, time.UTC)
	if Score(tr, early) >= Score(tr, late) {
		t.Errorf("an upload from before the release scored as high: %.0f %.0f", Score(tr, early), Score(tr, late))
	}
}

func TestUnknownDurationIsNeutral(t *testing.T) {
	tr := track("Song", "Album", 200, "Artist")
	known := Score(tr, Candidate{Title: "Artist - Song", Duration: 200 * time.Second})
	unknown := Score(tr, Candidate{Title: "Artist - Song"})
	off := Score(tr, Candidate{Title: "Artist - Song", Duration: 300 * time.Second})
	if !(known > unknown && unknown > off) {
		t.Errorf("known %.0f, unknown %.0f, far off %.0f", known, unknown, off)
	}
}
