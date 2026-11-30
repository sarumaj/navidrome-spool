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
	if ago(time.Now().Add(-90*time.Minute)) != "1 h ago" || until(time.Now().Add(41*time.Minute)) != "in 41 min" {
		t.Errorf("%q %q", ago(time.Now().Add(-90*time.Minute)), until(time.Now().Add(41*time.Minute)))
	}
	if duration(90*time.Minute) != "about 2 h" || duration(30*time.Second) != "under a minute" {
		t.Errorf("%q", duration(90*time.Minute))
	}
}
