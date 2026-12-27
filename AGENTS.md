# navidrome-spool

A service that keeps people's streaming playlists and liked songs as music files in Navidrome:
it reads them from a streaming provider, finds and downloads each song with yt-dlp, tags and
files it into the person's library, and mirrors the playlists and stars through Navidrome's
Subsonic API. One Go binary.

## Layout

- `cmd/navidrome-spool/`: the command and its subcommands (`serve`, `version`).
- `internal/config/`: the YAML configuration, its defaults and checks (unknown keys refused).
- `internal/secret/`: AES-GCM for stored tokens, bound to what each value is for.
- `internal/store/`: SQLite (pure Go, `modernc.org/sqlite`), numbered migrations; a released
  migration is never changed.
- `internal/provider/`: the provider interface (`provider.go`: OAuth, Form and Builtin
  providers); `oauth/` the PKCE flow of Spotify and TIDAL; `spotify/` (with `spotifytest/`, its
  stand-in), `tidal/`, `listenbrainz/`, `lastfm/`, `deezer/` and `files/` (uploads and their
  parsers). Each is tested against a stand-in in its API's documented shape, never the live
  service.
- `internal/engine/`: the work: sync of the picked lists (`engine.go`), the queue's fetch,
  tags and filing (`fetch.go`), Navidrome's playlists and stars (`reconcile.go`), taking over a
  library's tagged files (`Adopt`), each person's copies and the watched folder (`copies.go`).
- `internal/match/`: scoring a source's candidate for a track. `internal/source/`: yt-dlp
  (search, download), run without a shell, its process group killed on timeout; JioSaavn's
  search (`jiosaavn.go`).
- `internal/tags/`: Ogg Opus comments in pure Go (`testdata/sine.opus` made by ffmpeg).
- `internal/library/`: the layout of a library and safe names. `internal/metadata/`:
  MusicBrainz, the Cover Art Archive, LRCLIB. `internal/navidrome/`: the Subsonic API.
- `internal/web/`: sign-in by trusted header, the providers' OAuth with PKCE, the pages, the
  queue and review, `/metrics`.
- `Dockerfile`: the image; `scripts/update-checksums.sh` keeps its pinned checksums, run on
  Renovate's branches by the regenerate bot (`.forgejo/regenerate.yml`).
- `docker/requirements.in`: yt-dlp's Python libraries the image installs; `requirements.txt`
  beside it is compiled from it (below).
- `examples/`: configuration.
- `scripts/`: the release build (`dist.sh`, `publish.sh`) and CI's Mermaid check.

## Rules

- General, for anyone: no names of one deployment (hosts, people, domains) in code, docs or
  examples; examples use `example.org` and the documentation addresses (`192.0.2.0/24`).
- No token, password or cookie in logs, errors or the UI.
- Secrets come from the environment or files, never from flags.
- Dependencies stay minimal: the standard library where reasonable; the binary must build with
  `CGO_ENABLED=0` (SQLite through `modernc.org/sqlite`).
- yt-dlp and ffmpeg run with fixed argument lists, never through a shell, without secrets in
  their environment.
- SPDX header `// SPDX-License-Identifier: GPL-3.0-or-later` on every source file.
- Commits are Conventional Commits (`feat:`, `fix:`, `docs:`, `ci:`, `test:`, `chore:`), with no
  co-author or attribution lines; releases are tagged from them and CHANGELOG.md is written
  with them.
- CI's tools and images are pinned to releases (images also to digests); Renovate raises them.
- Markdown: lines of at most 100 characters (tables and code excepted), tables aligned, diagrams
  in Mermaid.

## Checks

```sh
test -z "$(gofmt -s -l .)"
go vet ./...
go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0 run
go test -race ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
npx --yes markdownlint-cli2@0.24.2 "**/*.md"
npx --yes cspell@10.6.0 --no-progress "**/*.md"
```

yt-dlp's Python libraries: `docker/requirements.in` names them, `docker/requirements.txt` is
compiled from it by pip-tools' `pip-compile` (each package, theirs too, pinned with its hashes;
the image installs it with `--require-hashes --no-deps`). To add or update one, edit the `.in`
file and compile again with the image's Python (3.15) and the pip-tools the `requirements` job
of `test.yml` pins; CI fails when the two files disagree. pip-compile keeps the pinned versions;
`--upgrade-package <name>` raises one. Renovate does the same (its `pip-compile` manager).

```sh
cd docker && python3.15 -m venv /tmp/pip-tools
/tmp/pip-tools/bin/pip install pip==26.3 pip-tools==7.7.0
/tmp/pip-tools/bin/pip-compile --generate-hashes --strip-extras --allow-unsafe \
  --output-file=requirements.txt requirements.in
```

The tests start `httptest` servers on loopback; where a sandbox refuses loopback connections,
run them in CI's image (`docker run --rm -v "$PWD":/src -w /src golang:1.27 go test -race ./...`).
