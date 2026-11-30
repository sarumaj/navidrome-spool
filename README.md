# navidrome-spool

Keeps your streaming playlists and liked songs as music files in [Navidrome](https://www.navidrome.org/).
For each person of a household it reads their playlists and favourites from their streaming
service, finds each song on YouTube (or another source), downloads and tags it into their
library, and mirrors the playlists and favourites in their Navidrome account.

**Status:** works for Spotify, and for TIDAL, ListenBrainz, Last.fm, public Deezer profiles and
uploaded playlist files (Exportify CSV, JSPF, XSPF, M3U), which are built but not yet tried
against the live services (see the [design](docs/design.md)). People connect their accounts
and tick the playlists to keep, and their favourites; spool finds
each song on YouTube Music or YouTube, downloads it as Opus, tags it (MusicBrainz ids, cover,
lyrics), files it into their library and keeps their Navidrome playlists and stars in step.
Songs no upload fits well enough wait on the *Queue* page for the person to pick one.

## Trying it

1. Create an app at [developer.spotify.com](https://developer.spotify.com/dashboard) with the
   redirect address `https://<your address>/connect/spotify/callback`, and add each person's
   Spotify account under *User Management* (development mode: up to five, and the app's owner
   needs Premium).
2. Put navidrome-spool behind a reverse proxy that signs people in and names them in a header
   (Authelia, oauth2-proxy), and write [examples/spool.yml](examples/spool.yml) to fit.
3. Give every person a library folder that Navidrome has as a library, and let every person see
   every library (a song several people want is downloaded once).
4. Run the image, with the music folders, a data folder and the configuration:

   ```sh
   docker run -d --name navidrome-spool \
     -e SPOOL_SECRET=<32 or more random characters> \
     -e SPOOL_NAVIDROME_PASSWORD_ANNA=<anna's Navidrome password> \
     -v ./spool.yml:/etc/navidrome-spool/spool.yml:ro \
     -v ./data:/var/lib/navidrome-spool -v /srv/music:/music \
     git.ciepiela.org/dawid/navidrome-spool:latest
   ```

   Or the binary, with yt-dlp, ffmpeg and deno installed: `navidrome-spool serve -config spool.yml`.

The secret encrypts the stored sign-ins; keep it, or everyone connects again. The image runs as
uid 10070: the music folders must be writable by it.

Taking over from TrackKeep: point each person's `library` at their TrackKeep music folder. At
start, spool reads the files TrackKeep tagged with Spotify ids and does not fetch them again,
and the Navidrome playlists of the same names are kept and updated instead of made anew.

## Providers

| Provider     | Playlists                               | Favourites             | The operator needs                                       |
| ------------ | --------------------------------------- | ---------------------- | -------------------------------------------------------- |
| Spotify      | your own and collaborative ones         | Liked Songs            | an app at developer.spotify.com (Premium, five people)   |
| TIDAL        | your own                                | favourite tracks       | an app at developer.tidal.com                            |
| ListenBrainz | yours and those made for you            | loved recordings       | nothing                                                  |
| Last.fm      | (none in its API)                       | loved tracks           | an API key (last.fm/api/account/create)                  |
| Deezer       | a public profile's                      | its favourite tracks   | nothing (no new apps at Deezer: public profiles only)    |
| Files        | uploaded Exportify CSV, JSPF, XSPF, M3U | an upload marked so    | nothing                                                  |

## Features

- Several people in one service, each with their own streaming accounts, Navidrome account and
  library.
- Playlists become Navidrome playlists; liked songs become starred songs.
- Sync on the server, on a schedule, without a browser open.
- Tags from the streaming service and MusicBrainz, cover art, artist pictures, synced lyrics.
- Every outside request through an HTTP proxy if you want one.
- Each list's history (what was added and removed), exportable, and restorable as a playlist.
- Songs filed once for everyone, or a copy in each person's library (`library.shared: false`).
- A watched folder for playlist files an admin puts there.
- One static Go binary; yt-dlp and ffmpeg do the downloading and encoding.

## Responsibility

navidrome-spool reads metadata from streaming services and fetches audio from public sources
such as YouTube. Whether that is allowed where you live, and under the services' terms, is for
you to check. It never reads or decrypts a streaming service's own audio.

## License

GPL-3.0-or-later ([LICENSE](LICENSE)).
