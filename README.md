# navidrome-spool

Keeps your streaming playlists and liked songs as music files in [Navidrome](https://www.navidrome.org/).
For each person of a household it reads their playlists and favourites from their streaming
service, finds each song on YouTube (or another source), downloads and tags it into their
library, and mirrors the playlists and favourites in their Navidrome account.

**Status:** works for Spotify; TIDAL, ListenBrainz, Last.fm, public Deezer profiles and uploaded
playlist files (Exportify CSV, JSPF, XSPF, M3U) are built but not yet tried against the live
services. People connect their accounts and tick the playlists to keep, and their favourites;
spool finds each song on YouTube Music or YouTube, downloads it as Opus, tags it (MusicBrainz
ids, cover, lyrics), files it into their library and keeps their Navidrome playlists and stars
in step. Songs no upload fits well enough wait on the *Queue* page for the person to pick one.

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
- Playlists become Navidrome playlists; liked songs become starred songs, and a playlist of
  their own too, named after the provider ("Favourites (Spotify)"). The provider decides the
  stars: one Navidrome lost (a new database) is set again, and a star taken off in Navidrome
  comes back while the song is a favourite there. A star set in Navidrome is never taken off.
- Sync on the server, on a schedule, without a browser open.
- Tags from the streaming service and MusicBrainz, cover art, artist pictures, synced lyrics
  from LRCLIB: in the file's `LYRICS` tag (the only lyrics Navidrome's web player shows) and as
  an `.lrc` beside it (for the apps). At each start, songs filed with only the `.lrc` get the
  tag too.
- Every outside request through an HTTP proxy if you want one.
- Each list's history (what was added and removed), exportable, and restorable as a playlist.
- Duplicates among spool's songs (the same recording, or the same title, artist and length),
  for an admin to merge: the newest file is kept, the lists and stars move to it, and the
  others' files go to `<data_dir>/trash/`, not deleted.
- Albums Navidrome shows apart that are one album (the same title and artist in different
  libraries, or tagged with different MusicBrainz releases, dates or spellings), for an admin to
  merge: the songs of the others get the kept album's tags (album, album artist, release, date,
  cover) and move into its folder; folders left without songs go to the trash.
- Songs filed once for everyone, or a copy in each person's library (`library.shared: false`).
- A watched folder for playlist files an admin puts there.
- A Nextcloud folder people pick playlist files from, besides uploading them from their device
  (`providers.files.nextcloud`: an account's folder shared with them, read over WebDAV; the file
  stays there).
- One static Go binary; yt-dlp and ffmpeg do the downloading and encoding.

## Screenshots

With demo data (`go test -tags demo -run TestDemo ./internal/web` serves it on port 8080).

The library: what is in Navidrome and what is still to come, the song being fetched, and the
lists of each connected account with a switch to keep them.

![The library page: counts, the song being downloaded, and Spotify playlists to keep](docs/screenshots/library.png)

The same page in the dark look, which spool shows unless the system asks for a light one.

![The library page in the dark look](docs/screenshots/library-dark.png)

A kept playlist, each song with where it stands.

![A playlist's songs, each marked in Navidrome, to fetch, needs your choice or a local file](docs/screenshots/playlist.png)

The queue: a song no upload fitted well enough, with the candidates to listen to and take, and
the songs in line.

![The queue: a song waiting for a choice between two uploads, and the songs in line](docs/screenshots/queue.png)

## Responsibility

navidrome-spool reads metadata from streaming services and fetches audio from public sources
such as YouTube. Whether that is allowed where you live, and under the services' terms, is for
you to check. It never reads or decrypts a streaming service's own audio.

## License

GPL-3.0-or-later ([LICENSE](LICENSE)).
