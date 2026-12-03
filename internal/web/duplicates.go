// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"net/http"
	"strconv"
)

// duplicates lists the albums Navidrome shows apart that are one album, and the groups of songs
// spool filed that are likely the same (an admin's page: a merge changes songs every person's
// lists may share).
func (s *Server) duplicates(w http.ResponseWriter, r *http.Request) {
	if !personOf(r).Admin {
		s.fail(w, r, http.StatusNotFound, "This page is for the admins.")
		return
	}
	albums, err := s.Engine.FindAlbumDuplicates(r.Context())
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The albums could not be read.")
		return
	}
	groups, err := s.Engine.FindDuplicates(r.Context())
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The songs could not be read.")
		return
	}
	wants, err := s.Store.WantCounts(r.Context())
	if err != nil {
		s.fail(w, r, http.StatusInternalServerError, "The lists could not be read.")
		return
	}
	s.page(w, r, http.StatusOK, "duplicates.html", "Duplicates", "duplicates", map[string]any{
		"Albums": albums, "Groups": groups, "Wants": wants,
	})
}

// mergeDuplicates keeps the song ticked and merges the group's others into it.
func (s *Server) mergeDuplicates(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	if !personOf(r).Admin {
		s.fail(w, r, http.StatusNotFound, "This page is for the admins.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	keep, err := strconv.ParseInt(r.PostFormValue("keep"), 10, 64)
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "Choose the song to keep.")
		return
	}
	var drop []int64
	for _, v := range r.PostForm["song"] {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
			return
		}
		if id != keep {
			drop = append(drop, id)
		}
	}
	if err := s.Engine.MergeDuplicates(r.Context(), keep, drop); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The duplicates could not be merged: "+err.Error())
		return
	}
	s.back(w, r, "/duplicates", "merged")
}

// mergeAlbums keeps the album ticked and moves the songs of the group's others into it.
func (s *Server) mergeAlbums(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	if !personOf(r).Admin {
		s.fail(w, r, http.StatusNotFound, "This page is for the admins.")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The form could not be read.")
		return
	}
	keep := r.PostFormValue("keep")
	if keep == "" {
		s.fail(w, r, http.StatusBadRequest, "Choose the album to keep.")
		return
	}
	var drop []string
	for _, k := range r.PostForm["album"] {
		if k != keep {
			drop = append(drop, k)
		}
	}
	if err := s.Engine.MergeAlbums(r.Context(), keep, drop); err != nil {
		s.fail(w, r, http.StatusBadRequest, "The albums could not be merged: "+err.Error())
		return
	}
	s.back(w, r, "/duplicates", "merged")
}
