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
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/engine"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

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
}).ParseFS(templateFiles, "templates/*.html"))

// Server is the web UI.
type Server struct {
	Config    *config.Config
	Store     *store.Store
	Box       *secret.Box
	Providers map[string]provider.Provider
	Engine    *engine.Engine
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
	mux.HandleFunc("POST /files/{id}/delete", s.deleteUpload)
	mux.HandleFunc("GET /connect/{provider}/callback", s.callback)
	mux.HandleFunc("POST /connect/{provider}/remove", s.remove)
	mux.HandleFunc("GET /playlists/{provider}/{id}", s.playlist)
	mux.HandleFunc("GET /favourites/{provider}", s.favourites)
	mux.HandleFunc("POST /picks/{provider}", s.setPicks)
	mux.HandleFunc("POST /sync", s.syncNow)
	mux.HandleFunc("GET /queue", s.queue)
	mux.HandleFunc("POST /songs/{id}/{action}", s.songAction)
	outer := http.NewServeMux()
	outer.HandleFunc("GET /healthz", s.healthz)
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
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' https:; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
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

func (s *Server) render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := templates.ExecuteTemplate(w, name, data); err != nil {
		s.Log.Error("render", "template", name, "error", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	w.WriteHeader(status)
	s.render(w, "error.html", map[string]any{"Person": personOf(r).Name, "Message": message})
}

func (s *Server) conn(ctx context.Context, person, name string) (*provider.Conn, error) {
	return s.Engine.OpenConn(ctx, person, name)
}

func (s *Server) signInLost(ctx context.Context, person, name string, err error) {
	s.Engine.SignInLost(ctx, person, name, err)
}

type providerView struct {
	Name, Display string
	Builtin       bool // files: no connecting
	Uploads       []store.Upload
	Connected     bool
	NeedsSignIn   bool
	Account       string
	Playlists     []provider.Playlist
	// Picked holds the person's picks by list; nil for a list not picked (a template's index of
	// a missing key gives nil, so "if" is false: a struct value would count as true).
	Picked map[string]*store.Pick
	Error  string
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	person := personOf(r)
	names := make([]string, 0, len(s.Providers))
	for name := range s.Providers {
		names = append(names, name)
	}
	sort.Strings(names)
	picks, err := s.Store.Picks(r.Context(), person.Name)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The picks could not be read.")
		return
	}
	counts, _ := s.Store.Counts(r.Context(), person.Name)
	views := make([]providerView, 0, len(names))
	for _, name := range names {
		p := s.Providers[name]
		v := providerView{Name: name, Display: p.Display(), Picked: map[string]*store.Pick{}}
		for i := range picks {
			if picks[i].Provider == name {
				v.Picked[picks[i].List] = &picks[i]
			}
		}
		_, v.Builtin = p.(provider.Builtin)
		conn, c, err := s.Engine.Conn(r.Context(), person.Name, name)
		if v.Builtin {
			uploads, uerr := s.Store.Uploads(r.Context(), person.Name, false)
			if uerr != nil {
				s.fail(w, r, http.StatusInternalServerError, "The uploads could not be read.")
				return
			}
			conn, c, err, v.Uploads = &provider.Conn{Person: person.Name}, store.Connection{Status: store.StatusOK}, nil, uploads
		}
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			v.Error = "the stored sign-in cannot be read; connect again"
		default:
			v.Connected, v.Account, v.NeedsSignIn = true, c.Account, c.Status == store.StatusNeedsSignIn
			if !v.NeedsSignIn {
				v.Playlists, err = p.Playlists(r.Context(), conn)
				if err != nil {
					s.signInLost(r.Context(), person.Name, name, err)
					v.NeedsSignIn = errors.Is(err, provider.ErrSignIn)
					v.Error = "the playlists could not be read: " + err.Error()
					s.Log.Warn("playlists", "person", person.Name, "provider", name, "error", err)
				}
			}
		}
		views = append(views, v)
	}
	s.render(w, "home.html", map[string]any{"Person": person.Name, "Providers": views, "Counts": counts,
		"Favourites": store.Favourites, "LastSync": s.Engine.LastSync(person.Name), "ProxyUp": s.Engine.ProxyUp.Load()})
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
		s.render(w, "connect.html", map[string]any{"Person": personOf(r).Name, "Provider": f.Name(), "Display": f.Display(), "Fields": f.Fields()})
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
	http.Redirect(w, r, s.Config.PublicURL+"/", http.StatusSeeOther)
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
	http.Redirect(w, r, s.Config.PublicURL+"/", http.StatusSeeOther)
}

// tracks shows a list of songs read by fetch from the person's connection.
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
	available := 0
	for _, t := range list {
		if t.Unavailable == "" {
			available++
		}
	}
	s.render(w, "tracks.html", map[string]any{
		"Person": person.Name, "Provider": p.Display(), "Title": title, "Tracks": list, "Available": available,
	})
}

func (s *Server) playlist(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.tracks(w, r, "Playlist", func(p provider.Provider, c *provider.Conn) ([]provider.Track, error) {
		return p.Items(r.Context(), c, id)
	})
}

func (s *Server) favourites(w http.ResponseWriter, r *http.Request) {
	s.tracks(w, r, "Favourites", func(p provider.Provider, c *provider.Conn) ([]provider.Track, error) {
		return p.Favourites(r.Context(), c)
	})
}
