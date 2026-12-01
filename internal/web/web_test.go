// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/engine"
	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/listenbrainz"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify/spotifytest"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

const conf = `
public_url: https://spool.example.org
auth: { header: Remote-User, trusted_proxies: [192.0.2.1] }
providers: { spotify: { client_id: client } }
navidrome: { url: http://navidrome:4533 }
people: [{ name: anna, library: /music/anna }, { name: ben, library: /music/ben }]
`

type env struct {
	t       *testing.T
	fake    *spotifytest.Fake
	handler http.Handler
	store   *store.Store
	server  *Server
}

func setup(t *testing.T) *env {
	t.Helper()
	c, err := config.Parse([]byte(conf))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "spool.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	box, _ := secret.New("0123456789abcdef0123456789abcdef")
	fake := spotifytest.New()
	t.Cleanup(fake.Close)
	sp := spotify.New("client", http.DefaultClient)
	sp.AccountsURL, sp.APIURL = fake.AccountsURL(), fake.APIURL()
	providers := map[string]provider.Provider{"spotify": sp}
	eng := engine.New()
	eng.Config, eng.Store, eng.Box, eng.Providers = c, db, box, providers
	s := &Server{Config: c, Store: db, Box: box, Providers: providers, Engine: eng}
	h, err := s.Handler()
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Agree(context.Background(), "anna")
	return &env{t: t, fake: fake, handler: h, store: db, server: s}
}

