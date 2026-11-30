# navidrome-spool

Keeps your streaming playlists and liked songs as music files in [Navidrome](https://www.navidrome.org/).
For each person of a household it reads their playlists and favourites from their streaming
service, finds each song on YouTube (or another source), downloads and tags it into their
library, and mirrors the playlists and favourites in their Navidrome account.

**Status:** milestone 1 of the [design](docs/design.md). People connect their Spotify account
and see their playlists and Liked Songs; nothing is downloaded yet.

## Trying it

1. Create an app at [developer.spotify.com](https://developer.spotify.com/dashboard) with the
   redirect address `https://<your address>/connect/spotify/callback`, and add each person's
   Spotify account under *User Management* (development mode: up to five, and the app's owner
   needs Premium).
2. Put navidrome-spool behind a reverse proxy that signs people in and names them in a header
   (Authelia, oauth2-proxy), and write [examples/spool.yml](examples/spool.yml) to fit.
3. `SPOOL_SECRET=<32 or more random characters> navidrome-spool serve -config spool.yml`

The secret encrypts the stored sign-ins; keep it, or everyone connects again.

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
