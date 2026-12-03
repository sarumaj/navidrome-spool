// SPDX-License-Identifier: GPL-3.0-or-later

package web

import (
	"errors"
	"net/http"
	"path"
	"strings"

	"git.ciepiela.org/dawid/navidrome-spool/internal/nextcloud"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
)

// playlistFile is whether a file's name is one of the formats an upload takes.
func playlistFile(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".csv", ".jspf", ".json", ".xspf", ".xml", ".m3u", ".m3u8":
		return true
	}
	return false
}

// nextcloudPage lists a folder of the Nextcloud folder: its folders and playlist files, each
// file with a form that takes it as an upload does.
func (s *Server) nextcloudPage(w http.ResponseWriter, r *http.Request) {
	if s.Nextcloud == nil {
		s.fail(w, r, http.StatusNotFound, "No Nextcloud folder is set up.")
		return
	}
	rel, err := nextcloud.Clean(r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, r, http.StatusBadRequest, "No such folder.")
		return
	}
	entries, err := s.Nextcloud.List(r.Context(), rel)
	if errors.Is(err, nextcloud.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "No such folder in Nextcloud.")
		return
	}
	if err != nil {
		s.Log.Warn("nextcloud", "error", err)
		s.fail(w, r, http.StatusBadGateway, "Nextcloud did not answer; try again later.")
		return
	}
	var folders, picks []nextcloud.Entry
	for _, e := range entries {
		switch {
		case e.Folder:
			folders = append(folders, e)
		case playlistFile(e.Name):
			picks = append(picks, e)
		}
	}
	parent := ""
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		parent = rel[:i]
	}
	agreed, _ := s.Store.Agreed(r.Context(), personOf(r).Name)
	s.page(w, r, http.StatusOK, "nextcloud.html", "Pick from Nextcloud", "library", map[string]any{
		"Path": rel, "Parent": parent, "Folders": folders, "Files": picks, "Agreed": agreed})
}

// nextcloudTake keeps a playlist file of the Nextcloud folder as an upload of the person's.
func (s *Server) nextcloudTake(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		s.fail(w, r, http.StatusForbidden, "This form was not sent from this site.")
		return
	}
	if !s.agreed(w, r) {
		return
	}
	if s.Nextcloud == nil {
		s.fail(w, r, http.StatusNotFound, "No Nextcloud folder is set up.")
		return
	}
	rel, err := nextcloud.Clean(r.PostFormValue("path"))
	if err != nil || rel == "" || !playlistFile(rel) {
		s.fail(w, r, http.StatusBadRequest, "Choose a playlist file.")
		return
	}
	file, err := s.Nextcloud.Open(r.Context(), rel, files.MaxSize)
	if errors.Is(err, nextcloud.ErrNotFound) {
		s.fail(w, r, http.StatusNotFound, "That file is no longer in Nextcloud.")
		return
	}
	if err != nil {
		s.Log.Warn("nextcloud", "error", err)
		s.fail(w, r, http.StatusBadGateway, "The file could not be fetched from Nextcloud (at most 8 MB).")
		return
	}
	defer func() { _ = file.Close() }()
	s.keepFile(w, r, path.Base(rel), file, "taken from nextcloud")
}
