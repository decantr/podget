# podget

Get podcast files and trim audio for easier listening, republish over tailscale
 for podcast apps.

## Deps

- deno (for yt-dlp)
- yt-dlp
- ffmpeg

## Run

```sh
make bootstrap            # mise install
mise run run              # http://127.0.0.1:8080, data in .data/; YTDLP=path/to/yt-dlp to use another yt-dlp
mise run test             # vet and test
mise run fmt              # gofmt
mise run vuln             # govulncheck
mise run vuln-release     # govulncheck on the latest release binary and image
mise run build-linux      # static binaries for amd64 and arm64 in build/
```

| Flag | Environment | Default | |
| --- | --- | --- | --- |
| `-data` | `PODGET_DATA` | `/var/lib/podget` | `feeds.json` and each feed's metadata in `feeds/<name>/` |
| `-media` | `PODGET_MEDIA` | `<data>/media` | audio, as `<Show>/<file>.m4a` with the cover as `<Show>/<Show>.jpg` |
| `-listen` | `PODGET_LISTEN` | `127.0.0.1:8080` | |
| `-interval` | | `3h` | time between checks |
| `-base-url` | `PODGET_BASE_URL` | from the request | set it if the proxy does not pass the original host |
| `-yt-dlp` | | `yt-dlp` | |
| `-ffmpeg`, `-ffprobe` | | `ffmpeg`, `ffprobe` | cut SponsorBlock segments |

Each feed's `archive.txt` lists the videos already downloaded, so yt-dlp
never fetches one twice.

Episodes are named by upload date, `2026-12-04 - Title.m4a`. A feed marked
"Is numbered" takes the number from the title instead: with the series name
`Standup`, `Title | Standup #81` becomes `0081 - Title.m4a`, and videos
without `Standup #N` in the title are skipped.

SponsorBlock cuts are snapped to the quietest moment within 0.6 s, because
the crowd-sourced times are often a fraction of a second off.

## Layout

```
cmd/podget/          flags and wiring
internal/store/      feeds.json
internal/fetch/      yt-dlp queue and schedule
internal/show/       episode list from yt-dlp's info files, moving audio to the media folder, pruning
internal/naming/     episode file names and numbers
internal/cut/        SponsorBlock cuts with ffmpeg
internal/rss/        podcast RSS
internal/web/        web page, feeds and audio
internal/atomicfile/ write-then-rename
```

## Release

Push a `v*` tag. The release workflow publishes static Linux binaries (amd64,
arm64) and the `ghcr.io/decantr/podget` image, which has yt-dlp, ffmpeg and
node, keeps metadata in `/data` and audio in `/media`, listens on port 8080,
and runs as UID 1000.

## Subscribe

Open the web page, copy a feed URL, and follow it by URL in your podcast app.
