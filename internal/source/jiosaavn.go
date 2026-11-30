// SPDX-License-Identifier: GPL-3.0-or-later

package source

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"

	"git.ciepiela.org/dawid/navidrome-spool/internal/match"
)

// JioSaavn searches JioSaavn's catalogue (its web player's autocomplete, as TrackKeep does);
// yt-dlp's JioSaavn extractor downloads what is chosen. Strong where YouTube is weak: Indian
// film music. Its answer has no lengths, so a candidate's duration scores neutral.
type JioSaavn struct {
	HTTP   *http.Client
	APIURL string
}

// NewJioSaavn returns the searcher with JioSaavn's address.
func NewJioSaavn(client *http.Client) *JioSaavn {
	return &JioSaavn{HTTP: client, APIURL: "https://www.jiosaavn.com/api.php"}
}

// Search returns up to n songs for the query.
func (j *JioSaavn) Search(ctx context.Context, query string, n int) ([]match.Candidate, error) {
	q := url.Values{"__call": {"autocomplete.get"}, "_format": {"json"}, "_marker": {"0"}, "cc": {"in"},
		"includeMetaTags": {"1"}, "query": {query}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.APIURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (navidrome-spool)")
	resp, err := j.HTTP.Do(req)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "proxy") {
			return nil, fmt.Errorf("%w: %v", ErrProxy, err)
		}
		return nil, fmt.Errorf("jiosaavn: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("jiosaavn: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Songs struct {
			Data []struct {
				ID       string `json:"id"`
				Title    string `json:"title"`
				Album    string `json:"album"`
				URL      string `json:"url"`
				Type     string `json:"type"`
				MoreInfo struct {
					PrimaryArtists string `json:"primary_artists"`
					Singers        string `json:"singers"`
				} `json:"more_info"`
			} `json:"data"`
		} `json:"songs"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("jiosaavn: %w", err)
	}
	var out []match.Candidate
	for _, s := range body.Songs.Data {
		u, err := url.Parse(s.URL)
		if err != nil || u.Scheme != "https" || !strings.HasSuffix(u.Host, "jiosaavn.com") || s.Type != "song" {
			continue
		}
		var artists []string
		for _, a := range strings.Split(html.UnescapeString(s.MoreInfo.PrimaryArtists+", "+s.MoreInfo.Singers), ",") {
			if a = strings.TrimSpace(a); a != "" {
				artists = append(artists, a)
			}
		}
		out = append(out, match.Candidate{Source: "jiosaavn", ID: "jiosaavn-" + s.ID, URL: s.URL,
			Title: html.UnescapeString(s.Title), Album: html.UnescapeString(s.Album), Artists: artists, Channel: "JioSaavn"})
		if len(out) >= n {
			break
		}
	}
	return out, nil
}
