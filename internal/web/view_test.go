// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"testing"
	"time"
)

func TestViewHelpers(t *testing.T) {
	if got := youtubeThumb("https://www.youtube.com/watch?v=dQw4w9WgXcQ"); got != "https://i.ytimg.com/vi/dQw4w9WgXcQ/mqdefault.jpg" {
		t.Errorf("thumb %q", got)
	}
	for _, bad := range []string{"https://www.jiosaavn.com/song/x", "https://www.youtube.com/watch?v=a/../b", "nonsense"} {
		if got := youtubeThumb(bad); got != "" {
			t.Errorf("%s: %q", bad, got)
		}
	}
	if plainError("yt-dlp: ERROR: Sign in to confirm you're not a bot") != "YouTube refused the home connection for a while." ||
		plainError("") != "" || plainError("something odd") != "The download failed." {
		t.Error("plain errors")
	}
	for raw, want := range map[string]string{
		`spotify token: Post "https://accounts.spotify.com/api/token": proxyconnect tcp: dial tcp 192.168.178.33:3128: connect: connection refused`: "The home connection did not answer; trying again later.",
		`spotify token: 400 {"error":"invalid_grant","error_description":"Refresh token revoked"}`:                                                  "The account's connection expired: connect it again.",
		"spotify playlist: 429 Too Many Requests": "The service asked to wait; trying again later.",
		"deezer: something odd":                   "Reading the list failed; trying again later.",
		"":                                        "",
	} {
		if got := plainListError(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
	if ago(time.Now().Add(-90*time.Minute)) != "1 h ago" || until(time.Now().Add(41*time.Minute)) != "in 41 min" {
		t.Errorf("%q %q", ago(time.Now().Add(-90*time.Minute)), until(time.Now().Add(41*time.Minute)))
	}
	if duration(90*time.Minute) != "about 2 h" || duration(30*time.Second) != "under a minute" {
		t.Errorf("%q", duration(90*time.Minute))
	}
}
