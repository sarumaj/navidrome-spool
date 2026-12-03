// SPDX-License-Identifier: GPL-3.0-or-later

package nextcloud

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// standIn answers as Nextcloud's WebDAV does for the folder Playlists of the account spool,
// without a socket: a PROPFIND of the folder and of Old, and a GET of a file.
type standIn struct{ seen []string }

func (s *standIn) RoundTrip(r *http.Request) (*http.Response, error) {
	s.seen = append(s.seen, r.Method+" "+r.URL.EscapedPath())
	rec := httptest.NewRecorder()
	if user, pass, _ := r.BasicAuth(); user != "spool" || pass != "secret" {
		rec.WriteHeader(http.StatusUnauthorized)
		return rec.Result(), nil
	}
	switch r.Method + " " + r.URL.EscapedPath() {
	case "PROPFIND /nc/remote.php/dav/files/spool/Playlists/":
		rec.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(rec, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
<d:response><d:href>/nc/remote.php/dav/files/spool/Playlists/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
<d:response><d:href>/nc/remote.php/dav/files/spool/Playlists/Road%20trip.csv</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>42</d:getcontentlength></d:prop></d:propstat></d:response>
<d:response><d:href>/nc/remote.php/dav/files/spool/Playlists/Old/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
</d:multistatus>`)
	case "GET /nc/remote.php/dav/files/spool/Playlists/Road%20trip.csv":
		_, _ = io.WriteString(rec, "Track Name,Artist Name(s)\nSong,Band\n")
	default:
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

func client(t *testing.T, s *standIn) *Client {
	t.Helper()
	c, err := New("https://cloud.example.org/nc/", "spool", "secret", "/Playlists/", &http.Client{Transport: s})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestListsFoldersFirstAndNotTheFolderItself(t *testing.T) {
	entries, err := client(t, &standIn{}).List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{{Name: "Old", Path: "Old", Folder: true}, {Name: "Road trip.csv", Path: "Road trip.csv", Size: 42}}
	if len(entries) != len(want) || entries[0] != want[0] || entries[1] != want[1] {
		t.Fatalf("%+v", entries)
	}
}

func TestOpensAFileWithinItsLimit(t *testing.T) {
	c := client(t, &standIn{})
	body, err := c.Open(context.Background(), "Road trip.csv", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(body)
	_ = body.Close()
	if !strings.HasPrefix(string(data), "Track Name") {
		t.Fatalf("%q", data)
	}
	if _, err := c.Open(context.Background(), "missing.csv", 1<<20); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestPathsStayInTheFolder(t *testing.T) {
	s := &standIn{}
	c := client(t, s)
	for _, bad := range []string{"../other", "Old/../../x", "./a", "a//b"} {
		if _, err := c.List(context.Background(), bad); err == nil {
			t.Errorf("%q was listed", bad)
		}
		if _, err := c.Open(context.Background(), bad, 10); err == nil {
			t.Errorf("%q was opened", bad)
		}
	}
	if len(s.seen) != 0 {
		t.Fatalf("requests left the folder: %v", s.seen)
	}
	if got, _ := Clean("/Old/2024/"); got != "Old/2024" {
		t.Fatalf("clean: %q", got)
	}
}

func TestAWrongPasswordIsAnError(t *testing.T) {
	c, _ := New("https://cloud.example.org/nc", "spool", "wrong", "Playlists", &http.Client{Transport: &standIn{}})
	if _, err := c.List(context.Background(), ""); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
}
