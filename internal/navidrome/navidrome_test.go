// SPDX-License-Identifier: GPL-3.0-or-later

package navidrome

import (
	"context"
	"crypto/md5" //nolint:gosec // the protocol's
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCallsSignInAndErrors(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		sum := md5.Sum([]byte("pw" + r.PostForm.Get("s"))) //nolint:gosec // the protocol's
		if r.PostForm.Get("u") != "anna" || r.PostForm.Get("t") != hex.EncodeToString(sum[:]) || r.PostForm.Get("f") != "json" {
			_, _ = fmt.Fprint(w, `{"subsonic-response":{"status":"failed","error":{"code":40,"message":"Wrong username or password"}}}`)
			return
		}
		method := strings.TrimPrefix(r.URL.Path, "/rest/")
		seen = append(seen, method+" "+strings.Join(r.PostForm["songId"], ","))
		switch method {
		case "createPlaylist":
			if r.PostForm.Get("playlistId") == "gone" {
				_, _ = fmt.Fprint(w, `{"subsonic-response":{"status":"failed","error":{"code":70,"message":"not found"}}}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"subsonic-response":{"status":"ok","playlist":{"id":"p1","name":"x"}}}`)
		case "getPlaylist":
			_, _ = fmt.Fprint(w, `{"subsonic-response":{"status":"failed","error":{"code":70,"message":"not found"}}}`)
		case "search3":
			_, _ = fmt.Fprint(w, `{"subsonic-response":{"status":"ok","searchResult3":{"song":[{"id":"s1","title":"One","duration":200,"path":"A/B/c.opus"}]}}}`)
		default:
			_, _ = fmt.Fprint(w, `{"subsonic-response":{"status":"ok"}}`)
		}
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, User: "anna", Password: "pw"}
	ctx := context.Background()
	if err := c.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if songs, err := c.Search(ctx, "One", 5); err != nil || len(songs) != 1 || songs[0].Path != "A/B/c.opus" {
		t.Fatalf("%+v %v", songs, err)
	}
	if id, err := c.Create(ctx, "x", []string{"s1", "s2"}); err != nil || id != "p1" {
		t.Fatalf("%q %v", id, err)
	}
	if err := c.Replace(ctx, "gone", []string{"s1"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("replace gone: %v", err)
	}
	if _, err := c.Playlist(ctx, "gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("getPlaylist gone: %v", err)
	}
	if err := c.Star(ctx); err != nil || len(seen) != 5 {
		t.Fatalf("an empty star was sent: %v %v", seen, err)
	}
	if seen[2] != "createPlaylist s1,s2" {
		t.Errorf("%v", seen)
	}
	bad := &Client{URL: srv.URL, User: "anna", Password: "wrong"}
	var apiErr *Error
	if err := bad.Ping(ctx); !errors.As(err, &apiErr) || apiErr.Code != 40 {
		t.Errorf("wrong password: %v", err)
	}
}

func TestUnixSocket(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/nd.sock"
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/ping" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprint(w, `{"subsonic-response":{"status":"ok"}}`)
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(l) }()
	defer func() { _ = srv.Close() }()
	client, err := HTTPClient("unix:" + path)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{URL: "unix:" + path, User: "anna", Password: "pw", HTTP: client}
	if err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
}
