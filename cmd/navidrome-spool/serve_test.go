// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServeAnswersHealthz(t *testing.T) {
	dir := t.TempDir()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	_ = l.Close()
	example, err := os.ReadFile("../../examples/spool.yml")
	if err != nil {
		t.Fatal(err)
	}
	conf := strings.NewReplacer("listen: unix:/run/navidrome-spool/spool.sock", "listen: "+address,
		"data_dir: /var/lib/navidrome-spool", "data_dir: "+dir).Replace(string(example))
	path := filepath.Join(dir, "spool.yml")
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, path, strings.Repeat("s", 32), slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	var resp *http.Response
	for i := 0; i < 50; i++ {
		if resp, err = http.Get("http://" + address + "/healthz"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestServeRefusesAShortSecret(t *testing.T) {
	if err := serve(context.Background(), "../../examples/spool.yml", "short", slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Fatal("served with a short secret")
	}
}
