// SPDX-License-Identifier: GPL-3.0-or-later

// Package web is spool's web UI: who is signed in (a trusted reverse proxy's header), the
// providers' sign-ins (OAuth with PKCE) and the pages that list a person's playlists and
// favourites. Server-rendered HTML; each person sees their own connections only.
package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/engine"
	"git.ciepiela.org/dawid/navidrome-spool/internal/nextcloud"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

// static are the stylesheet and the script, served at /static/.
//
//go:embed static
var static embed.FS

// icon is the app's icon (two spools), for a start page's tile.
//
//go:embed templates/icon.svg
var icon []byte

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"minutes": func(d time.Duration) string {
		s := int(d.Round(time.Second).Seconds())
		return fmt.Sprintf("%d:%02d", s/60, s%60)
	},
	"inc":  func(i int) int { return i + 1 },
	"join": func(s []string) string { return strings.Join(s, ", ") },
	"ago":  ago,
	"songs": func(n int) string {
		if n == 1 {
			return "1 song"
		}
		return strconv.Itoa(n) + " songs"
	},
	"in": until,
	"initial": func(s string) string {
		for _, r := range s {
			return string(r)
		}
		return "?"
	},
	"youtubeThumb": youtubeThumb,
	"plain":        plainError,
	"plainList":    plainListError,
	"pct": func(n, of int) int {
		if of <= 0 {
			return 0
		}
		return n * 100 / of
	},
}).ParseFS(templateFiles, "templates/*.html"))

// Server is the web UI.
type Server struct {
	Config    *config.Config
	Store     *store.Store
	Box       *secret.Box
	Providers map[string]provider.Provider
	Engine    *engine.Engine
	// Nextcloud is the folder people pick playlist files from (providers.files.nextcloud); nil:
	// none.
	Nextcloud *nextcloud.Client
	// Unix is true when the server listens on a Unix socket (the "unix" trusted source).
	Unix    bool
	Log     *slog.Logger
	trusted []config.Trusted
}

type personKey struct{}

// MetricsHandler serves /metrics alone, for a listener of its own (metrics.listen): it names
// the people, so it is not on the public address.
func (s *Server) MetricsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", s.metrics)
	return mux
}

// Handler returns the routes, behind the sign-in.
func (s *Server) Handler() (http.Handler, error) {
	for _, t := range s.Config.Auth.TrustedProxies {
		parsed, err := config.ParseTrusted(t)
		if err != nil {
			return nil, err
		}
		s.trusted = append(s.trusted, parsed)
	}
	if s.Log == nil {
		s.Log = slog.Default()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.home)
	mux.HandleFunc("GET /connect/{provider}", s.connect)
	mux.HandleFunc("POST /connect/{provider}", s.connectForm)
	mux.HandleFunc("GET /history/{provider}/{list}", s.history)
	mux.HandleFunc("GET /history/{provider}/{list}/{id}", s.exportSnapshot)
	mux.HandleFunc("POST /history/{provider}/{list}/{id}/restore", s.restoreSnapshot)
	mux.HandleFunc("POST /files", s.upload)
	mux.HandleFunc("GET /nextcloud", s.nextcloudPage)
	mux.HandleFunc("POST /nextcloud/take", s.nextcloudTake)
	mux.HandleFunc("POST /files/{id}/delete", s.deleteUpload)
	mux.HandleFunc("GET /connect/{provider}/callback", s.callback)
	mux.HandleFunc("POST /connect/{provider}/remove", s.remove)
	mux.HandleFunc("GET /playlists/{provider}/{id}", s.playlist)
	mux.HandleFunc("GET /favourites/{provider}", s.favourites)
	mux.HandleFunc("POST /picks/{provider}", s.setPicks)
	mux.HandleFunc("POST /sync", s.syncNow)
	mux.HandleFunc("POST /agree", s.agree)
	mux.HandleFunc("GET /status.json", s.status)
	mux.HandleFunc("GET /queue", s.queue)
	mux.HandleFunc("POST /songs/{id}/{action}", s.songAction)
	mux.HandleFunc("GET /duplicates", s.duplicates)
	mux.HandleFunc("POST /duplicates/merge", s.mergeDuplicates)
	mux.HandleFunc("POST /duplicates/albums/merge", s.mergeAlbums)
	outer := http.NewServeMux()
	outer.HandleFunc("GET /healthz", s.healthz)
	outer.Handle("GET /static/", http.FileServerFS(static))
	outer.HandleFunc("GET /icon.svg", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(icon)
	})
	outer.Handle("/", s.signedIn(mux))
	return securityHeaders(outer), nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; img-src 'self' https:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) healthz(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.Ping(r.Context()); err != nil {
		http.Error(w, "database: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

// fromTrusted says whether the request came from a trusted reverse proxy.
func (s *Server) fromTrusted(r *http.Request) bool {
	if s.Unix {
		for _, t := range s.trusted {
			if t.Unix {
				return true
			}
		}
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	for _, t := range s.trusted {
		if t.Net != nil && ip != nil && t.Net.Contains(ip) {
			return true
		}
	}
	return false
}

// signedIn admits a request only from a trusted proxy that names a configured person.
func (s *Server) signedIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.fromTrusted(r) {
			http.Error(w, "not through the trusted reverse proxy", http.StatusForbidden)
			return
		}
		person, ok := s.Config.Person(r.Header.Get(s.Config.Auth.Header))
		if !ok {
			http.Error(w, "you have no access to this service", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), personKey{}, person)))
	})
}

