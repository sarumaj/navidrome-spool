// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"git.ciepiela.org/dawid/navidrome-spool/internal/nextcloud"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
)

// shared answers as the Nextcloud folder Playlists of the account spool, without a socket: a
// folder Old, a playlist file and a photo (which the page leaves out).
type shared struct{}

func (shared) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	switch r.Method + " " + r.URL.EscapedPath() {
	case "PROPFIND /remote.php/dav/files/spool/Playlists/":
		rec.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(rec, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
<d:response><d:href>/remote.php/dav/files/spool/Playlists/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
<d:response><d:href>/remote.php/dav/files/spool/Playlists/Old/</d:href><d:propstat><d:prop><d:resourcetype><d:collection/></d:resourcetype></d:prop></d:propstat></d:response>
<d:response><d:href>/remote.php/dav/files/spool/Playlists/Road%20trip.csv</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>60</d:getcontentlength></d:prop></d:propstat></d:response>
<d:response><d:href>/remote.php/dav/files/spool/Playlists/cover.jpg</d:href><d:propstat><d:prop><d:resourcetype/><d:getcontentlength>9</d:getcontentlength></d:prop></d:propstat></d:response>
</d:multistatus>`)
	case "GET /remote.php/dav/files/spool/Playlists/Road%20trip.csv":
		_, _ = io.WriteString(rec, "Track URI,Track Name,Artist Name(s)\nspotify:track:1,Song,Band\n")
	default:
		rec.WriteHeader(http.StatusNotFound)
	}
	return rec.Result(), nil
}

func TestPickFromNextcloud(t *testing.T) {
	e := setup(t)
	e.server.Providers["files"] = &files.Files{Store: e.store}
	e.server.Engine.Providers["files"] = e.server.Providers["files"]
	if strings.Contains(e.do("GET", "/", "anna", nil).Body.String(), `href="/nextcloud"`) {
		t.Error("a Nextcloud link without a Nextcloud folder")
	}
	nc, err := nextcloud.New("https://cloud.example.org", "spool", "secret", "Playlists", &http.Client{Transport: shared{}})
	if err != nil {
		t.Fatal(err)
	}
	e.server.Nextcloud = nc
	if !strings.Contains(e.do("GET", "/", "anna", nil).Body.String(), `href="/nextcloud"`) {
		t.Error("no Nextcloud link")
	}
	page := e.do("GET", "/nextcloud", "anna", nil)
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, "Road trip.csv") || !strings.Contains(body, "Old") {
		t.Fatalf("page: %d %s", page.Code, body)
	}
	if strings.Contains(body, "cover.jpg") {
		t.Error("a file that is no playlist is offered")
	}
	if rec := e.do("GET", "/nextcloud?path=../x", "anna", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("a path out of the folder: %d", rec.Code)
	}
	rec := e.post("/nextcloud/take", "anna", url.Values{"path": {"Road trip.csv"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("take: %d %s", rec.Code, rec.Body)
	}
	ups, _ := e.store.Uploads(context.Background(), "anna", false)
	if len(ups) != 1 || ups[0].Name != "Road trip" || ups[0].Count != 1 {
		t.Fatalf("uploads: %+v", ups)
	}
	if rec := e.post("/nextcloud/take", "anna", url.Values{"path": {"cover.jpg"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("a photo taken: %d", rec.Code)
	}
}
