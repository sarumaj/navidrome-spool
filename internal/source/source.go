// SPDX-License-Identifier: GPL-3.0-or-later

// Package source finds a track's audio and downloads it, through yt-dlp: YouTube Music's song
// search and YouTube's. yt-dlp runs as a child process
// with a fixed argument list, never through a shell, and with an environment that holds no
// secret of spool's.
package source

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
)

// YtDlp runs yt-dlp.
type YtDlp struct {
	Path      string // the yt-dlp executable (or zipapp)
	JSRuntime string // yt-dlp's --js-runtimes: deno, node; empty for yt-dlp's default
	Proxy     string // --proxy; empty for none
	// SearchTimeout and DownloadTimeout bound one call (20 s and 10 min).
	SearchTimeout   time.Duration
	DownloadTimeout time.Duration
	// Env is the child's environment; nil gives it PATH, HOME and LANG of this process only.
	Env []string
	// JioSaavn searches JioSaavn (source jiosaavn); nil: that source is off.
	JioSaavn *JioSaavn
}

func (y *YtDlp) env() []string {
	if y.Env != nil {
		return y.Env
	}
	var env []string
	for _, k := range []string{"PATH", "HOME", "LANG", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func (y *YtDlp) common() []string {
	args := []string{"--ignore-config", "--no-warnings", "--no-progress", "--color", "never"}
	if y.Proxy != "" {
		args = append(args, "--proxy", y.Proxy)
	}
	if y.JSRuntime != "" {
		args = append(args, "--js-runtimes", y.JSRuntime)
	}
	return args
}

// ErrSource is a failure of the source for this candidate (gone, refused, a challenge
// yt-dlp could not solve): the next candidate may work.
var ErrSource = errors.New("the source refused or lost this upload")

// ErrProxy is a failure of the proxy itself: nothing works until it is back.
var ErrProxy = errors.New("the proxy does not answer")

func (y *YtDlp) run(ctx context.Context, timeout time.Duration, args []string) ([]byte, error) {
	return y.runWatched(ctx, timeout, y.common(), args, nil)
}

// progressMark starts the lines of yt-dlp's progress template, which runWatched passes on.
const progressMark = "SPOOLPROGRESS "

// lineWriter hands each complete line to a function, keeping the rest in a buffer.
type lineWriter struct {
	buf    bytes.Buffer
	line   func(string)
	keep   *bytes.Buffer // what is not a progress line, for errors and the output
	marked string
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.buf.Write(p)
	for {
		i := bytes.IndexAny(l.buf.Bytes(), "\r\n")
		if i < 0 {
			return len(p), nil
		}
		line := string(l.buf.Next(i + 1))
		trimmed := strings.TrimRight(line, "\r\n")
		if rest, ok := strings.CutPrefix(trimmed, l.marked); ok && l.line != nil {
			l.line(rest)
			continue
		}
		l.keep.WriteString(line)
	}
}

func (y *YtDlp) runWatched(ctx context.Context, timeout time.Duration, common, args []string, progress func(string)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, y.Path, append(common, args...)...) //nolint:gosec // fixed arguments, no shell
	cmd.Env = y.env()
	// yt-dlp starts ffmpeg and the JavaScript runtime: a timeout kills them all (its process
	// group), and does not wait for them to close the output.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var stdout, stderr bytes.Buffer
	if progress != nil {
		// The two streams are read side by side: one progress call at a time.
		var mu sync.Mutex
		inner := progress
		progress = func(line string) {
			mu.Lock()
			defer mu.Unlock()
			inner(line)
		}
	}
	out := &lineWriter{line: progress, keep: &stdout, marked: progressMark}
	errw := &lineWriter{line: progress, keep: &stderr, marked: progressMark}
	cmd.Stdout, cmd.Stderr = out, errw
	err := cmd.Run()
	stdout.Write(out.buf.Bytes())
	stderr.Write(errw.buf.Bytes())
	if ctx.Err() != nil {
		return nil, fmt.Errorf("yt-dlp: timed out after %s", timeout)
	}
	if err != nil {
		return nil, classify(stderr.String(), err)
	}
	return stdout.Bytes(), nil
}

// classify turns yt-dlp's error output into ErrProxy, ErrSource or a plain error.
func classify(stderr string, err error) error {
	last := strings.TrimSpace(stderr)
	if i := strings.LastIndex(last, "\n"); i >= 0 {
		last = last[i+1:]
	}
	if len(last) > 300 {
		last = last[:300]
	}
	lower := strings.ToLower(stderr)
	switch {
	case strings.Contains(lower, "proxyerror") || strings.Contains(lower, "unable to connect to proxy") ||
		strings.Contains(lower, "407 proxy authentication"):
		return fmt.Errorf("%w: %s", ErrProxy, last)
	case strings.Contains(lower, "http error 403") || strings.Contains(lower, "video unavailable") ||
		strings.Contains(lower, "private video") || strings.Contains(lower, "sign in to confirm") ||
		strings.Contains(lower, "signature") || strings.Contains(lower, "n challenge") ||
		strings.Contains(lower, "not available") || strings.Contains(lower, "removed"):
		return fmt.Errorf("%w: %s", ErrSource, last)
	}
	if last == "" {
		return fmt.Errorf("yt-dlp: %w", err)
	}
	return fmt.Errorf("yt-dlp: %s", last)
}

// entry is a search result in yt-dlp's JSON (--flat-playlist entries).
type entry struct {
	ID        string   `json:"id"`
	URL       string   `json:"url"`
	Title     string   `json:"title"`
	Channel   string   `json:"channel"`
	Uploader  string   `json:"uploader"`
	Artists   []string `json:"artists"`
	Artist    string   `json:"artist"`
	Album     string   `json:"album"`
	Duration  float64  `json:"duration"`
	Timestamp int64    `json:"timestamp"`
	Upload    string   `json:"upload_date"` // YYYYMMDD
	LiveState string   `json:"live_status"`
	Type      string   `json:"_type"`
}

type result struct {
	Entries []entry `json:"entries"`
}

func (e entry) candidate(source string) (match.Candidate, bool) {
	if e.ID == "" || e.LiveState == "is_live" || e.LiveState == "is_upcoming" {
		return match.Candidate{}, false
	}
	c := match.Candidate{Source: source, ID: e.ID, Title: e.Title, Channel: e.Channel, Album: e.Album,
		Duration: time.Duration(e.Duration * float64(time.Second))}
	if c.Channel == "" {
		c.Channel = e.Uploader
	}
	c.Artists = e.Artists
	if len(c.Artists) == 0 && e.Artist != "" {
		c.Artists = strings.Split(e.Artist, ", ")
	}
	switch {
	case e.Timestamp > 0:
		c.Uploaded = time.Unix(e.Timestamp, 0).UTC()
	case len(e.Upload) == 8:
		c.Uploaded, _ = time.Parse("20060102", e.Upload)
	}
	// Always the plain watch address: it is what download takes, whatever the search gave.
	c.URL = "https://www.youtube.com/watch?v=" + url.QueryEscape(e.ID)
	if source == "youtube_music" {
		c.URL = "https://music.youtube.com/watch?v=" + url.QueryEscape(e.ID)
	}
	return c, true
}

// Queries are the searches for a track, two: the title with up to three artists
// and the album, then the title with two artists and "official audio".
func Queries(t provider.Track) []string {
	artists := func(n int) string { return strings.Join(t.Artists[:min(n, len(t.Artists))], " ") }
	first := strings.TrimSpace(t.Title + " " + artists(3))
	if t.Album != "" && !strings.EqualFold(t.Album, t.Title) {
		first += " " + t.Album
	}
	return []string{first, strings.TrimSpace(t.Title + " " + artists(2) + " official audio")}
}

// Search asks one source for candidates; source is youtube_music or youtube.
func (y *YtDlp) Search(ctx context.Context, source, query string, n int) ([]match.Candidate, error) {
	var target string
	switch source {
	case "youtube_music":
		target = "https://music.youtube.com/search?q=" + url.QueryEscape(query) + "#songs"
	case "youtube":
		target = fmt.Sprintf("ytsearch%d:%s", n, query)
	case "jiosaavn":
		if y.JioSaavn == nil {
			return nil, nil
		}
		return y.JioSaavn.Search(ctx, query, n)
	default:
		return nil, fmt.Errorf("unknown source %q", source)
	}
	out, err := y.run(ctx, y.SearchTimeout, []string{"--flat-playlist", "--dump-single-json", "--playlist-end", fmt.Sprint(n), "--", target})
	if err != nil {
		return nil, err
	}
	var r result
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, fmt.Errorf("yt-dlp search: %w", err)
	}
	var cands []match.Candidate
	for _, e := range r.Entries {
		if c, ok := e.candidate(source); ok {
			cands = append(cands, c)
		}
	}
	return cands, nil
}