// do sends a request as the person through the trusted proxy ("" names nobody).
func (e *env) do(method, target, person string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	req.RemoteAddr = "192.0.2.1:4000"
	if person != "" {
		req.Header.Set("Remote-User", person)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

// connect signs the person in to the fake Spotify and returns the callback's response.
func (e *env) connect(person, callbackAs string) *httptest.ResponseRecorder {
	rec := e.do("GET", "/connect/spotify", person, nil)
	if rec.Code != http.StatusFound {
		e.t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	auth, _ := url.Parse(rec.Header().Get("Location"))
	q := auth.Query()
	if q.Get("redirect_uri") != "https://spool.example.org/connect/spotify/callback" {
		e.t.Fatalf("redirect %q", q.Get("redirect_uri"))
	}
	code := e.fake.Code(q.Get("code_challenge"))
	return e.do("GET", "/connect/spotify/callback?code="+code+"&state="+url.QueryEscape(q.Get("state")), callbackAs, nil)
}

func TestOnlyTrustedProxyAndKnownPeople(t *testing.T) {
	e := setup(t)
	req := httptest.NewRequest("GET", "/", nil)
	req.RemoteAddr = "203.0.113.9:4000"
	req.Header.Set("Remote-User", "anna")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("untrusted source: %d", rec.Code)
	}
	if rec := e.do("GET", "/", "mallory", nil); rec.Code != http.StatusForbidden {
		t.Errorf("unknown person: %d", rec.Code)
	}
	if rec := e.do("GET", "/", "", nil); rec.Code != http.StatusForbidden {
		t.Errorf("nobody: %d", rec.Code)
	}
	if rec := e.do("GET", "/healthz", "", nil); rec.Code != http.StatusOK {
		t.Errorf("healthz: %d", rec.Code)
	}
	if rec := e.do("GET", "/icon.svg", "", nil); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" {
		t.Errorf("icon: %d", rec.Code)
	}
}

func TestConnectListAndDisconnect(t *testing.T) {
	e := setup(t)
	e.fake.Playlists = []map[string]any{
		spotifytest.Playlist("own", "Road trip", "anna", 2, false),
		spotifytest.Playlist("followed", "Today's Hits", "spotify", 50, false),
	}
	e.fake.Items["own"] = []map[string]any{{"added_at": "2026-01-02T03:04:05Z", "item": spotifytest.Track("t1", "Song One", 185, "Artist")}}
	if rec := e.do("GET", "/", "anna", nil); !strings.Contains(rec.Body.String(), "Connect Spotify") {
		t.Fatalf("before: %s", rec.Body)
	}
	if rec := e.connect("anna", "anna"); rec.Code != http.StatusSeeOther {
		t.Fatalf("callback: %d %s", rec.Code, rec.Body)
	}
	c, err := e.store.GetConnection(context.Background(), "anna", "spotify")
	if err != nil || c.Account != "Anna Example" || strings.Contains(string(c.Sealed), e.fake.Refresh) {
		t.Fatalf("stored %+v %v", c, err)
	}
	home := e.do("GET", "/", "anna", nil).Body.String()
	for _, want := range []string{"Anna Example", "Road trip", "Today&#39;s Hits", "copy it into a playlist of your own", "/playlists/spotify/own"} {
		if !strings.Contains(home, want) {
			t.Errorf("home lacks %q", want)
		}
	}
	if strings.Contains(home, "/playlists/spotify/followed") {
		t.Error("an unreadable playlist is linked")
	}
	if body := e.do("GET", "/playlists/spotify/own", "anna", nil).Body.String(); !strings.Contains(body, "Song One") || !strings.Contains(body, "3:05") {
		t.Errorf("playlist page: %s", body)
	}
	// Ben is not connected and does not see Anna's connection.
	if body := e.do("GET", "/", "ben", nil).Body.String(); !strings.Contains(body, "Connect Spotify") || strings.Contains(body, "Road trip") {
		t.Errorf("ben sees: %s", body)
	}
	if rec := e.do("GET", "/playlists/spotify/own", "ben", nil); rec.Code != http.StatusNotFound {
		t.Errorf("ben opens anna's playlist: %d", rec.Code)
	}
	// Disconnecting needs a form from this site.
	if rec := e.do("POST", "/connect/spotify/remove", "anna", map[string]string{"Origin": "https://evil.example.org"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site remove: %d", rec.Code)
	}
	if rec := e.do("POST", "/connect/spotify/remove", "anna", map[string]string{"Origin": "https://spool.example.org"}); rec.Code != http.StatusSeeOther {
		t.Errorf("remove: %d", rec.Code)
	}
	if _, err := e.store.GetConnection(context.Background(), "anna", "spotify"); err == nil {
		t.Error("still connected")
	}
}

func TestCallbackOfAnotherPersonIsRefused(t *testing.T) {
	e := setup(t)
	if rec := e.connect("anna", "ben"); rec.Code != http.StatusBadRequest {
		t.Fatalf("ben finished anna's sign-in: %d", rec.Code)
	}
	if _, err := e.store.GetConnection(context.Background(), "ben", "spotify"); err == nil {
		t.Error("ben got a connection")
	}
}

func TestRevokedSignInAsksAgain(t *testing.T) {
	e := setup(t)
	e.connect("anna", "anna")
	e.fake.Access = "changed" // the stored access token stops working
	e.fake.RefuseRefresh = true
	body := e.do("GET", "/", "anna", nil).Body.String()
	if !strings.Contains(body, "Connect again") {
		t.Fatalf("home: %s", body)
	}
	if c, _ := e.store.GetConnection(context.Background(), "anna", "spotify"); c.Status != store.StatusNeedsSignIn {
		t.Errorf("status %q", c.Status)
	}
}

func (e *env) post(target, person string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", target, strings.NewReader(form.Encode()))
	req.RemoteAddr = "192.0.2.1:4000"
	req.Header.Set("Remote-User", person)
	req.Header.Set("Origin", "https://spool.example.org")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

func TestPicksAndReview(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.fake.Playlists = []map[string]any{
		spotifytest.Playlist("own", "Road trip", "anna", 1, false),
		spotifytest.Playlist("followed", "Today's Hits", "spotify", 50, false),
	}
	e.connect("anna", "anna")
	rec := e.post("/picks/spotify", "anna", url.Values{"list": {"own", "followed", "made-up", store.Favourites}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("picks: %d %s", rec.Code, rec.Body)
	}
	picks, _ := e.store.Picks(ctx, "anna")
	if len(picks) != 2 || picks[0].List != "own" && picks[1].List != "own" {
		t.Fatalf("only readable, known lists are picked: %+v", picks)
	}
	body := e.do("GET", "/", "anna", nil).Body.String()
	if !strings.Contains(body, `value="own" checked`) {
		t.Errorf("the pick is not ticked")
	}
	// Only Favourites and own were picked: nothing else may show ticked (a template's index of a
	// missing struct counted as true, and the next Save picked every list).
	_ = e.post("/picks/spotify", "anna", url.Values{"list": {"own"}})
	body = e.do("GET", "/", "anna", nil).Body.String()
	if strings.Count(body, "checked") != 1 || !strings.Contains(body, `value="own" checked`) {
		t.Errorf("%d boxes ticked, want 1", strings.Count(body, "checked"))
	}

	// A song waiting for review, wanted by anna only.
	id, _ := e.store.Resolve(ctx, "spotify", provider.Track{ID: "t1", Title: "Obscure"})
	_ = e.store.SetWants(ctx, "anna", "spotify", "own", []int64{id})
	song, _ := e.store.Song(ctx, id)
	song.State = store.Review
	song.Candidates = []match.Candidate{{URL: "https://www.youtube.com/watch?v=abc", Title: "Obscure"}}
	_ = e.store.UpdateSong(ctx, song)
	if body := e.do("GET", "/queue", "anna", nil).Body.String(); !strings.Contains(body, "Obscure") || !strings.Contains(body, "Take") {
		t.Errorf("queue: %s", body)
	}
	if rec := e.post("/songs/"+strconv.FormatInt(id, 10)+"/pick", "ben", url.Values{"candidate": {"0"}}); rec.Code != http.StatusNotFound {
		t.Errorf("ben picked anna's song: %d", rec.Code)
	}
	if rec := e.post("/songs/"+strconv.FormatInt(id, 10)+"/pick", "anna", url.Values{"url": {"https://evil.example.org/x"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("a foreign address was taken: %d", rec.Code)
	}
	if rec := e.post("/songs/"+strconv.FormatInt(id, 10)+"/pick", "anna", url.Values{"candidate": {"0"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("pick: %d %s", rec.Code, rec.Body)
	}
	song, _ = e.store.Song(ctx, id)
	if song.State != store.Waiting || song.SourceURL != "https://www.youtube.com/watch?v=abc" {
		t.Errorf("%+v", song)
	}
}

func TestFormConnectAndUpload(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	lb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/1/user/anna-lb/playlists" {
			_, _ = w.Write([]byte(`{"playlists": []}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer lb.Close()
	l := listenbrainz.New(lb.Client())
	l.APIURL = lb.URL
	e.server.Providers["listenbrainz"] = l
	e.server.Engine.Providers["listenbrainz"] = l
	e.server.Providers["files"] = &files.Files{Store: e.store}
	e.server.Engine.Providers["files"] = e.server.Providers["files"]
	if body := e.do("GET", "/connect/listenbrainz", "anna", nil).Body.String(); !strings.Contains(body, `name="user"`) {
		t.Fatalf("form: %s", body)
	}
	if rec := e.post("/connect/listenbrainz", "anna", url.Values{"user": {"nobody"}}); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "no user") {
		t.Errorf("unknown user: %d %s", rec.Code, rec.Body)
	}
	if rec := e.post("/connect/listenbrainz", "anna", url.Values{"user": {"anna-lb"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}
	if c, err := e.store.GetConnection(ctx, "anna", "listenbrainz"); err != nil || c.Account != "anna-lb" {
		t.Fatalf("%+v %v", c, err)
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "Road trip.m3u")
	_, _ = fw.Write([]byte("#EXTINF:200,Artist - One\na.mp3\n"))
	_ = mw.Close()
	req := httptest.NewRequest("POST", "/files", &body)
	req.RemoteAddr = "192.0.2.1:4000"
	req.Header.Set("Remote-User", "anna")
	req.Header.Set("Origin", "https://spool.example.org")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	ups, _ := e.store.Uploads(ctx, "anna", false)
	picks, _ := e.store.Picks(ctx, "anna")
	if len(ups) != 1 || ups[0].Name != "Road trip" || ups[0].Count != 1 || len(picks) != 1 || picks[0].Provider != "files" {
		t.Fatalf("%+v %+v", ups, picks)
	}
	if body := e.do("GET", "/", "anna", nil).Body.String(); !strings.Contains(body, "Road trip") || !strings.Contains(body, "Connect Spotify") {
		t.Errorf("home: %s", body)
	}
	if rec := e.post("/files/"+strconv.FormatInt(ups[0].ID, 10)+"/delete", "anna", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", rec.Code)
	}
	if ups, _ := e.store.Uploads(ctx, "anna", false); len(ups) != 0 {
		t.Error("not deleted")
	}
}

func TestHistoryExportAndRestore(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.server.Providers["files"] = &files.Files{Store: e.store}
	_, _ = e.store.RecordSnapshot(ctx, store.Snapshot{Person: "anna", Provider: "spotify", List: "own", Name: "Road trip",
		Tracks: []provider.Track{{ID: "t1", Title: "One"}}})
	_, _ = e.store.RecordSnapshot(ctx, store.Snapshot{Person: "anna", Provider: "spotify", List: "own", Name: "Road trip",
		Tracks: []provider.Track{{ID: "t2", Title: "Two"}}})
	body := e.do("GET", "/history/spotify/own", "anna", nil).Body.String()
	if !strings.Contains(body, "added</span> Two") || !strings.Contains(body, "removed</span> One") {
		t.Fatalf("%s", body)
	}
	if rec := e.do("GET", "/history/spotify/own", "ben", nil); rec.Code != http.StatusNotFound {
		t.Errorf("ben sees anna's history: %d", rec.Code)
	}
	snaps, _ := e.store.Snapshots(ctx, "anna", "spotify", "own")
	id := strconv.FormatInt(snaps[1].ID, 10)
	rec := e.do("GET", "/history/spotify/own/"+id+".json", "anna", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"One"`) || !strings.Contains(rec.Header().Get("Content-Disposition"), "Road trip") {
		t.Fatalf("export: %d %s", rec.Code, rec.Body)
	}
	if rec := e.post("/history/spotify/own/"+id+"/restore", "anna", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("restore: %d %s", rec.Code, rec.Body)
	}
	ups, _ := e.store.Uploads(ctx, "anna", true)
	if len(ups) != 1 || !strings.HasPrefix(ups[0].Name, "Road trip (") || ups[0].Tracks[0].ID != "t1" {
		t.Fatalf("%+v", ups)
	}
}

func TestAgreementAndStatus(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	// Ben has not confirmed: he is asked to, and may not keep anything yet.
	body := e.do("GET", "/", "ben", nil).Body.String()
	if !strings.Contains(body, `action="/agree"`) {
		t.Fatal("ben is not asked to confirm")
	}
	if rec := e.post("/picks/spotify", "ben", url.Values{"list": {store.Favourites}}); rec.Code != http.StatusForbidden {
		t.Errorf("ben kept a list before confirming: %d", rec.Code)
	}
	if rec := e.post("/agree", "ben", url.Values{"rights": {"on"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("one box was enough: %d", rec.Code)
	}
	if rec := e.post("/agree", "ben", url.Values{"rights": {"on"}, "sources": {"on"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("agree: %d %s", rec.Code, rec.Body)
	}
	if ok, _ := e.store.Agreed(ctx, "ben"); !ok {
		t.Error("not recorded")
	}
	if strings.Contains(e.do("GET", "/", "ben", nil).Body.String(), `action="/agree"`) {
		t.Error("asked again")
	}
	rec := e.do("GET", "/status.json", "anna", nil)
	var st map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil || st["stats"] == nil || st["queueKey"] == nil || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s %v", rec.Body, err)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "json") {
		t.Error(rec.Header().Get("Content-Type"))
	}
}

func TestOthersSongsAreNotShownAsFetching(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id, _ := e.store.Resolve(ctx, "spotify", provider.Track{ID: "t1", Title: "Anna's secret song"})
	_ = e.store.SetPicks(ctx, "anna", "spotify", map[string]string{"own": "Mine"})
	_ = e.store.SetWants(ctx, "anna", "spotify", "own", []int64{id})
	song, _ := e.store.Song(ctx, id)
	e.server.Engine.SetFetchingForTest(&song)
	if !strings.Contains(e.do("GET", "/status.json", "anna", nil).Body.String(), "secret song") {
		t.Error("anna does not see her own song")
	}
	if strings.Contains(e.do("GET", "/status.json", "ben", nil).Body.String(), "secret song") ||
		strings.Contains(e.do("GET", "/", "ben", nil).Body.String(), "secret song") {
		t.Error("ben sees anna's song")
	}
}

// The files' favourites have a card only with a favourites file, no Keep switch (a Save cannot
// drop them), and go with the last such file; a provider's are named after it.
func TestFavouritesFromFiles(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.server.Providers["files"] = &files.Files{Store: e.store}
	e.server.Engine.Providers["files"] = e.server.Providers["files"]
	if body := e.do("GET", "/", "anna", nil).Body.String(); strings.Contains(body, "Favourites from files") {
		t.Error("a favourites card without a favourites file")
	}
	id, _ := e.store.SaveUpload(ctx, store.Upload{Person: "anna", Name: "Liked export", Favourites: true,
		Tracks: []provider.Track{{ID: "t1", Title: "One"}}})
	_ = e.store.AddPick(ctx, "anna", "files", store.Favourites, "Favourites")
	body := e.do("GET", "/", "anna", nil).Body.String()
	if !strings.Contains(body, "Favourites from files") || !strings.Contains(body, "Liked export") {
		t.Errorf("no card with its file: %s", body)
	}
	if strings.Contains(body, `value="`+store.Favourites+`"`) {
		t.Error("the files' favourites have a Keep switch")
	}
	_ = e.post("/picks/files", "anna", url.Values{})
	if picks, _ := e.store.Picks(ctx, "anna"); len(picks) != 1 || picks[0].List != store.Favourites {
		t.Errorf("a Save dropped the favourites: %+v", picks)
	}
	if rec := e.post("/files/"+strconv.FormatInt(id, 10)+"/delete", "anna", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("delete: %d", rec.Code)
	}
	if picks, _ := e.store.Picks(ctx, "anna"); len(picks) != 0 {
		t.Errorf("the favourites stayed without their file: %+v", picks)
	}
}
