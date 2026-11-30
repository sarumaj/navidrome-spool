// SPDX-License-Identifier: GPL-3.0-or-later

// Command navidrome-spool keeps people's streaming playlists and liked songs as music files in
// Navidrome (docs/design.md). Subcommands: serve (the web UI and, later, the sync) and version.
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
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider"
	"git.ciepiela.org/dawid/navidrome-spool/internal/provider/spotify"
	"git.ciepiela.org/dawid/navidrome-spool/internal/secret"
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

// providers builds the configured providers, each with an HTTP client through its proxy.
func providers(c *config.Config) (map[string]provider.Provider, error) {
	out := map[string]provider.Provider{}
	if c.Providers.Spotify != nil {
		client, err := provider.Client(c.Proxy.ForProvider("spotify"))
		if err != nil {
			return nil, err
		}
		out["spotify"] = spotify.New(c.Providers.Spotify.ClientID, client)
	}
	return out, nil
}

func listen(address string) (net.Listener, bool, error) {
	if path, ok := strings.CutPrefix(address, "unix:"); ok {
		_ = os.Remove(path) // a socket left by a previous run
		l, err := net.Listen("unix", path)
		if err == nil {
			// The reverse proxy on the same host connects; nobody else needs to.
			err = os.Chmod(path, 0o660) //nolint:gosec // group access for the reverse proxy
		}
		return l, true, err
	}
	l, err := net.Listen("tcp", address)
	return l, false, err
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
	ps, err := providers(c)
	if err != nil {
		return err
	}
	listener, unix, err := listen(c.Listen)
	if err != nil {
		return err
	}
	server := &web.Server{Config: c, Store: db, Box: box, Providers: ps, Unix: unix, Log: log}
	handler, err := server.Handler()
	if err != nil {
		return err
	}
	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdown)
	}()
	log.Info("listening", "address", c.Listen, "version", version)
	if err := httpServer.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
