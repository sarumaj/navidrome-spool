// SPDX-License-Identifier: GPL-3.0-or-later

// Package config reads navidrome-spool's YAML configuration, fills in its defaults and checks
// it. Unknown keys are refused, so that a misspelt or not yet supported setting is noticed at
// start instead of being ignored.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v4"
)

// Config is the whole configuration file.
type Config struct {
	// PublicURL is the address people open; the OAuth redirect addresses are built from it,
	// never from a request's headers.
	PublicURL string `yaml:"public_url"`
	// Listen is host:port, or unix:/path for a Unix socket.
	Listen    string    `yaml:"listen"`
	DataDir   string    `yaml:"data_dir"`
	Auth      Auth      `yaml:"auth"`
	Providers Providers `yaml:"providers"`
	Navidrome Navidrome `yaml:"navidrome"`
	People    []Person  `yaml:"people"`
	Proxy     Proxy     `yaml:"proxy"`
	// Sources are where songs are searched, in order: youtube_music, youtube, jiosaavn.
	Sources     []string    `yaml:"sources"`
	Match       Match       `yaml:"match"`
	Audio       Audio       `yaml:"audio"`
	Queue       Queue       `yaml:"queue"`
	Sync        Sync        `yaml:"sync"`
	Library     Library     `yaml:"library"`
	Lyrics      Lyrics      `yaml:"lyrics"`
	MusicBrainz MusicBrainz `yaml:"musicbrainz"`
	YtDlp       YtDlp       `yaml:"ytdlp"`
	Metrics     Metrics     `yaml:"metrics"`
	ReplayGain  ReplayGain  `yaml:"replaygain"`
}

// ReplayGain measures each song's loudness with ffmpeg (FFmpeg is its path) and tags its track
// gain. Off by default: a minute of CPU per album on a small host, for what players can do.
type ReplayGain struct {
	Enabled bool   `yaml:"enabled"`
	FFmpeg  string `yaml:"ffmpeg"`
}

// Metrics is where Prometheus's /metrics is served (host:port); empty: nowhere.
type Metrics struct {
	Listen string `yaml:"listen"`
}

// Match is when a candidate is taken without asking.
type Match struct {
	Auto float64 `yaml:"auto"`
}

// Audio is the format of the files: Ogg Opus at Bitrate kbit/s (160, 192, 256).
type Audio struct {
	Bitrate int `yaml:"bitrate"`
}

// Queue paces the downloads: a pause after each, a longer one after Chunk of them.
type Queue struct {
	Pause       Duration `yaml:"pause"`
	Chunk       int      `yaml:"chunk"`
	ChunkPause  Duration `yaml:"chunk_pause"`
	MaxAttempts int      `yaml:"max_attempts"`
}

// Sync is how often each person's lists are read.
type Sync struct {
	Interval Duration `yaml:"interval"`
}

// Library: Shared files a song once, in the first wanter's library (everyone must see every
// library in Navidrome); false gives each person their own copy (a hard link where the
// libraries share a file system), for people who see only their own library.
type Library struct {
	Shared *bool `yaml:"shared"`
}

// Lyrics turns LRCLIB's lyrics on or off.
type Lyrics struct {
	Enabled *bool `yaml:"enabled"`
}

// MusicBrainz asks for a contact in the User-Agent of every client.
type MusicBrainz struct {
	Contact string `yaml:"contact"`
}

// YtDlp is the yt-dlp to run and its JavaScript runtime (deno, node).
type YtDlp struct {
	Path      string `yaml:"path"`
	JSRuntime string `yaml:"js_runtime"`
}

// Duration is a time.Duration written as "10s", "6h".
type Duration time.Duration

// UnmarshalYAML reads a Go duration.
func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	var s string
	if err := node.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Shared says whether songs are filed once for everyone.
func (c *Config) Shared() bool { return c.Library.Shared == nil || *c.Library.Shared }

// LyricsOn says whether lyrics are fetched.
func (c *Config) LyricsOn() bool { return c.Lyrics.Enabled == nil || *c.Lyrics.Enabled }

