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
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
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
}

// Auth says who is signed in: the person a trusted reverse proxy names in a header.
type Auth struct {
	Header string `yaml:"header"`
	// TrustedProxies are addresses or networks (CIDR), or "unix" for the Unix socket, whose
	// requests may name the person. There is no default.
	TrustedProxies []string `yaml:"trusted_proxies"`
}

// Providers holds the streaming providers' settings; a provider without settings is off.
type Providers struct {
	Spotify *Spotify `yaml:"spotify"`
}

// Spotify is the operator's own Spotify app (PKCE, so no secret).
type Spotify struct {
	ClientID string `yaml:"client_id"`
}

// Navidrome is the server the playlists and stars go to.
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

// PersonNavidrome is the person's Navidrome account; its password comes from the environment.
type PersonNavidrome struct {
	User string `yaml:"user"`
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
	return c, c.check()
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
