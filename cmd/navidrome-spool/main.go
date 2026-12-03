// SPDX-License-Identifier: GPL-3.0-or-later

// Command navidrome-spool keeps people's streaming playlists and liked songs as music files in
// Navidrome. Subcommands: serve (the web UI and, later, the sync) and version.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"git.ciepiela.org/dawid/navidrome-spool/internal/config"
	"git.ciepiela.org/dawid/navidrome-spool/internal/engine"
	"git.ciepiela.org/dawid/navidrome-spool/internal/metadata"
	"git.ciepiela.org/dawid/navidrome-spool/internal/navidrome"
	"git.ciepiela.org/dawid/navidrome-spool/internal/nextcloud"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/deezer"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/files"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/lastfm"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/listenbrainz"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/tidal"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
	"git.ciepiela.org/dawid/navidrome-spool/internal/source"
	"git.ciepiela.org/dawid/navidrome-spool/internal/store"
	"git.ciepiela.org/dawid/navidrome-spool/internal/web"
)

// version is set at build time (scripts/dist.sh: -X main.version=...).
var version = "dev"

const usage = `usage:
  navidrome-spool serve [-config spool.yml]   the web UI (SPOOL_SECRET in the environment)
  navidrome-spool version`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the subcommand in args and returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		_, _ = fmt.Fprintln(stdout, version)
		return 0
	case "serve":
		flags := flag.NewFlagSet("serve", flag.ContinueOnError)
		flags.SetOutput(stderr)
		path := flags.String("config", "spool.yml", "the configuration file")
		if err := flags.Parse(args[1:]); err != nil {
			return 2
		}
		log := slog.New(slog.NewJSONHandler(stderr, nil))
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := serve(ctx, *path, os.Getenv("SPOOL_SECRET"), log); err != nil {
			log.Error("serve", "error", err)
			return 1
		}
		return 0
	default:
		_, _ = fmt.Fprintln(stderr, usage)
		return 2
	}
}

// providers builds the configured providers, each with an HTTP client through its proxy, and
// files, which every person has.
func providers(c *config.Config, db *store.Store) (map[string]provider.Provider, error) {
	out := map[string]provider.Provider{"files": &files.Files{Store: db}}
	client := func(name string) (*http.Client, error) { return provider.Client(c.Proxy.ForProvider(name)) }
	add := func(name string, make func(*http.Client) (provider.Provider, error)) error {
		hc, err := client(name)
		if err != nil {
			return err
		}
		p, err := make(hc)
		if err != nil {
			return fmt.Errorf("providers.%s: %w", name, err)
		}
		out[name] = p
		return nil
	}
	var err error
	if pc := c.Providers.Spotify; pc != nil {
		err = errors.Join(err, add("spotify", func(hc *http.Client) (provider.Provider, error) { return spotify.New(pc.ClientID, hc), nil }))
	}
	if pc := c.Providers.Tidal; pc != nil {
		err = errors.Join(err, add("tidal", func(hc *http.Client) (provider.Provider, error) {
			secret, err := config.Secret(pc.ClientSecretFile, "SPOOL_TIDAL_CLIENT_SECRET")
			return tidal.New(pc.ClientID, secret, hc), err
		}))
	}
	if c.Providers.ListenBrainz != nil {
		err = errors.Join(err, add("listenbrainz", func(hc *http.Client) (provider.Provider, error) { return listenbrainz.New(hc), nil }))
	}
	if pc := c.Providers.LastFM; pc != nil {
		err = errors.Join(err, add("lastfm", func(hc *http.Client) (provider.Provider, error) {
			key, err := config.Secret(pc.APIKeyFile, "SPOOL_LASTFM_API_KEY")
			if err == nil && key == "" {
				err = errors.New("no API key: api_key_file or SPOOL_LASTFM_API_KEY")
			}
			return lastfm.New(key, hc), err
		}))
	}
	if c.Providers.Deezer != nil {
		err = errors.Join(err, add("deezer", func(hc *http.Client) (provider.Provider, error) { return deezer.New(hc), nil }))
	}
	return out, err
}

