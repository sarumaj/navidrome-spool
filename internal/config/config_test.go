// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"strings"
	"testing"
)

const valid = `
public_url: https://spool.example.org/
auth:
  header: Remote-User
  trusted_proxies: [unix, 192.0.2.1, 198.51.100.0/24]
providers:
  spotify: { client_id: abc }
navidrome: { url: http://navidrome:4533 }
people:
  - name: anna
    admin: true
    library: /music/anna
  - name: ben
    navidrome: { user: benjamin }
    library: /music/ben
proxy:
  default: http://192.0.2.10:3128
  providers: { spotify: direct }
`

func TestParse(t *testing.T) {
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.PublicURL != "https://spool.example.org" || c.Listen != "127.0.0.1:8080" {
		t.Errorf("defaults: %q %q", c.PublicURL, c.Listen)
	}
	if p, ok := c.Person("anna"); !ok || p.Navidrome.User != "anna" || !p.Admin {
		t.Errorf("anna: %+v", p)
	}
	if p, _ := c.Person("ben"); p.Navidrome.User != "benjamin" {
		t.Errorf("ben: %+v", p)
	}
	if got := c.Proxy.ForProvider("spotify"); got != "" {
		t.Errorf("spotify proxy %q, want direct", got)
	}
	if got := c.Proxy.ForProvider("tidal"); got != "http://192.0.2.10:3128" {
		t.Errorf("tidal proxy %q, want the default", got)
	}
}

func TestProxyForAllProviders(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(valid, "providers: { spotify: direct }", "providers: http://192.0.2.20:8080", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Proxy.ForProvider("spotify"); got != "http://192.0.2.20:8080" {
		t.Errorf("proxy %q", got)
	}
}

func TestRefused(t *testing.T) {
	for name, change := range map[string][2]string{
		"unknown key":              {"auth:", "covers: {}\nauth:"},
		"no trust":                 {"trusted_proxies: [unix, 192.0.2.1, 198.51.100.0/24]", "trusted_proxies: []"},
		"bad trust":                {"192.0.2.1,", "somewhere,"},
		"no header":                {"header: Remote-User", "header: \"\""},
		"bad person":               {"name: anna", "name: Anna Example"},
		"twice":                    {"name: ben", "name: anna"},
		"bad proxy":                {"default: http://192.0.2.10:3128", "default: socks5://192.0.2.10"},
		"no client id":             {"client_id: abc", "client_id: \"\""},
		"bad public url":           {"https://spool.example.org/", "spool.example.org"},
		"no library":               {"library: /music/ben", "library: music/ben"},
		"no navidrome":             {"url: http://navidrome:4533", "url: navidrome"},
		"bad source":               {"auth:", "sources: [soundcloud]\nauth:"},
		"bad bitrate":              {"auth:", "audio: { bitrate: 320 }\nauth:"},
		"short interval":           {"auth:", "sync: { interval: 1m }\nauth:"},
		"nextcloud without folder": {"providers:\n", "providers:\n  files: { nextcloud: { url: https://cloud.example.org, user: spool } }\n"},
		"nextcloud bad url":        {"providers:\n", "providers:\n  files: { nextcloud: { url: cloud.example.org, user: spool, folder: P } }\n"},
	} {
		if _, err := Parse([]byte(strings.Replace(valid, change[0], change[1], 1))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNextcloudFolder(t *testing.T) {
	c, err := Parse([]byte(strings.Replace(valid, "providers:\n",
		"providers:\n  files: { nextcloud: { url: https://cloud.example.org, user: spool, folder: Playlists } }\n", 1)))
	if err != nil {
		t.Fatal(err)
	}
	nc := c.Providers.Files.Nextcloud
	t.Setenv("SPOOL_NEXTCLOUD_PASSWORD", "app-password")
	if pw, err := nc.Password(); err != nil || pw != "app-password" || nc.Folder != "Playlists" {
		t.Fatalf("%+v %q %v", nc, pw, err)
	}
}

func TestParseTrusted(t *testing.T) {
	for in, contains := range map[string]string{"192.0.2.1": "192.0.2.1", "2001:db8::1": "2001:db8::1", "10.0.0.0/8": "10.1.2.3"} {
		tr, err := ParseTrusted(in)
		if err != nil || tr.Net == nil || !tr.Net.Contains(netIP(contains)) {
			t.Errorf("%s: %+v %v", in, tr, err)
		}
	}
	if tr, err := ParseTrusted("unix"); err != nil || !tr.Unix {
		t.Errorf("unix: %+v %v", tr, err)
	}
}

func TestDefaultsAndPassword(t *testing.T) {
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.Match.Auto != 68 || c.Audio.Bitrate != 192 || len(c.Sources) != 2 || !c.Shared() || !c.LyricsOn() {
		t.Errorf("%+v", c)
	}
	p, _ := c.Person("ben")
	t.Setenv("SPOOL_NAVIDROME_PASSWORD_BEN", "secret")
	if pw, err := p.NavidromePassword(); err != nil || pw != "secret" {
		t.Errorf("%q %v", pw, err)
	}
}
