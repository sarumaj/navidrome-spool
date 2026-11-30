// SPDX-License-Identifier: GPL-3.0-or-later

package source

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// fake writes a stand-in yt-dlp: it records its arguments and answers as the script says.
func fake(t *testing.T, script string) (*YtDlp, string) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	path := filepath.Join(dir, "yt-dlp")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> " + log + "\necho --- >> " + log + "\n" + script
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil { //nolint:gosec // the test's script
		t.Fatal(err)
	}
	return &YtDlp{Path: path, Proxy: "http://192.0.2.10:3128", JSRuntime: "deno", SearchTimeout: 5 * time.Second, DownloadTimeout: 5 * time.Second}, log
}

const searchJSON = `{"entries": [
 {"_type": "url", "id": "aaa", "title": "Bad Guy", "channel": "Billie Eilish - Topic", "duration": 194},
 {"_type": "url", "id": "bbb", "title": "Billie Eilish - bad guy (Live)", "uploader": "Billie Eilish", "duration": 230},
 {"_type": "url", "id": "ccc", "title": "Live now", "live_status": "is_live"}
]}`

func TestFind(t *testing.T) {
	y, log := fake(t, "cat <<'JSON'\n"+searchJSON+"\nJSON\n")
	tr := provider.Track{Title: "Bad Guy", Artists: []string{"Billie Eilish"}, Album: "When We All Fall Asleep", Duration: 194 * time.Second}
	cands, err := y.Find(context.Background(), []string{"youtube_music", "youtube"}, tr)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 2 || cands[0].ID != "aaa" || cands[0].URL != "https://music.youtube.com/watch?v=aaa" || cands[1].Channel != "Billie Eilish" {
		t.Fatalf("%+v", cands)
	}
	args, _ := os.ReadFile(log)
	for _, want := range []string{"--proxy\nhttp://192.0.2.10:3128", "--js-runtimes\ndeno", "--ignore-config", "music.youtube.com/search?q=Bad+Guy+Billie+Eilish"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("arguments lack %q:\n%s", want, args)
		}
	}
	// A score of 94 or more stops after the first search.
	if n := strings.Count(string(args), "---"); n != 1 {
		t.Errorf("%d searches, want 1", n)
	}
}

func TestErrorsAreClassified(t *testing.T) {
	for stderr, want := range map[string]error{
		"ERROR: [youtube] aaa: Sign in to confirm you're not a bot":                   ErrSource,
		"ERROR: Unable to download webpage: ProxyError('Unable to connect to proxy')": ErrProxy,
		"ERROR: [youtube] aaa: Video unavailable":                                     ErrSource,
	} {
		y, _ := fake(t, "echo \""+stderr+"\" >&2\nexit 1\n")
		_, err := y.Search(context.Background(), "youtube", "x", 3)
		if !errors.Is(err, want) {
			t.Errorf("%s: %v", stderr, err)
		}
	}
	y, _ := fake(t, "echo 'ERROR: something else' >&2\nexit 1\n")
	if _, err := y.Search(context.Background(), "youtube", "x", 3); err == nil || errors.Is(err, ErrSource) || !strings.Contains(err.Error(), "something else") {
		t.Errorf("other: %v", err)
	}
}

func TestDownloadStaysInItsFolder(t *testing.T) {
	dir := t.TempDir()
	y, log := fake(t, "touch "+dir+"/aaa.opus\necho "+dir+"/aaa.opus\n")
	path, err := y.Download(context.Background(), cand("aaa"), dir, 192, nil)
	if err != nil || path != filepath.Join(dir, "aaa.opus") {
		t.Fatalf("%q %v", path, err)
	}
	args, _ := os.ReadFile(log)
	for _, want := range []string{"--audio-format\nopus", "--audio-quality\n192K", "--\nhttps://www.youtube.com/watch?v=aaa"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("arguments lack %q", want)
		}
	}
	y, _ = fake(t, "echo /etc/passwd\n")
	if _, err := y.Download(context.Background(), cand("aaa"), dir, 192, nil); err == nil {
		t.Error("accepted a file outside the folder")
	}
}

func TestTimeout(t *testing.T) {
	y, _ := fake(t, "sleep 5\n")
	y.SearchTimeout = 100 * time.Millisecond
	if _, err := y.Search(context.Background(), "youtube", "x", 3); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("%v", err)
	}
}

func TestQueries(t *testing.T) {
	q := Queries(provider.Track{Title: "Song", Album: "Album", Artists: []string{"A", "B", "C", "D"}})
	if q[0] != "Song A B C Album" || q[1] != "Song A B official audio" {
		t.Errorf("%q", q)
	}
}

func cand(id string) match.Candidate {
	return match.Candidate{ID: id, URL: "https://www.youtube.com/watch?v=" + id}
}

func TestJioSaavn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("__call") != "autocomplete.get" || r.URL.Query().Get("query") != "Tum Hi Ho Arijit Singh" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"songs": {"data": [
			{"id": "a1", "title": "Tum Hi Ho (From &quot;Aashiqui 2&quot;)", "album": "Aashiqui 2", "url": "https://www.jiosaavn.com/song/tum-hi-ho/x", "type": "song",
			 "more_info": {"primary_artists": "Mithoon, Arijit Singh", "singers": "Arijit Singh"}},
			{"id": "a2", "title": "Elsewhere", "url": "https://evil.example.org/x", "type": "song"}]}}`))
	}))
	defer srv.Close()
	j := NewJioSaavn(srv.Client())
	j.APIURL = srv.URL
	y := &YtDlp{JioSaavn: j}
	cands, err := y.Search(context.Background(), "jiosaavn", "Tum Hi Ho Arijit Singh", 5)
	if err != nil || len(cands) != 1 || cands[0].Title != `Tum Hi Ho (From "Aashiqui 2")` || cands[0].Artists[1] != "Arijit Singh" || cands[0].Source != "jiosaavn" {
		t.Fatalf("%+v %v", cands, err)
	}
	if cands, err := (&YtDlp{}).Search(context.Background(), "jiosaavn", "x", 5); err != nil || cands != nil {
		t.Errorf("off: %+v %v", cands, err)
	}
}

func TestDownloadProgress(t *testing.T) {
	dir := t.TempDir()
	y, log := fake(t, "echo 'SPOOLPROGRESS 500 1000 NA' >&2\necho 'SPOOLPROGRESS 750 NA 1000'\necho 'some other line'\ntouch "+dir+"/aaa.opus\necho "+dir+"/aaa.opus\n")
	var seen []float64
	path, err := y.Download(context.Background(), cand("aaa"), dir, 192, func(p float64) { seen = append(seen, p) })
	if err != nil || path != filepath.Join(dir, "aaa.opus") {
		t.Fatalf("%q %v", path, err)
	}
	// The two streams are read side by side: their lines' order between them is not kept.
	sort.Float64s(seen)
	if len(seen) != 2 || seen[0] != 50 || seen[1] != 75 {
		t.Errorf("progress %v", seen)
	}
	args, _ := os.ReadFile(log)
	if !strings.Contains(string(args), "--progress-template") || strings.Contains(string(args), "--no-progress") {
		t.Errorf("arguments: %s", args)
	}
}