// Auth says who is signed in: the person a trusted reverse proxy names in a header.
type Auth struct {
	Header string `yaml:"header"`
	// TrustedProxies are addresses or networks (CIDR), or "unix" for the Unix socket, whose
	// requests may name the person. There is no default.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// Providers holds the streaming providers' settings; a provider without settings is off, but
// files (playlists people upload), which every person has.
type Providers struct {
	Spotify      *Spotify `yaml:"spotify"`
	Tidal        *Tidal   `yaml:"tidal"`
	ListenBrainz *Empty   `yaml:"listenbrainz"`
	LastFM       *LastFM  `yaml:"lastfm"`
	Deezer       *Empty   `yaml:"deezer"`
	Files        *Files   `yaml:"files"`
}

// Files are the playlist files people upload; Watch is a folder read at every sync, a folder
// per person inside (<watch>/<name>/), where an admin may put their files; Nextcloud is a
// Nextcloud folder people pick files from, besides their device.
type Files struct {
	Watch     string     `yaml:"watch"`
	Nextcloud *Nextcloud `yaml:"nextcloud"`
}

// Nextcloud is a folder of a Nextcloud account (URL is the server, http(s)://host[/path]; User
// the account; Folder the folder in its files, e.g. one shared with the people), which the
// upload page lists: its playlist files and folders. The account's password (an app password)
// is read from PasswordFile, else from SPOOL_NEXTCLOUD_PASSWORD.
type Nextcloud struct {
	URL          string `yaml:"url"`
	User         string `yaml:"user"`
	Folder       string `yaml:"folder"`
	PasswordFile string `yaml:"password_file"`
}

// Password is the Nextcloud account's.
func (n *Nextcloud) Password() (string, error) {
	return Secret(n.PasswordFile, "SPOOL_NEXTCLOUD_PASSWORD")
}

// Empty is a provider that needs no settings: present ({}) turns it on.
type Empty struct{}

// Tidal is the operator's own TIDAL app (developer.tidal.com): PKCE; a client secret only if the
// app has one (ClientSecretFile).
type Tidal struct {
	ClientID         string `yaml:"client_id"`
	ClientSecretFile string `yaml:"client_secret_file"`
}

// LastFM is the operator's Last.fm API account: its key, from a file or SPOOL_LASTFM_API_KEY.
type LastFM struct {
	APIKeyFile string `yaml:"api_key_file"`
}

// Secret reads a secret from a file (trailing newline cut), else from the environment variable.
func Secret(file, env string) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file) //nolint:gosec // the operator names the file
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	return os.Getenv(env), nil
}

// Spotify is the operator's own Spotify app (PKCE, so no secret).
type Spotify struct {
	ClientID string `yaml:"client_id"`
}

// Navidrome is the server the playlists and stars go to: URL is http(s)://host[:port] or
// unix:/path of its socket.
type Navidrome struct {
	URL string `yaml:"url"`
}

// Person is someone who may use the service.
type Person struct {
	Name      string          `yaml:"name"`
	Navidrome PersonNavidrome `yaml:"navidrome"`
	Library   string          `yaml:"library"`
	Admin     bool            `yaml:"admin"`
}

// PersonNavidrome is the person's Navidrome account. Its password is read from PasswordFile,
// else from the environment: SPOOL_NAVIDROME_PASSWORD_<NAME> (the name upper-case, other
// characters than letters and digits as "_").
type PersonNavidrome struct {
	User         string `yaml:"user"`
	PasswordFile string `yaml:"password_file"`
}

// NavidromePassword reads the person's Navidrome password.
func (p Person) NavidromePassword() (string, error) {
	if p.Navidrome.PasswordFile != "" {
		b, err := os.ReadFile(p.Navidrome.PasswordFile)
		if err != nil {
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
	name := "SPOOL_NAVIDROME_PASSWORD_" + strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return unicode.ToUpper(r)
		}
		return '_'
	}, p.Name)
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("no Navidrome password for %s: set %s or navidrome.password_file", p.Name, name)
}

