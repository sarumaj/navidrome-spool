// SPDX-License-Identifier: GPL-3.0-or-later

package files

import (
	"strings"
	"testing"
	"time"
)

const exportify = "\xef\xbb\xbf" + `"Track URI","Track Name","Artist Name(s)","Album Name","Album Artist Name(s)","Album Release Date","Album Image URL","Disc Number","Track Number","Track Duration (ms)","ISRC","Added At"
"spotify:track:abc","One","Artist A,Artist B","Album","Artist A","2020-05-01","https://i.scdn.co/image/x","1","3","200000","USX1","2026-01-02T03:04:05Z"
"spotify:local:x:y:z:120","Home demo","Me","","","","","0","0","120000","",""
`

func TestExportify(t *testing.T) {
	title, tracks, err := Parse("Road trip.csv", strings.NewReader(exportify))
	if err != nil {
		t.Fatal(err)
	}
	if title != "" || len(tracks) != 2 {
		t.Fatalf("%q %+v", title, tracks)
	}
	one := tracks[0]
	if one.ID != "spotify:abc" || one.Title != "One" || len(one.Artists) != 2 || one.ISRC != "USX1" || one.TrackNumber != 3 ||
		one.Duration != 200*time.Second || one.AddedAt.Year() != 2026 || one.Unavailable != "" {
		t.Errorf("%+v", one)
	}
	if tracks[1].Unavailable != "a local file" {
		t.Errorf("%+v", tracks[1])
	}
}

func TestJSPFAndXSPF(t *testing.T) {
	title, tracks, err := Parse("x.jspf", strings.NewReader(`{"playlist": {"title": "Jams", "track": [{"title": "One", "creator": "A", "duration": 1000,
		"identifier": ["https://musicbrainz.org/recording/rec-1"]}]}}`))
	if err != nil || title != "Jams" || tracks[0].MBID != "rec-1" || tracks[0].ID != "rec-1" {
		t.Fatalf("%q %+v %v", title, tracks, err)
	}
	title, tracks, err = Parse("x.xspf", strings.NewReader(`<?xml version="1.0"?><playlist xmlns="http://xspf.org/ns/0/"><title>Old</title>
		<trackList><track><title>Two</title><creator>B</creator><album>Al</album><duration>2000</duration></track></trackList></playlist>`))
	if err != nil || title != "Old" || tracks[0].Title != "Two" || tracks[0].ID != "b - two" || tracks[0].Duration != 2*time.Second {
		t.Fatalf("%q %+v %v", title, tracks, err)
	}
}

func TestM3U(t *testing.T) {
	_, tracks, err := Parse("x.m3u8", strings.NewReader("#EXTM3U\n#EXTINF:200,Artist - One\n/music/a.mp3\nhttp://example.org/B - Two.ogg\n\n"))
	if err != nil || len(tracks) != 2 || tracks[0].Title != "One" || tracks[0].Duration != 200*time.Second || tracks[1].Artists[0] != "B" || tracks[1].Title != "Two" {
		t.Fatalf("%+v %v", tracks, err)
	}
}

func TestRefused(t *testing.T) {
	for name, content := range map[string]string{
		"x.txt":  "One",
		"x.csv":  "a,b\n1,2\n",
		"x.jspf": "{",
		"x.m3u":  "#EXTM3U\n",
	} {
		if _, _, err := Parse(name, strings.NewReader(content)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, _, err := Parse("x.csv", strings.NewReader(strings.Repeat("x", MaxSize+1))); err == nil {
		t.Error("an oversized file was accepted")
	}
}
