// SPDX-License-Identifier: GPL-3.0-or-later

// Command navidrome-spool keeps people's streaming playlists and liked songs as music files in
// Navidrome (docs/design.md). So far it only tells its version.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set at build time (scripts/dist.sh: -X main.version=...).
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the subcommand in args and returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(stdout, version)
		return 0
	}
	fmt.Fprintln(stderr, "usage: navidrome-spool version")
	return 2
}