// Proxy names the HTTP proxy for each kind of outside traffic: "" is Default, "direct" none.
type Proxy struct {
	Default   string      `yaml:"default"`
	Providers ProxyByName `yaml:"providers"`
	Sources   string      `yaml:"sources"`
	Metadata  string      `yaml:"metadata"`
}

// ProxyByName is one proxy for every provider (a string in YAML) or one per provider (a map).
type ProxyByName struct {
	All    string
	ByName map[string]string
}

// UnmarshalYAML takes a string or a map of provider names to proxies.
func (p *ProxyByName) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		return node.Decode(&p.All)
	}
	return node.Decode(&p.ByName)
}

// Direct is the proxy setting for no proxy.
const Direct = "direct"

// ForProvider returns the proxy URL for a provider ("" for none).
func (p Proxy) ForProvider(name string) string {
	choice := p.Providers.All
	if c, ok := p.Providers.ByName[name]; ok {
		choice = c
	}
	return p.resolve(choice)
}

// ForSources returns the proxy URL for yt-dlp and the sources' searches.
func (p Proxy) ForSources() string { return p.resolve(p.Sources) }

// ForMetadata returns the proxy URL for MusicBrainz, the Cover Art Archive, LRCLIB and images.
func (p Proxy) ForMetadata() string { return p.resolve(p.Metadata) }

func (p Proxy) resolve(choice string) string {
	switch choice {
	case Direct:
		return ""
	case "":
		return p.Default
	default:
		return choice
	}
}

var personName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Load reads and checks the file at path.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Parse reads and checks a configuration.
func Parse(data []byte) (*Config, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	c := &Config{}
	if err := decoder.Decode(c); err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if c.DataDir == "" {
		c.DataDir = "/var/lib/navidrome-spool"
	}
	if len(c.Sources) == 0 {
		c.Sources = []string{"youtube_music", "youtube"}
	}
	if c.Match.Auto == 0 {
		c.Match.Auto = 68
	}
	if c.Audio.Bitrate == 0 {
		c.Audio.Bitrate = 192
	}
	if c.Queue.Pause == 0 {
		c.Queue.Pause = Duration(10 * time.Second)
	}
	if c.Queue.Chunk == 0 {
		c.Queue.Chunk = 3
	}
	if c.Queue.ChunkPause == 0 {
		c.Queue.ChunkPause = Duration(2 * time.Minute)
	}
	if c.Queue.MaxAttempts == 0 {
		c.Queue.MaxAttempts = 5
	}
	if c.Sync.Interval == 0 {
		c.Sync.Interval = Duration(6 * time.Hour)
	}
	if c.YtDlp.Path == "" {
		c.YtDlp.Path = "yt-dlp"
	}
	if c.ReplayGain.FFmpeg == "" {
		c.ReplayGain.FFmpeg = "ffmpeg"
	}
	return c, c.check()
}

// nextcloud is the Nextcloud folder of the uploads, or nil.
func (c *Config) nextcloud() *Nextcloud {
	if c.Providers.Files == nil {
		return nil
	}
	return c.Providers.Files.Nextcloud
}

