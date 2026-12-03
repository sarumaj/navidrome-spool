// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// ago says how long ago a time was, for people ("3 min ago", "yesterday").
func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "yesterday"
	default:
		return t.Format("2 Jan")
	}
}

// until says how long until a time ("in 12 min", "in 3 h").
func until(t time.Time) string {
	d := time.Until(t)
	switch {
	case d <= time.Minute:
		return "in a moment"
	case d < time.Hour:
		return fmt.Sprintf("in %d min", int(d.Minutes()+0.5))
	case d < 48*time.Hour:
		return fmt.Sprintf("in %d h", int(d.Hours()+0.5))
	default:
		return fmt.Sprintf("in %d days", int(d.Hours()/24+0.5))
	}
}

// duration says how long, roughly ("about 40 min", "about 6 h").
func duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("about %d min", int(d.Minutes()+0.5))
	case d < 48*time.Hour:
		return fmt.Sprintf("about %d h", int(d.Hours()+0.5))
	default:
		return fmt.Sprintf("about %d days", int(d.Hours()/24+0.5))
	}
}

// youtubeThumb is a YouTube upload's small picture, for a candidate's address; "" for others.
func youtubeThumb(address string) string {
	u, err := url.Parse(address)
	if err != nil || !strings.HasSuffix(u.Host, "youtube.com") {
		return ""
	}
	id := u.Query().Get("v")
	if strings.Trim(id, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		return "" // not a video id: nothing of it goes into an address
	}
	if id == "" {
		return ""
	}
	return "https://i.ytimg.com/vi/" + id + "/mqdefault.jpg"
}

// plainError turns a fetch's error into words for people; the original stays in a details box.
// plainListError says in plain words why reading a list (a playlist, the favourites) failed,
// for its card; the raw error stays under its details.
func plainListError(e string) string {
	l := strings.ToLower(e)
	switch {
	case e == "":
		return ""
	case strings.Contains(l, "proxy"):
		return "The home connection did not answer; trying again later."
	case strings.Contains(l, "invalid_grant") || strings.Contains(l, "401") || strings.Contains(l, "revoked"):
		return "The account's connection expired: connect it again."
	case strings.Contains(l, "429"):
		return "The service asked to wait; trying again later."
	case strings.Contains(l, "timeout") || strings.Contains(l, "timed out") || strings.Contains(l, "connection refused") ||
		strings.Contains(l, "no such host") || strings.Contains(l, "eof"):
		return "The service did not answer; trying again later."
	default:
		return "Reading the list failed; trying again later."
	}
}

func plainError(e string) string {
	l := strings.ToLower(e)
	switch {
	case e == "":
		return ""
	case strings.Contains(l, "no upload scored"):
		return "No upload looked enough like this song."
	case strings.Contains(l, "sign in to confirm") || strings.Contains(l, "not a bot"):
		return "YouTube refused the home connection for a while."
	case strings.Contains(l, "proxy"):
		return "The home connection did not answer."
	case strings.Contains(l, "timed out"):
		return "The download took too long."
	case strings.Contains(l, "unavailable") || strings.Contains(l, "removed") || strings.Contains(l, "private"):
		return "The upload is gone or private."
	case strings.Contains(l, "no list of a configured person"):
		return "None of the lists that wanted it are kept any more."
	case strings.Contains(l, "403"):
		return "The source refused the download."
	default:
		return "The download failed."
	}
}
