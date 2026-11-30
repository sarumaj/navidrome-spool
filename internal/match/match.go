// SPDX-License-Identifier: GPL-3.0-or-later

// Package match scores how well a source's candidate (a YouTube upload, say) fits a track from
// a provider: title 0.48, artists 0.34, duration 0.18, album 0.08, minus penalties for a
// version the track is not (remix, live, cover, ...) and for an upload older than the release
// (docs/design.md, Sources and matching). The weights follow TrackKeep's, which work.
package match

import (
	"strings"
	"time"
	"unicode"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// Candidate is a source's search result.
type Candidate struct {
	Source   string // "youtube_music", "youtube", "jiosaavn"
	ID       string
	URL      string
	Title    string
	Channel  string
	Artists  []string // when the source names them (YouTube Music)
	Album    string
	Duration time.Duration // 0 when unknown
	Uploaded time.Time     // zero when unknown
	Score    float64
}

// Auto is the score from which a candidate is taken without asking (TrackKeep's bulk
// threshold); below it the song waits for review.
const Auto = 68

// noise are words of upload titles that say nothing about which song it is.
var noise = set("official", "audio", "video", "music", "lyric", "lyrics", "hd", "hq", "4k", "visualizer",
	"visualiser", "mv", "clip", "videoclip", "explicit", "clean", "version", "full", "song", "remastered", "remaster",
	"ft", "feat", "featuring", "prod", "the", "a", "and", "x", "with", "topic", "vevo")

// variants are versions of a song that are not the song: an upload that is one when the track's
// title does not say so is penalised.
var variants = []string{"remix", "live", "cover", "karaoke", "instrumental", "acoustic", "sped up", "speed up",
	"slowed", "nightcore", "8d", "reverb", "bass boosted", "mashup", "edit", "extended", "demo", "piano version",
	"reaction", "tutorial", "lesson"}

const variantPenalty = 35

func set(words ...string) map[string]bool {
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}

// Normalise lowercases and splits into words of letters and digits, accents folded.
func Normalise(s string) []string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		r = fold(r)
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case r == '\'' || r == '’':
			// "don't" stays one word
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Fields(b.String())
}

// fold maps common accented Latin letters to their base letter, so that "Beyoncé" matches
// "Beyonce" in an upload's title.
func fold(r rune) rune {
	const from = "àáâãäåāăąçćčďèéêëēęěìíîïīłñńňòóôõöøōőřśšşťùúûüūůűýÿźżž"
	const to = "aaaaaaaaacccdeeeeeeeiiiiilnnnoooooooorssstuuuuuuuyyzzz"
	if i := strings.IndexRune(from, r); i >= 0 {
		return []rune(to)[len([]rune(from[:i]))]
	}
	if r == 'ß' {
		return 's'
	}
	return r
}

func words(s string, drop map[string]bool) []string {
	var out []string
	for _, w := range Normalise(s) {
		if !noise[w] && !drop[w] {
			out = append(out, w)
		}
	}
	return out
}

// dice is the share of words the two lists have in common (Sørensen–Dice), 0 to 100.
func dice(a, b []string) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	count := map[string]int{}
	for _, w := range b {
		count[w]++
	}
	common := 0
	for _, w := range a {
		if count[w] > 0 {
			count[w]--
			common++
		}
	}
	return 200 * float64(common) / float64(len(a)+len(b))
}

func contains(haystack []string, needle []string) bool {
	if len(needle) == 0 {
		return false
	}
	have := set(haystack...)
	for _, w := range needle {
		if !have[w] {
			return false
		}
	}
	return true
}

// Score rates the candidate for the track, 0 to 100.
func Score(t provider.Track, c Candidate) float64 {
	artistWords := map[string]bool{}
	for _, a := range t.Artists {
		for _, w := range Normalise(a) {
			artistWords[w] = true
		}
	}
	// The title without the artists' names (uploads are "Artist - Title").
	title := dice(words(t.Title, artistWords), words(c.Title, artistWords))

	where := Normalise(c.Title + " " + c.Channel + " " + strings.Join(c.Artists, " "))
	found := 0
	for _, a := range t.Artists {
		if contains(where, Normalise(a)) {
			found++
		}
	}
	artist := 0.0
	if len(t.Artists) > 0 {
		artist = 100 * float64(found) / float64(len(t.Artists))
		if found > 0 && found < len(t.Artists) {
			// The main artist is what counts most; featured ones are often left out.
			if contains(where, Normalise(t.Artists[0])) {
				artist = max(artist, 80)
			}
		}
	}

	duration := 50.0
	if c.Duration > 0 && t.Duration > 0 {
		diff := (c.Duration - t.Duration).Abs().Seconds()
		duration = max(0, 100-3*diff)
	}

	album := 0.0
	if t.Album != "" && !strings.EqualFold(t.Album, t.Title) {
		aw := words(t.Album, nil)
		if contains(Normalise(c.Album+" "+c.Title), aw) {
			album = 100
		}
	}

	score := 0.48*title + 0.34*artist + 0.18*duration + 0.08*album

	trackText := " " + strings.Join(Normalise(t.Title+" "+t.Album), " ") + " "
	candText := " " + strings.Join(Normalise(c.Title+" "+c.Album), " ") + " "
	for _, v := range variants {
		if strings.Contains(candText, " "+v+" ") && !strings.Contains(trackText, " "+v+" ") {
			score -= variantPenalty
			break
		}
	}

	if released, ok := releaseDate(t.ReleaseDate); ok && !c.Uploaded.IsZero() && c.Uploaded.Before(released.AddDate(0, 0, -7)) {
		// Uploaded before the song came out: a different song of the same name, or a leak.
		if official(c) {
			score -= 3
		} else {
			score -= 15
		}
	}
	if official(c) {
		score += 4
	}
	return min(100, max(0, score))
}

// official says whether the upload is from the artist's or label's channel: YouTube Music's
// album audio ("Artist - Topic"), VEVO, or an official artist channel.
func official(c Candidate) bool {
	ch := strings.ToLower(c.Channel)
	return strings.HasSuffix(ch, " - topic") || strings.Contains(ch, "vevo") || c.Source == "youtube_music" || c.Source == "jiosaavn"
}

func releaseDate(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// Best scores every candidate and returns them best first.
func Best(t provider.Track, candidates []Candidate) []Candidate {
	out := make([]Candidate, len(candidates))
	for i, c := range candidates {
		c.Score = Score(t, c)
		out[i] = c
	}
	// Stable insertion sort: few candidates, and equal scores keep the sources' order.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Score > out[j-1].Score; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
