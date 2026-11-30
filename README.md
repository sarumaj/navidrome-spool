# navidrome-spool

Keeps your streaming playlists and liked songs as music files in [Navidrome](https://www.navidrome.org/).
For each person of a household it reads their playlists and favourites from their streaming
service, finds each song on YouTube (or another source), downloads and tags it into their
library, and mirrors the playlists and favourites in their Navidrome account.

**Status:** design. Nothing works yet; [docs/design.md](docs/design.md) is the plan.

## Planned

- Several people in one service, each with their own streaming account, Navidrome account and
  library.
- Spotify first, more streaming services behind the same interface (see the design).
- Playlists become Navidrome playlists; liked songs become starred songs.
- Sync on the server, on a schedule, without a browser open.
- Tags from the streaming service and MusicBrainz, cover art, artist pictures, synced lyrics.
- Every outside request through an HTTP proxy if you want one.
- One static Go binary; yt-dlp and ffmpeg do the downloading and encoding.

## Responsibility

navidrome-spool reads metadata from streaming services and fetches audio from public sources
such as YouTube. Whether that is allowed where you live, and under the services' terms, is for
you to check. It never reads or decrypts a streaming service's own audio.

## License

GPL-3.0-or-later ([LICENSE](LICENSE)).