func personOf(r *http.Request) config.Person { return r.Context().Value(personKey{}).(config.Person) }

// sameOrigin refuses a form posted from another site (a request forged in the person's browser).
func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		if ref, err := url.Parse(r.Header.Get("Referer")); err == nil && ref.Host != "" {
			origin = ref.Scheme + "://" + ref.Host
		}
	}
	return origin == s.Config.PublicURL
}

func (s *Server) redirectURL(name string) string {
	return s.Config.PublicURL + "/connect/" + url.PathEscape(name) + "/callback"
}

// page renders a template with what every page shows: the title, the navigation's current
// entry, the person, how many songs wait for their choice, and a message after an action.
func (s *Server) page(w http.ResponseWriter, r *http.Request, status int, name, title, nav string, data map[string]any) {
	person := personOf(r)
	if data == nil {
		data = map[string]any{}
	}
	data["Title"], data["Nav"], data["Person"], data["IsAdmin"] = title, nav, person.Name, person.Admin
	st := s.stats(r, person.Name)
	data["ReviewCount"] = st.Review
	data["QueueKey"] = st.key()
	if msg, ok := flashes[r.URL.Query().Get("done")]; ok {
		data["Flash"] = msg
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := templates.ExecuteTemplate(w, name, data); err != nil {
		s.Log.Error("render", "template", name, "error", err)
	}
}

// flashes are the messages a redirect after an action asks for (?done=<key>).
var flashes = map[string]string{
	"picks":      "Saved. spool reads the lists now; their songs come one after the other.",
	"sync":       "Syncing now: spool reads your lists and brings Navidrome up to date.",
	"connected":  "Connected.",
	"removed":    "Disconnected. What came in stays in your library.",
	"uploaded":   "Uploaded and kept: its songs come one after the other.",
	"upload-off": "The file is removed, and its playlist is no longer kept.",
	"picked":     "Taken: that upload is fetched next.",
	"skipped":    "Skipped: spool will not fetch this song.",
	"retry":      "spool searches for the song again.",
	"restored":   "Restored as a playlist of its own.",
	"agreed":     "Thank you. You can now choose what to keep.",
	"merged":     "Merged: the lists now hold the song kept, and the others' files are in spool's trash.",
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	s.page(w, r, status, "error.html", "Something went wrong", "", map[string]any{"Message": message})
}

func (s *Server) back(w http.ResponseWriter, r *http.Request, path, done string) {
	http.Redirect(w, r, s.Config.PublicURL+path+"?done="+done, http.StatusSeeOther)
}

func (s *Server) conn(ctx context.Context, person, name string) (*provider.Conn, error) {
	return s.Engine.OpenConn(ctx, person, name)
}

func (s *Server) signInLost(ctx context.Context, person, name string, err error) {
	s.Engine.SignInLost(ctx, person, name, err)
}

func (s *Server) oauth(w http.ResponseWriter, r *http.Request) (provider.OAuth, bool) {
	p, ok := s.Providers[r.PathValue("provider")].(provider.OAuth)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "No such provider.")
	}
	return p, ok
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails (crypto/rand panics instead)
	return base64.RawURLEncoding.EncodeToString(b)
}

