// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"io"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
)

// connectForm connects a form provider (ListenBrainz, Last.fm, Deezer) with what the person
// entered, once the provider accepted it.
func (s *Server) connectForm(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	person := personOf(r)
	f, ok := s.Providers[r.PathValue("provider")].(provider.Form)
	if !ok {
		s.fail(w, r, http.StatusNotFound, "No such provider.")
		return
	}
	values := map[string]string{}
	for _, field := range f.Fields() {
		values[field.Name] = r.PostFormValue(field.Name)
	}
	token, err := f.Connect(r.Context(), values)
	var input *provider.ErrInput
	if errors.As(err, &input) {
		s.page(w, r, http.StatusBadRequest, "connect.html", "Connect "+f.Display(), "library",
			map[string]any{"Provider": f.Name(), "Display": f.Display(), "Fields": f.Fields(), "Error": input.Message})
		return
	}
	if err != nil {
		s.Log.Warn("connect", "person", person.Name, "provider", f.Name(), "error", err)
		s.fail(w, r, http.StatusBadGateway, f.Display()+" could not be asked: "+err.Error())
		return
	}
	account, err := f.Account(r.Context(), &provider.Conn{Person: person.Name, Token: token})
	if err != nil {
		account = token.User
	}
	if err := s.Engine.SaveToken(r.Context(), person.Name, f.Name(), account, token); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The connection could not be saved.")
		return
	}
	s.Log.Info("connected", "person", person.Name, "provider", f.Name())
	s.back(w, r, "/", "connected")
}

// upload takes a playlist file (Exportify CSV, JSPF, XSPF, M3U), keeps it as the person's and
// picks it.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	if !s.agreed(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, files.MaxSize+1<<20)
	file, header, err := r.FormFile("file")
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Choose a playlist file (at most 8 MB).")
		return
	}
	defer func() { _ = file.Close() }()
	s.keepFile(w, r, header.Filename, file, "uploaded")
}

// keepFile reads a playlist file (its name tells the format), keeps it as the person's, named by
// the form's name, else its own title, else the file's name, and picks it.
func (s *Server) keepFile(w http.ResponseWriter, r *http.Request, filename string, file io.Reader, how string) {
	person := personOf(r)
	title, tracks, err := files.Parse(filename, file)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "The file could not be read: "+err.Error())
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		name = title
	}
	if name == "" {
		name = strings.TrimSuffix(path.Base(filename), path.Ext(filename))
	}
	if len(name) > 200 {
		name = name[:200]
	}
	favourites := r.PostFormValue("favourites") != ""
	id, err := s.Store.SaveUpload(r.Context(), store.Upload{Person: person.Name, Name: name, Favourites: favourites, Tracks: tracks})
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The file could not be saved.")
		return
	}
	list, listName := strconv.FormatInt(id, 10), name
	if favourites {
		list, listName = store.Favourites, "Favourites"
	}
	if err := s.Store.AddPick(r.Context(), person.Name, "files", list, listName); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The file could not be picked.")
		return
	}
	s.Log.Info(how, "person", person.Name, "songs", len(tracks))
	s.Engine.RequestSync(person.Name)
	s.back(w, r, "/", "uploaded")
}

func (s *Server) deleteUpload(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	person := personOf(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusNotFound, "No such file.")
		return
	}
	if err := s.Store.DeleteUpload(r.Context(), person.Name, id); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The file could not be removed.")
		return
	}
	if err := s.Store.RemovePick(r.Context(), person.Name, "files", strconv.FormatInt(id, 10)); err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The file's pick could not be removed.")
		return
	}
	// The last favourites file gone, the files' favourites go with it.
	ups, err := s.Store.Uploads(r.Context(), person.Name, false)
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "Your uploads could not be read.")
		return
	}
	if !slices.ContainsFunc(ups, func(u store.Upload) bool { return u.Favourites }) {
		if err := s.Store.RemovePick(r.Context(), person.Name, "files", store.Favourites); err != nil {
			s.fail(w, r, http.StatusInternalServerError, "The favourites' pick could not be removed.")
			return
		}
	}
	s.Engine.RequestSync(person.Name)
	s.back(w, r, "/", "upload-off")
}