// Find searches every source with every query, and returns the candidates scored, best first,
// without duplicates. It stops early once a candidate scores 94 or more.
func (y *YtDlp) Find(ctx context.Context, sources []string, t provider.Track) ([]match.Candidate, error) {
	seen := map[string]bool{}
	var all []match.Candidate
	var firstErr error
	for _, source := range sources {
		for _, q := range Queries(t) {
			cands, err := y.Search(ctx, source, q, 8)
			if errors.Is(err, ErrProxy) {
				return nil, err
			}
			if err != nil {
				firstErr = cmp(firstErr, err)
				continue
			}
			for _, c := range cands {
				if !seen[c.ID] {
					seen[c.ID] = true
					all = append(all, c)
				}
			}
			if best := match.Best(t, all); len(best) > 0 && best[0].Score >= 94 {
				return best, nil
			}
		}
	}
	if len(all) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return match.Best(t, all), nil
}

func cmp(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

// Download fetches the candidate's audio as Ogg Opus into dir and returns the file's path.
// The best audio up to kbps is taken; yt-dlp remuxes an Opus stream as it is and re-encodes
// anything else.
func (y *YtDlp) Download(ctx context.Context, c match.Candidate, dir string, kbps int, progress func(float64)) (string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	// Progress on lines of their own (--progress shows it although --print makes yt-dlp quiet).
	common := []string{"--ignore-config", "--no-warnings", "--color", "never", "--newline", "--progress",
		"--progress-template", "download:" + progressMark + "%(progress.downloaded_bytes)s %(progress.total_bytes)s %(progress.total_bytes_estimate)s"}
	if y.Proxy != "" {
		common = append(common, "--proxy", y.Proxy)
	}
	if y.JSRuntime != "" {
		common = append(common, "--js-runtimes", y.JSRuntime)
	}
	onLine := func(line string) {
		if progress == nil {
			return
		}
		f := strings.Fields(line)
		if len(f) < 3 {
			return
		}
		done, err := strconv.ParseFloat(f[0], 64)
		if err != nil {
			return
		}
		total, err := strconv.ParseFloat(f[1], 64)
		if err != nil || total <= 0 {
			total, _ = strconv.ParseFloat(f[2], 64)
		}
		if total > 0 {
			progress(min(100, 100*done/total))
		}
	}
	out, err := y.runWatched(ctx, y.DownloadTimeout, common, []string{
		"--no-playlist", "--no-overwrites", "--no-part", "--no-mtime",
		"--format", fmt.Sprintf("bestaudio[acodec=opus][abr<=%d]/bestaudio[abr<=%d]/bestaudio/best", kbps, kbps),
		"--extract-audio", "--audio-format", "opus", "--audio-quality", fmt.Sprintf("%dK", kbps),
		"--sleep-requests", "1",
		"--output", filepath.Join(dir, "%(id)s.%(ext)s"),
		"--print", "after_move:filepath",
		"--", c.URL,
	}, onLine)
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(string(out))
	if i := strings.LastIndex(path, "\n"); i >= 0 {
		path = path[i+1:]
	}
	clean, err := filepath.Abs(path)
	if err != nil || !strings.HasPrefix(clean, filepath.Clean(dir)+string(filepath.Separator)) || !strings.HasSuffix(clean, ".opus") {
		return "", fmt.Errorf("yt-dlp wrote %q, not an Opus file in %s", path, dir)
	}
	return clean, nil
}

// Version is yt-dlp's version, for the UI and the metrics.
func (y *YtDlp) Version(ctx context.Context) (string, error) {
	out, err := y.run(ctx, 20*time.Second, []string{"--version"})
	return strings.TrimSpace(string(out)), err
}
