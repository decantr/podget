# podget

Get podcast files and trim audio for easier listening, republish over tailscale
 for podcast apps.

## Deps

- deno (for yt-dlp)
- yt-dlp
- ffmpeg

## Run

```sh
make bootstrap
mise run run      # http://127.0.0.1:8080
mise run test
```

| Flag | Environment | Default |
| --- | --- | --- |
| `-data` | `PODGET_DATA` | `/var/lib/podget` |
| `-media` | `PODGET_MEDIA` | `<data>/media` |
| `-listen` | `PODGET_LISTEN` | `127.0.0.1:8080` |
| `-base-url` | `PODGET_BASE_URL` | from the request |

## Release

Push a `v*` tag to publish the Linux binaries and `ghcr.io/decantr/podget`.
