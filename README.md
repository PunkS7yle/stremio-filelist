# stremio-filelist

[![CI](https://github.com/PunkS7yle/stremio-filelist/actions/workflows/ci.yml/badge.svg)](https://github.com/PunkS7yle/stremio-filelist/actions/workflows/ci.yml)

A self-hosted [Stremio](https://www.stremio.com/) addon that streams movies and series from [FileList.io](https://filelist.io), the Romanian private tracker. It searches FileList by IMDb ID through FileList's official API, downloads the `.torrent` with your passkey, and streams the chosen file to Stremio through a BitTorrent client built into the addon ([anacrolix/torrent](https://github.com/anacrolix/torrent)). It is a single Go binary with no external services, and it runs on Windows, Linux and macOS.

```
Stremio ──/stream/series/tt…:1:2.json──▶ addon ──api.php (IMDb search)──▶ FileList
   │                                       └──download.php (.torrent, cached)
   └──/play/{id}/{file}/{name} (HTTP Range)──▶ torrent engine ◀──peers── FileList tracker
```

You need a FileList account; this project is not affiliated with FileList or Stremio.

## Quick start

1. **Get it:** download the archive for your system from [Releases](https://github.com/PunkS7yle/stremio-filelist/releases/latest) and extract it, or build from a clone with `go build -ldflags="-s -w" -o stremio-filelist.exe .` (Go 1.26+; drop `.exe` on Linux/macOS).
2. **Start the addon.** Either:
   - on Windows, as a service that starts with the computer: from an elevated PowerShell in the extracted folder (or the clone), `powershell -ExecutionPolicy Bypass -File scripts\install-service.ps1`. The script asks for a downloads drive and starts the service ([details](#run-as-a-windows-service));
   - or by hand: `./stremio-filelist -https-addr 0.0.0.0:58831`, and keep it running.
3. **Configure:** on the computer running the addon, open http://127.0.0.1:58830/configure. Enter your FileList username and [passkey](https://filelist.io/my.php), and adjust categories, hidden qualities and sorting if you like.
4. **Install:** click **Install for all devices (TV, phone, this PC)**; Stremio opens and adds the addon. It then shows up on every device signed in to the same Stremio account. (**Install on this PC only** works on this computer alone.)
5. **Watch:** open a movie or an episode in Stremio. The FileList streams are listed with quality, size and seeders.

To change settings later, use the addon's **Configure** button in Stremio, or open the configure page again and reinstall.

## Features

- Stream list for movies and episodes, matched by IMDb ID. Season packs are searched for the right episode, and subtitle files inside the torrent are offered as subtitles.
- Quality labels and sorting: resolution, HDR / Dolby Vision, source.
- A Torrentio-style configure page: account, categories, hidden qualities, sort order, maximum streams, freeleech only.
- Streaming with seeking (HTTP range requests). Downloads are sparse files, so only what you watch takes disk space.
- Seeds for a while after playback, and says goodbye to the tracker on shutdown, so FileList receives the final upload and download totals.
- HTTPS on your LAN through [local-ip.medicmobile.org](https://local-ip.medicmobile.org), so TVs and phones can use it too.
- Optional Windows service.

## Install

Every commit to `main` that passes CI is published under [Releases](https://github.com/PunkS7yle/stremio-filelist/releases) as `v0.1.<build>`, so the latest release is always the current `main`. Each release has:

| Archive | Contents |
|---|---|
| `stremio-filelist_<version>_windows_{amd64,arm64}.zip` | `stremio-filelist.exe`, `scripts\install-service.ps1`, README, LICENSE |
| `stremio-filelist_<version>_linux_{amd64,arm64}.tar.gz` | `stremio-filelist`, README, LICENSE |
| `stremio-filelist_<version>_darwin_{amd64,arm64}.tar.gz` | `stremio-filelist`, README, LICENSE |
| `SHA256SUMS` | checksums of the archives: `sha256sum -c SHA256SUMS --ignore-missing` |

The running version is shown on the configure page and in the `addon ready` log line. The macOS binaries are not signed: on first run, allow them under System Settings → Privacy & Security, or run `xattr -d com.apple.quarantine stremio-filelist`.

To build yourself (Go 1.26 or newer):

```sh
go install -ldflags="-s -w" github.com/PunkS7yle/stremio-filelist@latest
# or, from a clone:
go build -ldflags="-s -w" -o stremio-filelist.exe .   # drop .exe on Linux/macOS
```

Start it, adding `-https-addr` if other devices should use it too:

```sh
stremio-filelist -https-addr 0.0.0.0:58831
```

Open http://127.0.0.1:58830, fill in the form and click **Install**. Stremio's **Configure** button on the installed addon opens the same form pre-filled. The addon must keep running while you watch.

## Configure form

Like Torrentio, the form stores its settings in the addon URL (`/{config}/manifest.json`, base64url JSON), so every install carries its own:

- FileList username and passkey. Optional when the addon was started with `FILELIST_USERNAME` / `FILELIST_PASSKEY`. Leave them empty in that case, so the passkey stays out of the URL that Stremio stores in your account.
- Movie and series categories.
- Streams to hide: 4K, 1080p, 720p, SD, unknown resolution, HDR, Dolby Vision, HEVC, CAM, 3D.
- Sort order (quality, seeders or size), the maximum number of streams, and freeleech only.

## TV and other devices

Stremio saves installed addons, URL included, in your Stremio account and shows them on every device you sign in to. A TV can only use the addon if it can reach that URL:

- `http://127.0.0.1:…` loads only on the computer running the addon. On a TV it is listed but fails, because there 127.0.0.1 is the TV itself.
- Stremio refuses plain-HTTP addons anywhere but 127.0.0.1, so `http://192.168.x.x:…` is rejected.
- `-https-addr 0.0.0.0:58831` adds an HTTPS listener at `https://192-168-x-x.local-ip.medicmobile.org:58831`. That name resolves to the computer's LAN address, and the certificate is a valid Let's Encrypt wildcard published by local-ip.medicmobile.org and refreshed daily. Install with **Install for all devices**: the URL works on TVs, phones and the computer itself, and video goes straight over your LAN.

Requirements:
- The computer running the addon is on, and the TV is on the same network (not a guest network or one with client isolation).
- The firewall allows inbound connections to the addon.
- Your router's DNS does not block names that resolve to private addresses ("DNS rebinding protection"). If it does, allow `local-ip.medicmobile.org`, or set the TV's DNS to 1.1.1.1.
- Give the computer a fixed LAN address (a DHCP reservation in the router): the address is part of the URL Stremio saves.

The certificate's private key is public by design. It satisfies Stremio's HTTPS check; it does not protect against someone on your own network.

## Run as a Windows service

From an elevated PowerShell in the extracted release folder, or in a clone after building `stremio-filelist.exe`:

```powershell
powershell -ExecutionPolicy Bypass -File scripts\install-service.ps1
```

The script asks which drive to keep downloads on (or pass `-DataDir`). It copies the build to `Program Files\stremio-filelist` and allows it through the firewall on private networks. It then registers the `stremio-filelist` service: it runs as LocalService with write access only to the data directory, starts automatically once boot settles, and restarts after failures. Addon flags go in `-Flags` (default: `-https-addr 0.0.0.0:58831`); since that is an array, run the script with `& .\scripts\install-service.ps1 -Flags @(...)` from PowerShell rather than through `-File`.

### After installing

The service is already running when the script finishes, and it starts by itself after every reboot.

- **Configure and install in Stremio:** open http://127.0.0.1:58830/configure on this computer and follow steps 3–4 of the [Quick start](#quick-start).
- **Log:** `<data dir>\stremio-filelist.log`, for example `D:\stremio-filelist\stremio-filelist.log`. After each start it contains an `addon ready` line with the configure address and the LAN HTTPS address (`lan=https://…`) that other devices use. Check it first when something does not work.
- **Manage it:**

  ```powershell
  Get-Service stremio-filelist       # status
  Restart-Service stremio-filelist
  Stop-Service stremio-filelist
  Start-Service stremio-filelist
  ```
- **Update or change flags:** extract the new release (or rebuild), then run its install script again, with `-Flags` for the flags. It stops the service, replaces the program, re-registers and restarts it. The service does not read a `.env` file: settings go in its flags.
- **Uninstall** (elevated PowerShell):

  ```powershell
  Stop-Service stremio-filelist
  & "$env:ProgramFiles\stremio-filelist\stremio-filelist.exe" service uninstall
  Remove-NetFirewallRule -DisplayName "Stremio FileList addon"
  Remove-Item "$env:ProgramFiles\stremio-filelist" -Recurse
  ```
  Then delete the data directory if you no longer want the cache and downloads.

Stopping the service, or shutting Windows down, shuts the addon down cleanly: every torrent is dropped, and the addon waits up to 10 s for the trackers to receive the `stopped` announce with the final totals. `stremio-filelist service install [flags]` / `service uninstall` registers or removes the service directly.

On Linux and macOS, run the binary under systemd, launchd or similar. It shuts down the same way on SIGINT/SIGTERM.

## Settings

Every setting is a flag with an environment-variable fallback; variables can also go in a `.env` file in the working directory (see `.env.example`).

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `-username` | `FILELIST_USERNAME` | | FileList user for installs whose config has none |
| `-passkey` | `FILELIST_PASSKEY` | | FileList passkey for installs whose config has none |
| `-addr` | `ADDR` | `127.0.0.1:58830` | addon HTTP address |
| `-https-addr` | `HTTPS_ADDR` | off | LAN HTTPS listener for TVs and phones, e.g. `0.0.0.0:58831` |
| `-lan-ip` | `LAN_IP` | detected | LAN IPv4 address put in the HTTPS URL |
| `-public-url` | `PUBLIC_URL` | host of the request | base URL written into stream links |
| `-data-dir` | `DATA_DIR` | user cache dir`/stremio-filelist` | `torrents/` cache and `downloads/` |
| `-keep-files` | `KEEP_FILES` | `false` | keep downloaded data after a torrent is removed |
| `-seed-time` | `SEED_TIME` | `3h` | keep seeding after the last stream closes; values below `3h` are rejected |
| `-torrent-port` | `TORRENT_PORT` | `42069` | BitTorrent port (forward it for better connectability) |
| `-download-limit` / `-upload-limit` | `DOWNLOAD_LIMIT` / `UPLOAD_LIMIT` | `0` | bytes per second, e.g. `20MB`; `0` = unlimited |
| `-max-conns` | `MAX_CONNS` | `50` | peer connections per torrent |
| `-readahead` | `READAHEAD` | `32MB` | data prioritised ahead of the playback position |
| `-movie-categories` | `MOVIE_CATEGORIES` | `1,4,6,19,20,26` | movie categories when the form picks none |
| `-series-categories` | `SERIES_CATEGORIES` | `21,23,27` | series categories when the form picks none |
| `-max-torrents` | `MAX_TORRENTS` | `30` | best-seeded results whose file list is read per request |
| `-search-ttl` | `SEARCH_TTL` | `30m` | reuse search results (the API allows 150 calls per hour) |
| `-peer-id-prefix` | `TORRENT_PEER_ID_PREFIX` | anacrolix (`-GT0003-`) | peer ID prefix sent to trackers and peers |
| `-user-agent` | `TORRENT_USER_AGENT` | anacrolix | User-Agent of tracker announces and client name sent to peers |
| `-log-level` | `LOG_LEVEL` | `info` | `info` logs every request, opened streams, tracker announces (refusals as warnings) and, every 30 s, peers and speed of torrents being watched; `debug` adds seeding torrents and torrent client logs |
| `-log-file` | `LOG_FILE` | stderr | append logs to this file |

`GET /stats` lists active torrents with progress, transfer totals, peers and open streams.

## Private tracker notes

- **Client whitelist.** FileList only talks to BitTorrent clients on its whitelist and recognises them by peer ID and User-Agent. anacrolix/torrent is not on it, so with the default identity the tracker answers *"Your client is not on the whitelist!"* and streams get no peers. `-peer-id-prefix` / `-user-agent` change the identity sent. Whether presenting the addon as another client is acceptable is between you and FileList's rules; your account is at stake.
- **Ratio and hit-and-run.** Streaming downloads like any other client and counts against your account. Every torrent keeps seeding for `SEED_TIME` (at least 3 hours) after playback while the addon runs, and **Freeleech only** limits listings to torrents whose download doesn't count.
- **Passkey.** With server credentials and an empty form, URLs carry only FileList torrent IDs. Credentials typed into the form become part of the addon and stream URLs. Cached `.torrent` files contain the passkey in their announce URL.
- **LAN access.** With `-https-addr`, anyone on your network can use the addon, including the server's FileList credentials if it was started with them.

## Development

```sh
go test ./...
```

The end-to-end test installs through a configured URL against a server without credentials. It then seeds a private season pack from a second local torrent client and serves it through a fake FileList API. It checks the episode and subtitle chosen, streams the file with HTTP range requests, and checks the data is deleted after `SEED_TIME`. Other tests cover sparse allocation, `stopped` announces on shutdown, the FileList client, and the release-name heuristics.

| Package | |
|---|---|
| `internal/filelist` | FileList API client, search cache, `.torrent` cache |
| `internal/engine` | torrent client: open/release, seeding window, sparse storage, shutdown |
| `internal/addon` | Stremio manifest, stream and play routes, configure page |
| `internal/media` | quality, season/episode matching, file types |
| `internal/lancert` | LAN HTTPS certificate from local-ip.medicmobile.org |

### CI and releases

`.github/workflows/ci.yml` runs on every push and pull request. It checks formatting, then runs `go vet`, the tests and a build on Linux, Windows and macOS. When a push to `main` passes, the `release` job builds the archives with `scripts/build-release.sh` and publishes them as GitHub release `v0.1.<run number>`, with notes listing the commits since the previous release. Pull requests and other branches are tested but never released.

So every merge to `main` ships: keep `main` releasable, and work on branches. To build the same archives locally (needs `zip`, `tar` and `sha256sum`):

```sh
bash scripts/build-release.sh 0.1.0-local   # writes dist/
```

The version is set at build time with `-ldflags "-X github.com/PunkS7yle/stremio-filelist/internal/addon.Version=…"`; plain builds report `0.0.0-dev`.

## Credits

- [nyakaspeter/stremio-torrent-stream](https://github.com/nyakaspeter/stremio-torrent-stream), whose design (stream listing, episode matching, local streaming server) this addon follows.
- [ikevin127/filelist-app](https://github.com/ikevin127/filelist-app) for documenting the FileList API.
- [anacrolix/torrent](https://github.com/anacrolix/torrent) and [local-ip.medicmobile.org](https://local-ip.medicmobile.org).

## License

[MIT](LICENSE)