func listen(address string) (net.Listener, bool, error) {
	if path, ok := strings.CutPrefix(address, "unix:"); ok {
		_ = os.Remove(path) // a socket left by a previous run
		l, err := net.Listen("unix", path)
		if err == nil {
			// Anyone who may enter the socket's folder may connect: the folder's owner and mode
			// decide who that is (the reverse proxy's user alone), as with Navidrome's socket.
			err = os.Chmod(path, 0o666) //nolint:gosec // the folder guards it
		}
		return l, true, err
	}
	l, err := net.Listen("tcp", address)
	return l, false, err
}

// newEngine builds the engine: yt-dlp through the sources' proxy, the metadata services
// through theirs, Navidrome directly as each person.
func newEngine(c *config.Config, db *store.Store, box *secret.Box, ps map[string]provider.Provider, log *slog.Logger) (*engine.Engine, error) {
	metaClient, err := provider.Client(c.Proxy.ForMetadata())
	if err != nil {
		return nil, err
	}
	ndClient, err := navidrome.HTTPClient(c.Navidrome.URL)
	if err != nil {
		return nil, err
	}
	e := engine.New()
	e.Config, e.Store, e.Box, e.Providers, e.Log = c, db, box, ps, log
	sourceClient, err := provider.Client(c.Proxy.ForSources())
	if err != nil {
		return nil, err
	}
	e.Source = &source.YtDlp{Path: c.YtDlp.Path, JSRuntime: c.YtDlp.JSRuntime, Proxy: c.Proxy.ForSources(),
		SearchTimeout: 30 * time.Second, DownloadTimeout: 10 * time.Minute, JioSaavn: source.NewJioSaavn(sourceClient)}
	e.Meta = metadata.New(metaClient, version, c.MusicBrainz.Contact, c.LyricsOn())
	e.Navidrome = func(p config.Person) (engine.Navidrome, error) {
		password, err := p.NavidromePassword()
		if err != nil {
			return nil, err
		}
		return &navidrome.Client{URL: c.Navidrome.URL, User: p.Navidrome.User, Password: password, HTTP: ndClient}, nil
	}
	return e, nil
}

func serve(ctx context.Context, path, secretText string, log *slog.Logger) error {
	c, err := config.Load(path)
	if err != nil {
		return err
	}
	box, err := secret.New(secretText)
	if err != nil {
		return fmt.Errorf("SPOOL_SECRET: %w", err)
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return err
	}
	db, err := store.Open(ctx, filepath.Join(c.DataDir, "spool.db"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	ps, err := providers(c, db)
	if err != nil {
		return err
	}
	listener, unix, err := listen(c.Listen)
	if err != nil {
		return err
	}
	eng, err := newEngine(c, db, box, ps, log)
	if err != nil {
		return err
	}
	nc, err := nextcloudClient(c)
	if err != nil {
		return err
	}
	server := &web.Server{Config: c, Store: db, Box: box, Providers: ps, Engine: eng, Nextcloud: nc, Unix: unix, Log: log}
	handler, err := server.Handler()
	if err != nil {
		return err
	}
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	servers := []*http.Server{httpServer}
	if c.Metrics.Listen != "" {
		ml, err := net.Listen("tcp", c.Metrics.Listen)
		if err != nil {
			return err
		}
		metrics := &http.Server{Handler: server.MetricsHandler(), ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, metrics)
		go func() { _ = metrics.Serve(ml) }()
	}
	go eng.Run(ctx)
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, s := range servers {
			_ = s.Shutdown(shutdown)
		}
	}()
	log.Info("listening", "address", c.Listen, "version", version)
	if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// nextcloudClient is the uploads' Nextcloud folder (providers.files.nextcloud), or nil.
func nextcloudClient(c *config.Config) (*nextcloud.Client, error) {
	if c.Providers.Files == nil || c.Providers.Files.Nextcloud == nil {
		return nil, nil //nolint:nilnil // none set up
	}
	nc := c.Providers.Files.Nextcloud
	password, err := nc.Password()
	if err != nil {
		return nil, fmt.Errorf("nextcloud password: %w", err)
	}
	return nextcloud.New(nc.URL, nc.User, password, nc.Folder, &http.Client{Timeout: 30 * time.Second})
}
