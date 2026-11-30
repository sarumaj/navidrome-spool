# navidrome-spool design

navidrome-spool keeps a household's streaming playlists and liked songs as music files in
Navidrome. It reads each person's playlists and favourites from their streaming service, finds
every song on YouTube (or another source), downloads and tags it into that person's library, and
mirrors the playlists and favourites in their Navidrome account: playlists as playlists, liked
songs as starred songs.

It grew out of running [TrackKeep](https://github.com/Network-28/TrackKeep), one container per
person, for Spotify alone. TrackKeep's features are the reference (see
[TrackKeep](#trackkeep-reference)); navidrome-spool keeps them, drops what a household does not
use (Plex, a single-user login), and adds what TrackKeep cannot do: several people in one
service, several streaming services, sync on the server without an open browser, liked songs as
favourites, artist and album data beyond the streaming service, and every outside request
through an HTTP proxy.

Called *spool* below; the binary is `navidrome-spool`.

## Goals and non-goals

Goals:

- **One service, many people.** Each person connects their own streaming accounts and has their
  own Navidrome account and library. One queue downloads for all of them.
- **Several streaming services** behind one interface ([Providers](#providers)): Spotify first,
  then TIDAL, ListenBrainz, Last.fm, Deezer and playlist files. Only those whose API a household
  can use for free and that give enough to match songs well; the others are left out on purpose
  ([Not planned](#not-planned)). A person may connect more than one.
- **Sync on the server.** A scheduled sync reads the providers, downloads what is missing and
  updates Navidrome, with nobody signed in.
- **Playlists and favourites.** Chosen playlists become Navidrome playlists. Liked songs become
  starred songs; a song unliked at the provider is unstarred.
- **Slim.** One static Go binary. At rest it holds a few tens of MB. While it downloads it runs
  one yt-dlp, its JavaScript runtime and ffmpeg at a time, so the memory peak does not grow with
  the number of people.
- **Good files.** The provider's track and album data, MusicBrainz identifiers, embedded and
  folder cover art, artist pictures, synced lyrics where they exist, in a folder layout Navidrome
  reads well.
- **Every outside request through a proxy when configured**, chosen per kind of traffic. Hosting
  providers' addresses get asked to prove they are human; a residential address does not.
- **Take over a TrackKeep library** without downloading it again (its identity tags).

Non-goals:

- **Writing to a streaming service.** Every provider is read-only. A star set in Navidrome does
  not like the song at the provider.
- **A streaming service's own audio.** spool never reads, records or decrypts it. It finds the
  song in public sources, as TrackKeep does.
- **Plex, Jellyfin and other servers.** Navidrome through the Subsonic API only. Another target
  can come later behind the same interface ([Navidrome](#navidrome)).
- **A music player or a library editor.** Navidrome is the player; beets and MusicBrainz Picard
  are the editors.
- **Running inside Navidrome as a plugin.** Navidrome's plugins run in a WebAssembly sandbox
  (Extism): a plugin cannot start yt-dlp or ffmpeg and cannot serve the address a provider sends
  a person back to after signing in. A small plugin may come later for what it can do; the work
  stays in spool.
- **Providers that cost more than they give:** Apple Music, YouTube Music, SoundCloud, Amazon
  Music and Qobuz ([Not planned](#not-planned)), and scraping a web player's credentials.

## Architecture

```mermaid
flowchart LR
  subgraph spool[navidrome-spool]
    W[web UI]
    S[scheduler]
    Y[sync per person]
    Q[download queue]
    M[metadata]
    D[(SQLite)]
  end
  P[HTTP proxy]
  PR[providers: Spotify, TIDAL, ...]
  SRC[sources: YouTube Music, YouTube, ...]
  MB[MusicBrainz, Cover Art Archive, LRCLIB]
  ND[Navidrome Subsonic API]
  L[(music folders)]
  W --> D
  S --> Y
  Y -- playlists, favourites --> P
  P --> PR
  Y -- missing songs --> Q
  Q -- yt-dlp, ffmpeg --> P
  P --> SRC
  Q --> M
  M --> P
  P --> MB
  Q -- tagged files --> L
  Y -- playlists, stars, as the person --> ND
  ND -- reads --> L
```

Two words are kept apart throughout:

- a **provider** is where a person's playlists and favourites come from (Spotify, TIDAL);
- a **source** is where the audio comes from (YouTube Music, YouTube, JioSaavn).

Parts:

- **sync per person:** reads the person's chosen playlists and favourites from each of their
  providers, compares them with what the library and Navidrome have, queues the missing songs,
  and updates the Navidrome playlists and stars once their songs are there.
- **download queue:** one queue for everyone, one worker by default. A job is a song wanted by
  one or more people. It searches the sources, picks a candidate, downloads, encodes, tags and
  files it.
- **metadata:** the provider's data first; MusicBrainz, the Cover Art Archive and LRCLIB add to
  it. Cached in SQLite.
- **web UI:** connect providers, pick playlists, see the queue and the history, review uncertain
  matches. Server-rendered HTML, no JavaScript build.

## People and sign-in

spool keeps no passwords of its own. Who is signed in comes from one of:

- **A trusted header** (`auth.header`, for example `Remote-User`) set by a reverse proxy that
  authenticated the person (Authelia, oauth2-proxy). spool accepts it only from
  `auth.trusted_proxies` (addresses, or `unix` for its socket), so a visitor cannot name
  someone. There is no default trust.
- **OpenID Connect** (`auth.oidc`), for a setup without such a proxy.

A person is configured by name (`people[].name`), with their Navidrome account and library
folder. Each person sees only their own connections, playlists and queue items. An admin
(`people[].admin`) also sees everyone's queue and history.

TrackKeep 1.10.4 fixed an authentication bypass through `X-Forwarded-Host`. spool takes its
public address from the configuration (`public_url`) only, never from a request's headers.

## Providers

### The interface

```go
type Provider interface {
    Name() string                               // "spotify", "tidal", ...
    Connect(ctx, person) (ConnectFlow, error)   // OAuth, a token form, a profile name
    Playlists(ctx, conn) ([]Playlist, error)    // id, name, owner, version (snapshot)
    Items(ctx, conn, playlist) ([]Track, error) // in order, with added dates
    Favourites(ctx, conn, since) (Delta, error) // liked songs added and removed
}
```

A `Track` is provider-neutral: title, artists, album, album artists, track and disc numbers,
duration, release date, ISRC when the provider has one, MusicBrainz ids when it has them, cover
URL, and the provider's own id. Songs are known across providers by, in order: ISRC, MusicBrainz
recording id, the provider ids already seen for the song, and last title, artist and duration.
A song liked on Spotify and in TIDAL is one song and one download.

What a provider cannot do it leaves out: a provider without favourites returns none, one
without playlists returns none, one without ISRCs leaves the field empty. Before a song is
searched, MusicBrainz fills in what is missing (album, length, ISRC, date): by the song's
MusicBrainz id or ISRC, else by a search by artist and title that counts only a sure hit
(a score of 90, the same title, the length within five seconds).

**Connections** are stored per person and provider: OAuth refresh tokens, a user token, or just
a public profile name, encrypted in SQLite with a key from the environment (`SPOOL_SECRET`,
AES-GCM). This is what lets the scheduler sync without a browser; TrackKeep keeps Spotify's
tokens in a cookie only. A refresh the provider refuses marks the connection *needs sign-in* in
the UI and the metrics.

**Each operator registers their own app** at each provider that needs one (the README walks
through each). A shared app for all spool installations is not possible: the providers cap an
app's users, and a self-hosted service has no place for a secret.

### What the providers allow

As found in the providers' documentation and live calls on 2026-11-30. These change; the README
links each provider's own page, and spool reports a provider's refusal as it comes.

| Provider     | Playlists                          | Favourites                  | ISRC                       | Needs                                          | Phase |
| ------------ | ---------------------------------- | --------------------------- | -------------------------- | ---------------------------------------------- | ----- |
| Spotify      | the person's own and collaborative | Liked Songs                 | yes                        | own app, owner with Premium, up to 5 people    | 1     |
| TIDAL        | the person's                       | favourite tracks            | yes                        | own app (developer.tidal.com), OAuth with PKCE | 2     |
| ListenBrainz | the person's, JSPF                 | loved recordings            | via MusicBrainz            | the user's token (none for public data)        | 2     |
| Last.fm      | none                               | loved tracks                | via MusicBrainz            | an API key                                     | 2     |
| Deezer       | public profiles                    | public profiles             | playlists; likes by lookup | nothing; new OAuth apps are closed             | 2     |
| Files        | Exportify CSV, JSPF, XSPF, M3U     | a file marked as favourites | Exportify: yes             | nothing                                        | 2     |

### Spotify

- **Sign-in:** OAuth authorization code with PKCE, with the operator's own Spotify app
  (`providers.spotify.client_id`, no secret). Redirect address
  `<public_url>/connect/spotify/callback`: https, or `http://127.0.0.1:<port>` for a test (the
  name `localhost` is refused). Scopes: `playlist-read-private`, `playlist-read-collaborative`,
  `user-library-read`.
- **Development mode** (since February and March 2026): the app's owner needs Premium, at most
  five Spotify accounts may use it, each added under the app's *User Management*. Extended
  quota is only for organisations with 250,000 monthly users. Enough for a household.
- **Reading:** `/me/playlists`; `/playlists/{id}/items`, which since 2026 answers only for
  playlists the person owns or collaborates on (a followed playlist answers 403); `/me/tracks`
  for Liked Songs; `/albums/{id}` and `/albums/{id}/tracks` for album data; `/artists/{id}`
  for genres and the artist's picture. Tracks one at a time (the batch `/tracks` is gone in
  development mode). Pages of 50 follow `next`; HTTP 429 waits for `Retry-After` within a budget.
- **Followed playlists** (someone else's, Spotify's own): shown as not readable, with the way
  around it: *copy it into a playlist of your own in Spotify*, which spool then reads. TrackKeep's
  pasted track list is kept too (*Add tracks by link*), as a spool playlist of its own.
- **Changes only:** a playlist's `snapshot_id` says whether it changed. For Liked Songs, spool
  reads from the newest until it reaches a known one; a full read once a day catches removals.
- **Rows without a song** (local files, removed or region-locked tracks): listed with the reason
  and kept out of the counts. A local file is looked up once by title and artist (`/search`), as
  TrackKeep does.

### TIDAL

OAuth authorization code with PKCE (`login.tidal.com`), scopes `playlists.read` and
`collection.read`, refresh tokens. The JSON:API endpoints: `/playlists` filtered by owner,
`/playlists/{id}/relationships/items` (with `addedAt`), and
`/userCollectionTracks/me/relationships/items` for favourite tracks; cursor pages. Tracks carry
ISRC and duration.

### ListenBrainz and Last.fm

Favourites without a streaming subscription, and the natural pair to Navidrome's own scrobbling:

- **ListenBrainz:** loved recordings from `/1/feedback/user/{user}/get-feedback?score=1`
  (MusicBrainz recording ids, so the metadata is MusicBrainz's); playlists from
  `/1/user/{user}/playlists` and `/1/playlist/{mbid}` (JSPF), also those made *for* the person
  (weekly jams and exploration). The user token only for private playlists.
- **Last.fm:** loved tracks from `user.getLovedTracks` with the operator's API key; artist,
  title and often a MusicBrainz id. No playlists.

### Deezer

New OAuth apps cannot be registered (since mid-2025, no date for reopening), but a public
profile is readable without a token: `/user/{id}/playlists`, `/playlist/{id}/tracks` (with ISRC
and the date added), `/user/{id}/tracks` (favourites, ISRC by a `/track/{id}` lookup each).
spool asks for the profile's number or link. Private playlists stay out of reach; an operator
who still has an app id can configure it, and OAuth is used.

### Files

A playlist from a file the person uploads: Exportify's CSV (with ISRC and Spotify ids, the way
to bring in playlists Spotify no longer lets an app read), JSPF, XSPF and M3U, at most 8 MB and
20,000 songs. A file can be marked as favourites. Uploading a file of the same name again
replaces the playlist; an upload is picked at once. A watched folder (`providers.files.watch`)
is read at every sync: `<watch>/<name>/<playlist>.<ext>` becomes that person's playlist (a file
named `Favourites` their favourites), and a file removed there takes its playlist with it.

### Not planned {#not-planned}

Checked and left out, because what they give does not pay for what they cost:

- **Apple Music:** needs the paid Apple Developer Program for the developer token, a MusicKit JS
  page for each person's token (about six months, no refresh), and has no API that lists loved
  songs (only the automatic *Favorite Songs* playlist, unmarked and named in the person's
  language).
- **YouTube Music:** only through the YouTube Data API: no ISRC, album or clean artist data, its
  *Liked Music* is not in the API (only liked videos, music and other mixed), and a Google app in
  testing mode loses its tokens every 7 days. Its playlists can still come in as files.
- **SoundCloud:** registering an app needs the paid Artist Pro, and ISRCs are rare.
- **Amazon Music:** its API is a closed beta. **Qobuz:** partners only.

Someone who needs one of them can add it behind the interface; the phases above do not wait for
it.

## Sources and matching

A source finds candidates for a track and downloads one. Sources, in order:

1. **YouTube Music** (yt-dlp with `https://music.youtube.com/search?q=...`, songs only): the
   "Topic" uploads are the album audio, the best match for album tracks.
2. **YouTube** (`ytsearchN:`), as TrackKeep: query 1 is the title, up to three artists and the
   album; query 2 the title, two artists and "official audio".
3. **JioSaavn** (its web player's autocomplete, then yt-dlp's extractor), as TrackKeep: strong
   for Indian film music. Off unless named in `sources`; its answer has no lengths, so they
   score neutral.

Sources are an interface (`Search(track) []Candidate`, `Download(candidate, dir)
path`), so another (Bandcamp) is one file, each on or off in the configuration.

**Scoring** follows TrackKeep's:

| Part     | Weight | Rule                                                                             |
| -------- | ------ | -------------------------------------------------------------------------------- |
| title    | 0.48   | token similarity; noise ignored (official, audio, lyrics, video, HD, visualizer) |
| artist   | 0.34   | each of the track's artists found in the title or channel                        |
| duration | 0.18   | 100 − 3 per second of difference; 50 when unknown                                |
| album    | 0.08   | the album's name in the title or description                                     |
| penalty  |        | remix, live, cover, sped up, nightcore when the track's title does not say so    |
| penalty  |        | uploaded before the release date; lighter for official channels and "- Topic"    |

- A candidate scoring at least `match.auto` (68, TrackKeep's bulk threshold) is taken.
- Below it, the song waits for **review**: the UI shows the candidates with their scores and a
  link, and the person picks one, pastes a URL, or skips it.
- A choice made by hand is kept for the song and used for everyone who wants it.
- A download that fails at the source (403, signature or n-challenge, unavailable, timeout)
  moves to the next candidate after a pause, as TrackKeep.

## Download and encode

- **yt-dlp** runs as a child process with a fixed argument list (no shell). spool does not
  install or update it: it runs the one the image or host provides (`ytdlp.path`), so that a new
  yt-dlp is a deployment, not a restart. Its version is in the UI and the metrics.
- **The JavaScript runtime** YouTube's challenges need: `ytdlp.js_runtime` (`deno` or `node`,
  yt-dlp's `--js-runtimes`). Its memory counts; the choice is measured in milestone 2.
- **Format:** Ogg Opus at 192 kbit/s by default (160, 192, 256), as TrackKeep: the best audio up
  to that rate, re-encoded by ffmpeg only when the codec differs or the rate is above 1.25 times
  the cap. Never up. MP3 (320 kbit/s) as an option for players without Opus.
- **Staging** on the music volume (`<library>/.spool/tmp`), not `/tmp`, so that a song in
  progress does not count as memory where `/tmp` is a RAM disk. A file is moved into place only
  after its tags are written; staging files older than a day are removed.
- **Pacing:** one download at a time (`queue.workers: 1`), a pause between downloads (10 s) and
  a longer one every few (3, then 120 s, as TrackKeep), plus yt-dlp's `--sleep-requests` and
  `--sleep-interval`, so that YouTube does not throttle the address.
- **Persistent queue** in SQLite; a restart resumes it. A job's states: waiting, searching,
  review, downloading, done, failed, skipped; its attempts and last error.
- **Limits:** a download times out after 10 minutes, a search after 20 seconds. A song that
  failed `queue.max_attempts` times waits until someone retries it.

## Metadata

**Tags** (Vorbis comments for Opus, ID3v2.4 for MP3), from the provider:

- title, artists (one `ARTISTS` value each, and `ARTIST` joined with "; "), album, album artist,
  track and disc numbers and totals, date, original date, ISRC, compilation;
- genre from the provider's artist genres where it has them (`tags.genre`: none, first, all);
- identity: `SPOOL_<PROVIDER>_TRACK_ID` per provider the song came from (for example
  `SPOOL_SPOTIFY_TRACK_ID`), and TrackKeep's `TRACKKEEP:TRACK_ID` read too.

**MusicBrainz** (by ISRC, then artist, title and duration): `MUSICBRAINZ_TRACKID`,
`MUSICBRAINZ_ALBUMID`, `MUSICBRAINZ_ARTISTID`, `MUSICBRAINZ_ALBUMARTISTID`,
`MUSICBRAINZ_RELEASEGROUPID`. Navidrome groups by them and sends them with scrobbles. For a
provider without album data (Last.fm, ListenBrainz, a plain M3U) MusicBrainz is also where the
album, track number and date come from. One request a second (MusicBrainz's rule), a
`User-Agent` with spool's version and the operator's contact (`musicbrainz.contact`), results
cached. A song without a match keeps the provider's tags.

**Cover art:** the provider's album image, or the Cover Art Archive's front cover when
MusicBrainz found the release and it is larger (up to `covers.max_size`, 1200 px). Embedded in
each file (`METADATA_BLOCK_PICTURE`, ID3 `APIC`) and saved as `cover.jpg` in the album's folder,
which Navidrome takes first.

**Artist lookup:**

- the artist's picture as `artist.jpg` in the artist's folder, which Navidrome shows before
  asking outside services: from the provider where it has one (Spotify, TIDAL), else from
  Deezer's public artist search (no token needed), matched by name and a shared album;
- genres for the tags;
- the MusicBrainz artist id, so that Navidrome's Last.fm and ListenBrainz lookups find the right
  one among artists of the same name.

**Lyrics** (`lyrics.enabled`, on): synced lyrics from LRCLIB (by artist, title, album and
duration) as an `.lrc` file next to the song, which Navidrome serves to the apps; plain lyrics
when there are no synced ones.

**Loudness** (`replaygain.enabled`, off by default): each song's loudness measured with ffmpeg's
`ebur128` filter, tagged as ReplayGain 2.0's track gain and peak (reference -18 LUFS, which
Navidrome and most players read) and as Opus's `R128_TRACK_GAIN` (relative to -23 LUFS). No
album gain: an album's songs come one by one, from several lists, and may never all be there.

## Library layout

Each person has a library folder (`people[].library`), which Navidrome has as their library.
Inside, TrackKeep's layout, so that a TrackKeep library fits as it is:

```text
<library>/<Album Artist>/<Album Artist> - <Album> (<Year>)/
    <Album Artist> - <Album> (<Year>) - <NN> - <Title>.opus
    <Album Artist> - <Album> (<Year>) - <D>-<NN> - <Title>.opus   (several discs)
    cover.jpg
    <...>.lrc
<library>/<Album Artist>/artist.jpg
```

Names are cleaned of characters file systems or Navidrome refuse, and cut to 200 bytes a part.
The template is configurable. A song without an album (a single from YouTube) goes to
`<Artist>/<Artist> - <Title> (<Year>)/`.

**A song several people want** is downloaded once. By default it is filed in the library of the
first person who wanted it; the others' playlists and stars point to the same song, which works
when every person may see every library (Navidrome's per-user library access). With
`library.shared: false`, each person gets their own copy in their library (a hard link where
the libraries share a file system, else a copy, with the cover and lyrics), for people who see
only their own library in Navidrome; each person's playlists and stars point to their copy.

**Removals:** a song that leaves a playlist leaves the Navidrome playlist. Its file stays unless
no playlist or favourite of anyone wants it any more and `library.prune` is on (off by default).
Pruned files wait in `<library>/.spool/trash` for 30 days.

## Navidrome

Through the Subsonic API, as each person (their Navidrome user and password,
`people[].navidrome`; the password stored encrypted, as the API needs it for its salted token).
Never as an admin.

- **Finding a song:** by path first (spool knows where it filed it), then `search3` with title,
  artist and album, then duration, as TrackKeep. The identity tags settle a tie.
- **Playlists:** `createPlaylist` and `updatePlaylist`, named as at the provider (and
  `playlists.suffix`, empty by default; the provider's name is added when two of a person's
  playlists from different providers share a name). The playlist's comment carries the provider
  and its id, so a renamed playlist is still found. Modes as TrackKeep: *mirror* (the provider's
  order, removals too; default) and *append* (new songs only).
- **Favourites:** `star` for a newly liked song, `unstar` for one unliked at every provider of
  the person. A star the person set in Navidrome is never removed: spool undoes only stars it
  set itself (it keeps the list). Optionally also a playlist of the favourites in the provider's
  order (`favourites.playlist`, off).
- **New files** are found by Navidrome's file watcher within seconds. `startScan` needs an
  admin, so spool waits for the song to appear in `search3` (up to `navidrome.wait`, 5 minutes)
  and then adds it.
- **The interface** `Target` (find a song, set a playlist, star, unstar) keeps other servers
  possible without touching the sync.

## Proxy

Every outside request can go through an HTTP proxy, chosen per kind of traffic:

```yaml
proxy:
  default: http://192.0.2.10:3128 # everything outside, unless named below
  providers: "" # empty: the default; "direct": no proxy; or per provider, as below
  # providers: { spotify: direct, tidal: "" }
  sources: "" # yt-dlp's --proxy and the sources' searches
  metadata: "" # MusicBrainz, Cover Art Archive, LRCLIB, Deezer, image CDNs
```

- Navidrome is never proxied (`navidrome.url` is local).
- yt-dlp gets `--proxy`; its JavaScript runtime fetches nothing itself.
- The proxy's own failures (connection refused, HTTP 407) pause the queue instead of failing
  songs: a home connection that is down should not mark a thousand songs as failed. A check every
  minute resumes it.
- Downloads come through the proxy's upload, so a slow home connection is slow downloads; the
  pacing keeps a sync from saturating it.

## Scheduling

- **Every few hours** (`sync.interval`, 6 h, jittered per person) each connection's playlists
  and favourites are read, the changes queued, Navidrome updated.
- **On demand:** *Sync now* for one playlist or everything; at once after connecting a provider
  or picking a playlist.
- **Navidrome follow-up:** after a download, the songs waiting for it are added to their
  playlists and stars as soon as Navidrome lists them.
- **Daily:** the full read of favourites (for removals), the staging and trash cleanup, a check
  of the library against the database (a file deleted by hand is downloaded again only if still
  wanted).

## Web UI

Server-rendered pages (Go's `html/template`), a little progressive JavaScript, no build:

- **Home:** the person's connections (connect, reconnect, remove), their playlists per provider
  with a checkbox each, *Favourites* per provider as one more, the counts (in Navidrome, waiting,
  to review, unavailable), *Sync now*.
- **Playlist:** its songs and their state, unavailable rows and why, the match per song with its
  score and source, *Change match*.
- **Review:** the songs below the threshold with their candidates; pick, paste a URL, skip.
- **Queue and history:** what is downloading and waiting; per song the attempts and errors;
  retry, skip. An admin sees everyone's.
- **History:** each sync records a list as read when its songs or their order changed (the last
  30); the UI shows what was added and removed each time and exports a version as JSON.
  *Restore* makes a version a playlist of its own (an upload named after it and its date),
  which no sync changes: restoring into the list itself would last only until the next sync.

## Taking over a TrackKeep library

For each person, in that order, without downloading anything again:

1. **Files:** spool scans the person's library and reads TrackKeep's identity tags
   (`TRACKKEEP:TRACK_ID`, `SPOTIFYBU:TRACK_ID`, ISRC). A file with a Spotify id becomes a known
   song where it lies. TrackKeep's layout is spool's, so nothing moves.
2. **Missing data:** cover files, artist pictures and MusicBrainz ids are added to the known
   songs in the background, slowly, never by renaming.
3. **Playlists:** the person's Navidrome playlists named as their Spotify playlists are adopted
   (their comment gets the provider and id); mirror mode then keeps them.
4. **Connections:** the person connects Spotify once in spool (TrackKeep's tokens are in browser
   cookies; there is nothing to copy) and picks their playlists.
5. TrackKeep's `.spotifybu/` folder is left alone; removing it is the operator's call.

## Storage

SQLite (`modernc.org/sqlite`, no cgo), one file (`data_dir/spool.db`), WAL mode, migrations in
the binary:

- connections per person and provider (encrypted tokens), Navidrome credentials (encrypted);
- playlists picked, their last versions, the snapshots;
- songs: provider ids, ISRC, MusicBrainz ids, chosen source and URL, file path, library, state,
  attempts, last error;
- who wants which song (person, provider, playlist or favourites);
- stars spool set; manual matches;
- the metadata cache (provider albums and artists, MusicBrainz, LRCLIB, Deezer), with an age.

Backing up the database and the music folders is everything.

## Configuration

One YAML file (`spool.yml`), secrets from the environment or files (`SPOOL_SECRET`, each
person's Navidrome password, provider secrets). Unknown keys are refused at start. A sketch:

```yaml
public_url: https://spool.example.org
listen: unix:/run/navidrome-spool/spool.sock
data_dir: /var/lib/navidrome-spool
auth:
  header: Remote-User
  trusted_proxies: [unix]
providers:
  spotify: { client_id: 0123456789abcdef }
  tidal: { client_id: abcdef0123456789 }
  listenbrainz: {}
  lastfm: { api_key_file: /run/secrets/lastfm }
  files: { watch: /var/lib/navidrome-spool/import }
navidrome:
  url: http://navidrome:4533
people:
  - name: anna
    navidrome: { user: anna }
    library: /music/anna
    admin: true
  - name: ben
    navidrome: { user: ben }
    library: /music/ben
sources: [youtube_music, youtube, jiosaavn]
match: { auto: 68 }
audio: { format: opus, bitrate: 192 }
queue: { workers: 1, pause: 10s, chunk: 3, chunk_pause: 120s, max_attempts: 5 }
sync: { interval: 6h }
library: { shared: true, prune: false }
lyrics: { enabled: true }
proxy: { default: http://192.0.2.10:3128 }
musicbrainz: { contact: admin@example.org }
ytdlp: { path: /usr/local/bin/yt-dlp, js_runtime: deno }
```

## Operation

- **Container image:** the Go binary, ffmpeg, Python for yt-dlp's zipapp and the JavaScript
  runtime; yt-dlp at a pinned version, mountable over. Non-root, read-only root, the data and
  music folders writable. The binaries alone for those who run it without a container.
- **Health:** `/healthz` (the database, the scheduler's last tick).
- **Metrics** (`/metrics`, Prometheus, on an address of its own, `metrics.listen`, as it names
  the people): queue length by state, downloads by source and result,
  connections per provider needing sign-in, last successful sync per person and provider, proxy
  up, yt-dlp version.
- **Logs:** JSON lines with the person and the song's ids; never a token.
- **Memory:** the binary at rest, plus one download's yt-dlp, JavaScript runtime and ffmpeg.
  Measured in milestone 2 and written into the README as the limit to set.

## Security

- yt-dlp and ffmpeg run without secrets in their environment, with fixed arguments; names and
  URLs from providers or sources never reach a shell.
- File names from outside are cleaned before they become paths; a path that leaves the library
  is refused.
- Tokens and passwords are encrypted at rest; the key is only in the environment.
- The trusted header is accepted only from configured sources.
- A person's requests are scoped to their own data in one place (the request's person), not per
  page.
- An uploaded playlist file is parsed with limits (size, rows) and never executed or fetched
  from (an M3U's URLs are only names).

## Testing

- Unit tests: scoring (a table of real titles and the expected choice, TrackKeep's cases among
  them), cross-provider identity, name cleaning, tag mapping, snapshot differences, the star
  bookkeeping.
- A fake per provider (responses in each API's documented shape), a Subsonic stand-in, fakes
  for MusicBrainz and LRCLIB; yt-dlp replaced by a script that writes a short generated audio
  file.
- An end-to-end test in CI with a real Navidrome container and the fakes for everything outside.
- No test reaches a streaming service, YouTube or MusicBrainz.

## Milestones

1. **Skeleton:** configuration, SQLite, sign-in by header, the provider interface and Spotify's
   connection with stored tokens, playlists and Liked Songs listed in the UI.
2. **Download:** sources, scoring, queue, encode, tags from the provider, files in place, the
   proxy. Memory measured.
3. **Navidrome:** playlists in mirror mode, stars for favourites, waiting for the scan.
4. **Metadata:** MusicBrainz, Cover Art Archive, `cover.jpg`, `artist.jpg`, lyrics.
5. **Review, history, take-over:** review page, manual matches, snapshots, TrackKeep's library;
   metrics, container image, first release.
6. **Phase 2 providers:** files (Exportify CSV first: Spotify's followed playlists), TIDAL,
   ListenBrainz, Last.fm, Deezer. Built 2026-11-30 against each API's documentation (TIDAL's
   OpenAPI description 1.10.281) and tested against stand-ins; none of them has been tried
   against the live service yet.

## Open questions

- **`deno` or `node`** for yt-dlp's challenges: whichever is smaller at peak (milestone 2).
- **TIDAL's registration:** open to anyone today (its portal could not be read without a
  browser); confirmed when building it.
- **ReplayGain:** built, off by default; whether it is worth its CPU on a small host is the
  operator's to try.

## TrackKeep reference

TrackKeep 1.12.0 (and a change after it that reads Liked Songs), read for this design:

| Area      | TrackKeep                                              | navidrome-spool                              |
| --------- | ------------------------------------------------------ | -------------------------------------------- |
| People    | one per instance, own login or an external one         | many, header or OIDC                         |
| Providers | Spotify                                                | Spotify, then TIDAL, ListenBrainz and others |
| Tokens    | in a browser cookie only                               | encrypted on the server                      |
| Sync      | Auto Sync in an open browser tab (append only)         | on the server, scheduled; mirror or append   |
| Sources   | YouTube, JioSaavn                                      | YouTube Music, YouTube, JioSaavn             |
| Matching  | weighted score, 68 for bulk, manual pick per track     | the same score, a review page, kept choices  |
| Audio     | Opus 192 (160–256), MP3 fallback                       | the same                                     |
| Tags      | Spotify's, identity tags, embedded cover               | the provider's, MusicBrainz ids, genres      |
| Covers    | embedded only                                          | embedded and `cover.jpg`, larger from CAA    |
| Artists   | names only                                             | `artist.jpg`, genres, MusicBrainz artist id  |
| Lyrics    | none                                                   | LRCLIB, `.lrc`                               |
| Navidrome | playlists, `startScan` (fails without admin)           | playlists, stars, waits for the file watcher |
| Plex      | yes                                                    | no                                           |
| Proxy     | none of its own (yt-dlp's configuration file)          | per kind of traffic, pauses when it fails    |
| Storage   | SQLite and JSON files in the config and music folders  | SQLite                                       |
| Extras    | backup history and restore, bulk job history, a widget | snapshots, queue history, Prometheus metrics |