// connect starts a provider's sign-in: for OAuth a state for the callback and a PKCE
// verifier, kept sealed in the database for ten minutes; for a form provider its form.
func (s *Server) connect(w http.ResponseWriter, r *http.Request) {
	if f, ok := s.Providers[r.PathValue("provider")].(provider.Form); ok {
		s.page(w, r, http.StatusOK, "connect.html", "Connect "+f.Display(), "library",
			map[string]any{"Provider": f.Name(), "Display": f.Display(), "Fields": f.Fields()})
		return
	}
	p, ok := s.oauth(w, r)
	if !ok {
		return
	}
	person := personOf(r)
	state, verifier := random(24), random(48)
	sealed, err := s.Box.Seal([]byte(verifier), "sign-in/"+state)
	if err == nil {
		err = s.Store.StartSignIn(r.Context(), store.SignIn{State: state, Person: person.Name, Provider: p.Name(), Sealed: sealed})
	}
	if err != nil {
		s.Log.Error("sign-in", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The sign-in could not be started.")
		return
	}
	sum := sha256.Sum256([]byte(verifier))
	http.Redirect(w, r, p.AuthURL(s.redirectURL(p.Name()), state, base64.RawURLEncoding.EncodeToString(sum[:])), http.StatusFound)
}

// callback finishes a sign-in the same person started, and stores the connection.
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	p, ok := s.oauth(w, r)
	if !ok {
		return
	}
	person := personOf(r)
	q := r.URL.Query()
	in, err := s.Store.TakeSignIn(r.Context(), q.Get("state"))
	if err != nil || in.Person != person.Name || in.Provider != p.Name() {
		s.fail(w, r, http.StatusBadRequest, "This sign-in is unknown or too old. Start it again.")
		return
	}
	if q.Get("error") != "" {
		s.fail(w, r, http.StatusBadRequest, p.Display()+" did not sign you in ("+q.Get("error")+").")
		return
	}
	verifier, err := s.Box.Open(in.Sealed, "sign-in/"+in.State)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "This sign-in cannot be read. Start it again.")
		return
	}
	token, err := p.Exchange(r.Context(), s.redirectURL(p.Name()), q.Get("code"), string(verifier))
	if err != nil {
		s.Log.Warn("sign-in exchange", "person", person.Name, "provider", p.Name(), "error", err)
		s.fail(w, r, http.StatusBadGateway, p.Display()+" did not accept the sign-in. Start it again.")
		return
	}
	conn := &provider.Conn{Token: token}
	account, err := p.Account(r.Context(), conn)
	if err != nil {
		s.Log.Warn("account", "person", person.Name, "provider", p.Name(), "error", err)
		s.fail(w, r, http.StatusBadGateway, p.Display()+" signed you in, but your account could not be read: "+err.Error())
		return
	}
	if err := s.Engine.SaveToken(r.Context(), person.Name, p.Name(), account, conn.Token); err != nil {
		s.Log.Error("save connection", "error", err)
		s.fail(w, r, http.StatusInternalServerError, "The connection could not be saved.")
		return
	}
	s.Log.Info("connected", "person", person.Name, "provider", p.Name())
	s.back(w, r, "/", "connected")
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	person := personOf(r)
	name := r.PathValue("provider")
	if _, ok := s.Providers[name]; !ok {
		s.fail(w, r, http.StatusNotFound, "No such provider.")
		return
	}
	if err := s.Store.DeleteConnection(r.Context(), person.Name, name); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The connection could not be removed.")
		return
	}
	s.Log.Info("disconnected", "person", person.Name, "provider", name)
	s.back(w, r, "/", "removed")
}

// tracks shows a list's songs as the provider has them, with each one's state in spool.
func (s *Server) tracks(w http.ResponseWriter, r *http.Request, title string, fetch func(provider.Provider, *provider.Conn) ([]provider.Track, error)) {
	person := personOf(r)
	name := r.PathValue("provider")
	p, ok := s.Providers[name]
	if !ok {
		s.fail(w, r, http.StatusNotFound, "No such provider.")
		return
	}
	conn, err := s.conn(r.Context(), person.Name, name)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "You are not connected to "+p.Display()+".")
		return
	}
	list, err := fetch(p, conn)
	if err != nil {
		s.signInLost(r.Context(), person.Name, name, err)
		s.fail(w, r, http.StatusBadGateway, "The songs could not be read: "+err.Error())
		return
	}
	ids := make([]string, 0, len(list))
	available := 0
	for _, t := range list {
		ids = append(ids, t.ID)
		if t.Unavailable == "" {
			available++
		}
	}
	states, err := s.Store.StatesOf(r.Context(), name, ids)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The songs' states could not be read.")
		return
	}
	cover := ""
	for _, t := range list {
		if t.CoverURL != "" {
			cover = t.CoverURL
			break
		}
	}
	s.page(w, r, http.StatusOK, "tracks.html", title, "library", map[string]any{
		"Provider": p.Display(), "Heading": title, "Tracks": list, "States": states, "Available": available, "Cover": cover,
	})
}

func (s *Server) playlist(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	title := "Playlist"
	if picks, err := s.Store.Picks(r.Context(), personOf(r).Name); err == nil {
		for _, pk := range picks {
			if pk.Provider == r.PathValue("provider") && pk.List == id {
				title = pk.Name
			}
		}
	}
	s.tracks(w, r, title, func(p provider.Provider, c *provider.Conn) ([]provider.Track, error) {
		return p.Items(r.Context(), c, id)
	})
}

func (s *Server) favourites(w http.ResponseWriter, r *http.Request) {
	title := "Favourites"
	if p, ok := s.Providers[r.PathValue("provider")]; ok {
		title = p.Display() + " favourites"
	}
	s.tracks(w, r, title, func(p provider.Provider, c *provider.Conn) ([]provider.Track, error) {
		return p.Favourites(r.Context(), c)
	})
}