func (c *Config) check() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if u, err := url.Parse(c.PublicURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		add("public_url must be an http(s) address")
	} else {
		c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	}
	if c.Auth.Header == "" {
		add("auth.header is required (the header a trusted reverse proxy names the person in)")
	}
	if len(c.Auth.TrustedProxies) == 0 {
		add("auth.trusted_proxies is required: no request is trusted by default")
	}
	for _, t := range c.Auth.TrustedProxies {
		if _, err := ParseTrusted(t); err != nil {
			add("auth.trusted_proxies: %v", err)
		}
	}
	if c.Providers.Spotify != nil && c.Providers.Spotify.ClientID == "" {
		add("providers.spotify.client_id is required")
	}
	if c.Providers.Tidal != nil && c.Providers.Tidal.ClientID == "" {
		add("providers.tidal.client_id is required")
	}
	seen := map[string]bool{}
	for i, p := range c.People {
		if !personName.MatchString(p.Name) {
			add("people[%d].name %q: lowercase letters, digits, '.', '_', '-'", i, p.Name)
		}
		if seen[p.Name] {
			add("people: %q twice", p.Name)
		}
		seen[p.Name] = true
		if p.Navidrome.User == "" {
			c.People[i].Navidrome.User = p.Name
		}
	}
	if len(c.People) == 0 {
		add("people: nobody is configured")
	}
	for i, p := range c.People {
		if p.Library == "" || !filepath.IsAbs(p.Library) {
			add("people[%d].library must be an absolute folder", i)
		}
	}
	if path, ok := strings.CutPrefix(c.Navidrome.URL, "unix:"); ok {
		if !filepath.IsAbs(path) {
			add("navidrome.url: unix: needs the socket's absolute path")
		}
	} else if u, err := url.Parse(c.Navidrome.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		add("navidrome.url must be an http(s) address or unix:/path of its socket")
	}
	for _, src := range c.Sources {
		if src != "youtube_music" && src != "youtube" && src != "jiosaavn" {
			add("sources: %q is not one of youtube_music, youtube, jiosaavn", src)
		}
	}
	switch c.Audio.Bitrate {
	case 160, 192, 256:
	default:
		add("audio.bitrate must be 160, 192 or 256")
	}
	if nc := c.nextcloud(); nc != nil {
		if u, err := url.Parse(nc.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("providers.files.nextcloud.url must be an http(s) address")
		}
		if nc.User == "" || strings.Trim(nc.Folder, "/") == "" {
			add("providers.files.nextcloud needs user and folder")
		}
	}
	if c.Providers.Files != nil && c.Providers.Files.Watch != "" && !filepath.IsAbs(c.Providers.Files.Watch) {
		add("providers.files.watch must be an absolute folder")
	}
	if c.Match.Auto < 1 || c.Match.Auto > 100 {
		add("match.auto must be between 1 and 100")
	}
	if c.Sync.Interval < Duration(10*time.Minute) {
		add("sync.interval must be at least 10m")
	}
	switch c.YtDlp.JSRuntime {
	case "", "deno", "node", "bun", "quickjs":
	default:
		add("ytdlp.js_runtime must be deno, node, bun or quickjs")
	}
	for name, value := range map[string]string{"default": c.Proxy.Default, "sources": c.Proxy.Sources, "metadata": c.Proxy.Metadata, "providers": c.Proxy.Providers.All} {
		if err := checkProxy(value); err != nil {
			add("proxy.%s: %v", name, err)
		}
	}
	for name, value := range c.Proxy.Providers.ByName {
		if err := checkProxy(value); err != nil {
			add("proxy.providers.%s: %v", name, err)
		}
	}
	if len(problems) > 0 {
		return errors.New("configuration: " + strings.Join(problems, "; "))
	}
	return nil
}

func checkProxy(value string) error {
	if value == "" || value == Direct {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is not an http(s) proxy address", value)
	}
	return nil
}

// Person returns the configured person of that name.
func (c *Config) Person(name string) (Person, bool) {
	for _, p := range c.People {
		if p.Name == name {
			return p, true
		}
	}
	return Person{}, false
}

// Trusted is one entry of auth.trusted_proxies.
type Trusted struct {
	Unix bool
	Net  *net.IPNet
}

// ParseTrusted reads "unix", an address or a network.
func ParseTrusted(s string) (Trusted, error) {
	if s == "unix" {
		return Trusted{Unix: true}, nil
	}
	if !strings.Contains(s, "/") {
		ip := net.ParseIP(s)
		if ip == nil {
			return Trusted{}, fmt.Errorf("%q is neither unix, an address nor a network", s)
		}
		bits := 8 * len(ip.To16())
		if ip.To4() != nil {
			ip, bits = ip.To4(), 32
		}
		return Trusted{Net: &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}}, nil
	}
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		return Trusted{}, fmt.Errorf("%q is neither unix, an address nor a network", s)
	}
	return Trusted{Net: n}, nil
}
