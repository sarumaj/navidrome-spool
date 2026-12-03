// SPDX-License-Identifier: GPL-3.0-or-later

// Package nextcloud reads one folder of a Nextcloud account over WebDAV: its subfolders and
// files, and a file's contents. Every path is relative to that folder and checked, so no
// request leaves it.
package nextcloud

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
)

// ErrNotFound is a folder or file that is not there.
var ErrNotFound = errors.New("nextcloud: not found")

// Entry is a folder or file directly inside a listed folder; Path is relative to the root.
type Entry struct {
	Name   string
	Path   string
	Folder bool
	Size   int64
}

// Client reads Folder of User's files on the server at URL.
type Client struct {
	base     *url.URL
	user     string
	password string
	root     string
	http     *http.Client
}

// New returns a client of folder in user's files at serverURL (http(s)://host[/path]).
func New(serverURL, user, password, folder string, client *http.Client) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(serverURL, "/"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("nextcloud: bad server address %q", serverURL)
	}
	root := strings.Trim(folder, "/")
	if root == "" {
		return nil, errors.New("nextcloud: no folder")
	}
	if client == nil {
		client = http.DefaultClient
	}
	return &Client{base: u, user: user, password: password, root: root, http: client}, nil
}

// Clean checks a path relative to the root and returns it normalized ("" for the root): no
// "..", no ".", no empty parts besides the ends.
func Clean(rel string) (string, error) {
	rel = strings.Trim(strings.ReplaceAll(rel, "\\", "/"), "/")
	if rel == "" {
		return "", nil
	}
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("nextcloud: bad path %q", rel)
		}
	}
	return rel, nil
}

// davPath is the escaped URL path of rel below the root, its folder with a trailing slash.
func (c *Client) davPath(rel string, folder bool) string {
	parts := []string{"remote.php", "dav", "files", c.user}
	parts = append(parts, strings.Split(c.root, "/")...)
	if rel != "" {
		parts = append(parts, strings.Split(rel, "/")...)
	}
	escaped := make([]string, len(parts))
	for i, p := range parts {
		escaped[i] = url.PathEscape(p)
	}
	out := strings.TrimRight(c.base.EscapedPath(), "/") + "/" + strings.Join(escaped, "/")
	if folder {
		out += "/"
	}
	return out
}

func (c *Client) request(ctx context.Context, method, rel string, folder bool, body io.Reader) (*http.Response, error) {
	u := *c.base
	u.RawPath = c.davPath(rel, folder)
	p, err := url.PathUnescape(u.RawPath)
	if err != nil {
		return nil, err
	}
	u.Path = p
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(c.user, c.password)
	if method == "PROPFIND" {
		req.Header.Set("Depth", "1")
		req.Header.Set("Content-Type", "application/xml")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("nextcloud: %s: %w", method, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, ErrNotFound
	}
	if resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("nextcloud: %s: HTTP %d", method, resp.StatusCode)
	}
	return resp, nil
}

const propfind = `<?xml version="1.0"?><d:propfind xmlns:d="DAV:"><d:prop>` +
	`<d:resourcetype/><d:getcontentlength/></d:prop></d:propfind>`

type multistatus struct {
	Responses []struct {
		Href string `xml:"href"`
		Prop struct {
			Collection *struct{} `xml:"resourcetype>collection"`
			Length     string    `xml:"getcontentlength"`
		} `xml:"propstat>prop"`
	} `xml:"response"`
}

// List returns the folders and files directly inside rel: folders first, then by name.
func (c *Client) List(ctx context.Context, rel string) ([]Entry, error) {
	rel, err := Clean(rel)
	if err != nil {
		return nil, err
	}
	resp, err := c.request(ctx, "PROPFIND", rel, true, strings.NewReader(propfind))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var ms multistatus
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&ms); err != nil {
		return nil, fmt.Errorf("nextcloud: bad PROPFIND answer: %w", err)
	}
	listed, err := url.PathUnescape(c.davPath(rel, true))
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, r := range ms.Responses {
		href, err := url.PathUnescape(r.Href)
		if err != nil {
			continue
		}
		if u, err := url.Parse(href); err == nil && u.Host != "" {
			href = u.Path
		}
		name := strings.TrimPrefix(strings.TrimRight(href, "/"), strings.TrimRight(listed, "/"))
		name = strings.Trim(name, "/")
		if name == "" || strings.Contains(name, "/") {
			continue // the folder itself, or not directly inside it
		}
		size, _ := strconv.ParseInt(r.Prop.Length, 10, 64)
		out = append(out, Entry{Name: name, Path: path.Join(rel, name), Folder: r.Prop.Collection != nil, Size: size})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Folder != out[j].Folder {
			return out[i].Folder
		}
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, nil
}

// Open returns a file's contents, at most limit bytes (more is an error at the end).
func (c *Client) Open(ctx context.Context, rel string, limit int64) (io.ReadCloser, error) {
	rel, err := Clean(rel)
	if err != nil || rel == "" {
		return nil, fmt.Errorf("nextcloud: bad file %q", rel)
	}
	resp, err := c.request(ctx, http.MethodGet, rel, false, nil)
	if err != nil {
		return nil, err
	}
	if resp.ContentLength > limit {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("nextcloud: %s is larger than %d bytes", path.Base(rel), limit)
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(resp.Body, limit+1), resp.Body}, nil
}
