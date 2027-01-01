# Changelog

All notable changes to this project are documented in this file. The release bot
writes each version's section from the commits (Conventional Commits) and the hand-written
Unreleased section.

<!-- markdownlint-disable MD013 -->

## Unreleased

## 0.6.6 - 2027-01-01

- On start and after each sync, spool drops what lists no longer kept still asked for (left
  by an older version): their songs leave the queue, their files stay in the library.

## 0.6.5 - 2026-12-28

### Dependencies

- update docker.io/library/python:3.15.3-slim-trixie docker digest to 0f67aa5
- update dependency denoland/deno to v2.9.10
- update all patch dependencies

## 0.6.4 - 2026-12-21

### Dependencies

- update dependency yt-dlp/yt-dlp to v2026.12.12
- update all non-major dependencies

## 0.6.3 - 2026-12-14

### Dependencies

- update dependency denoland/deno to v2.9.9
- update all patch dependencies

## 0.6.2 - 2026-12-07

### Dependencies

- update module go.yaml.in/yaml/v3 to v4

## 0.6.1 - 2026-12-07

### Fixed

- **docker:** apt without a terminal in the image build

## 0.6.0 - 2026-12-03

### Added

- **files:** pick playlist files from a Nextcloud folder

## 0.5.1 - 2026-12-03

### Fixed

- **web:** a list's error on its card in plain words, the raw one folded

## 0.5.0 - 2026-12-03

### Added

- lyrics in the file's LYRICS tag too, for Navidrome's web player
- albums Navidrome shows apart, for an admin to merge

## 0.4.0 - 2026-12-01

### Added

- duplicates among spool's songs, for an admin to merge

## 0.3.1 - 2026-12-01

### Fixed

- stars follow what Navidrome shows; favourites get a playlist of their own

### Dependencies

- update docker.io/library/golang:1.27.4-trixie docker digest to 0265811

## 0.3.0 - 2026-12-01

### Added

- each favourites card named after its source; the files' only with a favourites file

### Fixed

- a form's fields, switch and button on one line, whatever help a field has

## 0.2.0 - 2026-11-30

### Added

- live progress, counters that follow, and the confirmation before keeping music
- a new look, and a queue that says what each song waits for

### Fixed

- ticks that stick, a queue nobody's song cannot hold, and Navidrome's lost playlists

## 0.1.0 - 2026-11-30

### Added

- JioSaavn, the lists' history, a copy per person, a watched folder and ReplayGain
- TIDAL, ListenBrainz, Last.fm, Deezer and uploaded playlist files (phase 2)
- an icon, for a start page's tile
- reach Navidrome on its Unix socket, and let the socket's folder guard spool's own
- fetch the picked lists' songs into the libraries and keep Navidrome in step (milestone 2)
- connect Spotify and list a person's playlists and Liked Songs (milestone 1)
