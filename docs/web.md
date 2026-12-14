---
layout: page
title: Web console
description: Setup and quick-start guide for the standalone browser-based GopherTrunk operator console — runs on any laptop, tablet, or phone over a LAN
nav_group: Operate
---

# Web console

GopherTrunk ships a full browser-based operator console alongside the
TUI. Two delivery paths:

- **Embedded.** When the daemon binary was linked against the built
  SPA, the daemon hosts the console at the HTTP API's `/` (no
  separate static server). Run `gophertrunk -web` (or pick `[2] Web`
  from the launcher menu) and your default browser opens against the
  daemon URL automatically.
- **Standalone static bundle.** A pure HTML / CSS / JS folder that
  works without the embedded build. Open `index.html` in any modern
  browser, point it at a running daemon's URL on the connect screen,
  and operate. Useful when you don't want to (re)build the daemon
  binary alongside the SPA.

Every Bubbletea TUI panel has a browser counterpart, plus a few
browser-only panels (e.g. Radio IDs, Import):

| Panel       | What it does                                                    |
| ----------- | --------------------------------------------------------------- |
| Dashboard   | Live WebSocket event feed, audio cockpit with PCM-over-WAV playback |
| Active      | Active-call list with live elapsed ticker + end-call mutation   |
| History     | Filterable call-log explorer with previous / next and auto-play-next playback + retention-sweep mutation |
| Systems     | Trunked-system browser with detail modal                        |
| Talkgroups  | Sortable / filterable list with scan / lockout / priority edits |
| Radio IDs   | Per-RID browser merging the operator alias catalogue with the live affiliation tracker; detail modal with last 50 calls per radio; alias / watch / lockout / priority edits |
| Devices     | SDR pool inspector (live attach / detach)                       |
| Events      | Live ring-buffer viewer (filter / pause / JSON expansion)       |
| Tones       | `tone.alert` feed with per-device reset                         |
| Metrics     | Curated `gophertrunk_*` Prometheus tiles + Chart.js trend       |
| Scanner     | CC hunter, conventional channels, manual VFO tune, scan_mode    |
| Settings    | Theme (dark / monochrome / light / high-contrast), density, write-mode toggle, **live config editing** (PATCH /api/v1/settings) |
| Import      | Upload PDFs / CSV bundles, preview, commit into config.yaml     |

The headline scenario: run the daemon on a Raspberry Pi (or any host
with the RTL-SDR attached), then operate from a laptop, tablet, or
phone anywhere on the LAN.

## Quick path: `gophertrunk -web`

When the daemon binary was built with the SPA embedded (the default
in release builds), the launcher's `-web` flag wires everything up
for you:

```sh
gophertrunk -config config.yaml -web
```

The daemon binds the HTTP API, registers the SPA at `/`, and opens
your default browser at the daemon URL. Same flow when you run
`gophertrunk` with no flags and pick `[2] Web` from the interactive
launcher menu (see [`launcher.md`]({{ '/launcher.html' | relative_url }})).

The daemon also serves the auxiliary consoles alongside the operator
console, each on its own path, so they are reachable from the main
console's nav (**System** group) and cross-linked in each console's
header: the **Config Builder** at `/config/`, **Signal Lab** at
`/siglab/`, **RF Scope** at `/rfscope/`, and — in a `-tags cryptolab`
build — **Crypto Lab** at `/cryptolab/`. Each link only appears once
the daemon actually mounts that console (advertised via
`GET /api/v1/runtime`). The standalone `gophertrunk <console> serve`
commands still serve each console on its own port for offline use.

On a headless host (SSH session, no `$DISPLAY`) the launcher prints
the URL + a hint instead of trying to launch a browser, so a remote
operator can open the URL from their laptop.

If you're building the daemon yourself, use **`make dist`** — it
runs `make web-build` and `make build` in the right order so the
`//go:embed all:dist` snapshot in `web/embed.go` picks up a real
bundle and the daemon serves the SPA at `/`. Plain `make build`
(or a bare `go build`) skips the SPA build, so the embed contains
only the `.gitkeep` sentinel and the daemon answers a helpful 404
at `/` explaining the fix. The REST and WebSocket APIs work
normally in both cases — only the embedded SPA differs. The
launcher's standalone-bundle fallback (below) also still works.

## 1. Get the bundle

The daemon serves the consoles itself from a copy built into the
binary, so this standalone bundle is only needed to open a console from
disk or host it on another web server. It ships as a sibling directory
inside the Linux and macOS release archives, the same archive that
contains the `gophertrunk` binary:

```
gophertrunk-<version>-<os>-<arch>/
├── gophertrunk              # the daemon / CLI binary
├── gophertrunk-web/         # standalone web consoles
│   ├── index.html           # standard operator console
│   ├── assets/…             # bundled React / Tailwind / Chart.js
│   ├── favicon.svg
│   ├── manifest.webmanifest
│   ├── sw.js                # PWA service worker
│   ├── siglab/              # Signal Lab (offline signal analysis) console
│   ├── rfscope/             # RF Scope (protocol-agnostic RF analysis) console
│   └── configbuilder/       # Config Builder / editor console
├── config.example.yaml
└── samples/…
```

Download the matching release archive from the
**[Downloads page]({{ '/downloads.html' | relative_url }})** and unpack
it. That's the only file you need on the device that will run the
browser; nothing else is installed.

> **Windows portable ZIP:** the `.zip` does not carry this folder (from
> the release after v1.5.0; Microsoft Defender removed a `.zip` that did,
> [#1460](https://github.com/MattCheramie/GopherTrunk/issues/1460)).
> Download `gophertrunk-<version>-web-consoles.zip` from the releases
> page for the same tree.
>
> **Windows installer:** Setup copies this same tree into the `web\`
> subfolder of your chosen data folder (default
> `%USERPROFILE%\Documents\GopherTrunk\web`), and adds Start Menu
> shortcuts for all three consoles. The paths below that say
> `gophertrunk-web/` map to `…\GopherTrunk\web\` on an installed
> Windows box.

## 2. Configure the daemon for browser access

Two daemon-side knobs control browser access — both already on the
existing `api:` block in `config.yaml`. Edit your `config.yaml`:

```yaml
api:
  # Bind 0.0.0.0 so a laptop on the same network can reach the daemon.
  # Use a specific LAN address like 192.168.1.42 if you prefer.
  http_addr: "0.0.0.0:8080"

  # Browsers send a different Origin than the daemon's bind address,
  # so the daemon needs an explicit allow-list. Choose ONE of:
  cors:
    allowed_origins:
      - "null"                      # SPA opened via file:// (most common)
      # - "http://192.168.1.7:9000" # SPA hosted by a static web server on the laptop
      # - "*"                        # any origin (loopback-only daemons; not for public binds)

  # Require a bearer token when the daemon binds to a non-loopback
  # interface. The SPA prompts for the token on the connect screen.
  auth:
    mode: "required"
    token_file: "/etc/gophertrunk/api-token"
```

Restart the daemon for the changes to take effect:

```bash
./gophertrunk run -config config.yaml
```

> **Why CORS?** The SPA is loaded from a different origin than the
> daemon (either `file://` or whatever static host you use), so the
> browser performs a CORS preflight on every request. `"null"`
> covers the `file://` case; explicit URLs cover the rest.

## 3. Open the SPA

### On the same machine as the daemon

Double-click `gophertrunk-web/index.html` to open it in your default
browser. On the connect screen enter:

- **Server URL:** `http://127.0.0.1:8080`
- **Bearer token:** the contents of your `token_file` (or empty if
  `auth.mode: disabled`)
- **Remember on this device:** check it if you want the token to
  survive a browser restart (it lands in `localStorage` instead of
  `sessionStorage`).

### From a laptop, tablet, or phone on the same LAN

This is the canonical "headless Pi, operate from the couch"
scenario.

1. On the host running the daemon, set `api.http_addr: "0.0.0.0:8080"`
   (or a specific LAN IP) and restart.
2. Copy `gophertrunk-web/` to the device that will run the browser —
   USB stick, `scp`, or just unpack the same release archive on that
   device.
3. Double-click `gophertrunk-web/index.html`. On the connect screen
   enter the daemon's URL (e.g. `http://192.168.1.42:8080`) and
   the bearer token.

The browser remembers the URL across visits.

### Hosted by a static web server (optional)

If you'd rather serve the SPA over HTTP than open `file://`, point
any static-file HTTP server at `gophertrunk-web/`:

```bash
# Quick and dirty — any laptop with Python
cd gophertrunk-web/
python3 -m http.server 9000
```

```bash
# Caddy one-liner
caddy file-server --root gophertrunk-web --listen :9000
```

Then add the server's origin to the daemon's CORS list:

```yaml
api:
  cors:
    allowed_origins:
      - "http://192.168.1.7:9000"
```

Open `http://192.168.1.7:9000/` in any browser on the network and
follow the connect-screen flow as above.

### Behind a reverse proxy, under a path (optional)

The console does not have to sit at the root of a host name. It works
out where it is mounted from the address of its own page, so
`https://host.example/sdr-scanner/1/` behaves like
`https://host.example/`, and several daemons can share one host name,
each under its own path. Nothing is set in GopherTrunk for this: there
is no base-path option, in the daemon or in the bundle.

Open the path **with its trailing slash** (`/sdr-scanner/1/`), or have
the proxy redirect to it as the examples do. The browser loads the
console's files relative to the page address; without the slash it
looks for them one level up.

**Layout 1: forward the whole path to the daemon.** This is the simpler
one. The daemon serves the console itself (an embedded build, see
[Quick path](#quick-path-gophertrunk--web)) with the API and the other
consoles below it, and the proxy removes the prefix before forwarding.

nginx:

```nginx
# In the http { } block.
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl;
    server_name host.example;
    # ssl_certificate / ssl_certificate_key ...

    location = /sdr-scanner/1 { return 301 /sdr-scanner/1/; }

    location /sdr-scanner/1/ {
        # The trailing slash on the address removes the prefix.
        proxy_pass http://127.0.0.1:8080/;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        # The live event, spectrum and scope streams are WebSockets.
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        # The event stream and live audio must not be buffered or cut off.
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
}
```

Caddy (`handle_path` removes the prefix; WebSockets need nothing
extra):

```
host.example {
    redir /sdr-scanner/1 /sdr-scanner/1/
    handle_path /sdr-scanner/1/* {
        reverse_proxy 127.0.0.1:8080
    }
}
```

A second daemon is a second block with its own path
(`/sdr-scanner/2/`) and its own address.

**Layout 2: serve the bundle as files and forward only the API.** The
proxy serves the `gophertrunk-web/` folder under the path and forwards
`<path>/api/` to the daemon's `/api/`. One copy of the bundle can back
every mount. Forward `<path>/metrics` as well for the Metrics panel.

Apache 2.4.47 or later (`mod_proxy`, `mod_proxy_http`):

```apache
Alias /sdr-scanner/1/ /var/www/gophertrunk-web/
<Directory /var/www/gophertrunk-web/>
    Require all granted
</Directory>

ProxyPass        /sdr-scanner/1/api/ http://scanner1:8080/api/ upgrade=websocket
ProxyPassReverse /sdr-scanner/1/api/ http://scanner1:8080/api/
ProxyPass        /sdr-scanner/1/metrics http://scanner1:8080/metrics
```

nginx, inside the same `server { }` block as above:

```nginx
location /sdr-scanner/1/ {
    alias /var/www/gophertrunk-web/;
    index index.html;
}
location /sdr-scanner/1/api/ {
    proxy_pass http://scanner1:8080/api/;
    proxy_http_version 1.1;
    proxy_set_header Host $host;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $connection_upgrade;
    proxy_buffering off;
    proxy_read_timeout 1h;
}
location = /sdr-scanner/1/metrics {
    proxy_pass http://scanner1:8080/metrics;
}
```

In this layout a console that is a folder of the bundle opens from
that folder and uses the same `<path>/api/`: Signal Lab from
`siglab/`. The Config Builder link goes to `<path>/config/`, which the
bundle does not have (its folder there is `configbuilder/`), and the
same is true of any other console the daemon offers that your bundle
has no folder for. Forward those paths to the daemon as well
(`<path>/config/` to its `/config/`), or use layout 1.

Things that hold for both layouts:

- **First visit.** The connect screen comes up with the mount's own
  address filled in (`https://host.example/sdr-scanner/1`). Press
  Connect.
- **One connection per mount.** The browser keeps the server address
  and the token separately for each path, so `/sdr-scanner/1/` and
  `/sdr-scanner/2/` stay on their own daemons. Theme and the other
  display preferences are shared by every mount on the host name.
- **Authentication.** The daemon sees a proxied request as coming from
  the proxy. On the same machine that is loopback, which
  `auth.mode: auto` lets through without a token, so the proxy has to
  do the authenticating (or set `auth.mode: required`); see
  [Hardening]({{ '/hardening.html#api-authentication' | relative_url }}).
  Basic auth at the proxy and a daemon token cannot be combined: both
  travel in the `Authorization` header.
- **CORS.** Page and API share an origin, so the requests need no
  `api.cors` entry. If `api.cors.allowed_origins` is set, add the
  public origin (`https://host.example`) to it: the WebSocket streams
  are checked against that list.
- **A console started on its own** (`gophertrunk config serve`,
  `siglab serve`, `rfscope serve`, `cryptolab serve`) can sit under a
  path as well, with one exception: a path that ends in the console's
  own name (`/config/`, `/configbuilder/`, `/siglab/`, `/rfscope/`,
  `/cryptolab/`). That address is where a daemon one level up would
  serve the console, so the console looks for the API one level up.
  Use any other path.

## 4. Install as a phone app (optional)

The SPA is a Progressive Web App. After connecting once:

- **Android (Chrome / Edge):** An "Install GopherTrunk" banner
  appears once the service worker registers — accept it. Or use the
  browser menu → "Install app".
- **iOS (Safari):** Open the SPA in Safari, tap the Share button,
  then "Add to Home Screen". iOS launches the installed app full-
  screen with a dedicated icon.
- **Desktop Chrome / Edge:** Click the install icon in the address
  bar (right side, looks like a small monitor) to install as a
  desktop app.

The installed PWA still talks to whichever daemon URL you set on the
connect screen — installation doesn't change the API target. Audio
playback works on both platforms after a one-time "Tap to enable
audio" gesture (required by iOS / Android autoplay rules).

## Quick reference

### Connect screen field map

| Field                    | What to enter                                                    |
| ------------------------ | ---------------------------------------------------------------- |
| Server URL               | `http://<host>:<port>`, e.g. `http://192.168.1.42:8080`          |
| Bearer token             | Contents of `api.auth.token_file` — leave empty if auth is `disabled` |
| Remember on this device  | Move the token from `sessionStorage` → `localStorage` so it survives browser restart |

### Shareable one-click link

The SPA accepts pre-filled credentials via a URL hash:

```
index.html#server=http://192.168.1.42:8080&token=<your-token>
```

Bookmark or share that link (with appropriate care for the token).
The SPA stores the values in browser storage on first load so the
hash isn't needed again.

### Write mode

Mutation controls (end-call, talkgroup edits, scanner hold / resume
/ retune / manual-tune, retention sweep, tone-detector reset) are
hidden by default. To unlock them:

1. Open **Settings**.
2. Tick **Allow mutations from this browser**.
3. If the daemon's `/api/v1/mutations` endpoint reports
   `allow_mutations: false`, the toggle is informational only — fix
   `api.auth.mode` or the trusted-networks list (see
   **[Hardening]({{ '/hardening.html#api-authentication' | relative_url }})**) to actually permit writes.

The browser remembers the write-mode flag locally. Destructive
mutations (end-call, channel lockout, retune, retention sweep)
always prompt for confirmation before firing.

### Audio playback

The audio cockpit lives at the top of the Dashboard:

- **Volume slider** → this browser's playback level, 0–400 %,
  remembered on this device. 100 % is the level the daemon sends;
  above that a peak limiter keeps loud calls from clipping. It does
  not change the daemon's `audio.volume`. To raise one quiet
  scan-list channel at the source (recordings included), set that
  channel's `audio_gain_db`.
- **Mute toggle** → `PATCH /api/v1/audio { muted }`
- **Record toggle** → `PATCH /api/v1/audio { recording_enabled }`.
  The button shows the daemon's state (red = recording on, grey =
  off, no files written) and is disabled until that state has loaded,
  so a click can never guess.
- **Status** → the call being played (`TG …`), `waiting for a call`,
  or `no decoded audio yet` when the daemon reports it has decoded no
  voice since it started (`stream_samples_total: 0` on
  `GET /api/v1/audio`): nothing to play and nothing to record, so look
  at the control-channel lock and the voice SDR, not the player.
- **Tap to enable** → required once per session on iOS / Android
  per the autoplay rules; the SPA shows a one-shot prompt.

The browser streams live PCM from
`GET /api/v1/audio/stream` — a continuous open-ended WAV body, no
JavaScript decoding required. Reads are unauthenticated by default;
authenticate them by binding the daemon to a trusted network or
requiring TLS + token via your reverse proxy.

Other players can open the same URL, for example
`vlc http://127.0.0.1:8080/api/v1/audio/stream`, `mpv` or `ffplay` with
the same address. `?device=<serial>` and `?talkgroup=<id>` restrict the
stream to one SDR or one talkgroup; add `?system=<name>` when two systems
use the talkgroup's number, or the stream carries it from every system. A conventional channel is a talkgroup
here too: take its ID from `talkgroup_id` in `GET /api/v1/scanner`
(`conventional.channels[]` for the scan list, `conventional.wideband_channels[]`
for a wideband SDR's channels). Do not work it out from a scan-list
channel's `index`: that is its place in the status list, which is not its
place in `scanner.conventional` once the list is split across SDRs. What to
expect:

- **The stream is live.** It has no length and you cannot seek in it.
- **It carries nothing between calls**, so a player shows no progress on
  a quiet system. `?keepalive=1` changes that: between calls the stream
  carries a very quiet sub-bass waveform (peak about −69 dBFS, nearly all
  of it below 50 Hz) in real time. It is written to that one response
  only, never to recordings or other listeners.
- **A player buffers before it starts**, and then plays that far behind
  the air. On a steady test tone VLC 3.0 started after about 7 seconds
  and Chromium's `<audio>` element after about 14. On a desktop the
  console's own player reads the PCM directly instead of using a media
  element.

The Spectrum panel has a second stream of its own. Its **Listen** row plays
one frequency inside the span an SDR is already receiving, through
`GET /api/v1/spectrum/listen?device=<serial>&freq_hz=<Hz>&mode=nfm|wfm|am|usb|lsb`:
the same open-ended WAV form, demodulated on request rather than taken from
a decoded call. See [Spectrum waterfall](spectrum.html#listen).

#### Listening on an Android phone

On Android the console plays the live stream through an `<audio>`
element with `?keepalive=1` (#1417). A media element is an OS media
session; the desktop player's Web Audio graph is not, and the browser
suspends it when the phone locks. So:

- the media notification appears when you enable audio, and stays
  while the phone is locked or its screen is off, between calls too;
- waking the phone finds the stream still playing;
- the notification's controls work: **Pause** stops the stream and
  leaves a paused notification, **Play** starts it again, **Stop** turns
  audio off like the ■ button.

If something else pauses the stream (a phone call, or another app
starting to play), the console shows **Tap to enable audio** again
instead of a player that looks like it is playing; tap it, or press Play
on the notification, to resume.

Two limits. The volume slider stops at 100 % on this player (the
desktop player's boost above 100 % needs Web Audio). And a daemon that
requires a token keeps the Web Audio player, because a media element
cannot send the token: on such a setup the stream still stops when the
phone locks. iOS also keeps Web Audio for now; the `<audio>` path has
not been tried there.

### Tabs

Bottom-nav on phones, top-tab strip on desktop:

```
Dashboard · Active · Scanner · Settings              (always visible)
Systems · Talkgroups · Radio IDs · History ·
  Events · Tones · Metrics · Devices                 (desktop overflow row)
```

On phones the overflow row is reachable via the hamburger menu in
the bottom nav. Keyboard shortcuts are not yet wired (a follow-up
PR will add the TUI's command palette + jump-to-panel hotkeys).

## Troubleshooting

| Symptom                                                | Likely cause + fix                                                                                            |
| ------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------- |
| "Failed to fetch" on the connect screen                | Daemon not reachable. Confirm `gophertrunk run` is up and the URL is right (`curl http://<url>/api/v1/health`).        |
| Browser console shows "CORS preflight rejected"        | The daemon hasn't allow-listed your SPA's origin. Add it under `api.cors.allowed_origins` and restart.        |
| 401 on every request                                   | Wrong bearer token. Re-check `api.auth.token_file` contents and re-enter on the connect screen.               |
| Connect succeeds but no events / no audio              | The WebSocket couldn't upgrade. If you're behind a reverse proxy, confirm it forwards `Upgrade` / `Connection` headers. |
| Blank page under a reverse-proxy path                  | The address lacks its trailing slash, so the browser asks for the console's files one level up. Open `/sdr-scanner/1/`, or add the redirect from [Behind a reverse proxy, under a path](#behind-a-reverse-proxy-under-a-path-optional). |
| Audio plays for 2 s then stops                         | iOS / Android autoplay block. Tap the "Tap to enable audio" prompt on the Dashboard.                          |
| Mutation buttons are invisible                         | Write mode is off or the daemon rejects mutations. Open **Settings** → tick "Allow mutations".                |
| SPA loads but tabs are stuck on a spinner              | Daemon is reachable but the API rejected the token mid-flight. Open the connect screen and re-enter creds.    |
| PWA install prompt never appears (Android)             | First-load only — clear the site's data in the browser and revisit.                                           |

## Building from source

The web console builds with Vite. The daemon's `Makefile` wraps
the npm scripts:

```bash
make dist           # SPA + daemon — the operator binary that serves / itself
make web-build      # produces web/dist/ — the shipped artifact (consumed by `make dist`)
make web-dev        # Vite dev server on :5173 with proxy to :8080
make web-clean      # removes node_modules/, dist/, dev-dist/
```

Tested with Node.js 20 LTS and npm 10. Older Node versions may work
but aren't in CI. **End users never run Node** — the dev server is
a developer convenience only.

The Vite dev server proxies `/api/*` and `/metrics` to
`http://127.0.0.1:8080`, so the SPA running on `:5173` looks
same-origin to the browser and CORS isn't required during
development.

## See also

- [`web/README.md`](https://github.com/MattCheramie/GopherTrunk/blob/main/web/README.md) — full developer reference + architecture
- [Hardening]({{ '/hardening.html#api-authentication' | relative_url }}) — `api.auth.mode`, `token_file`, trusted networks
- [TUI]({{ '/tui.html' | relative_url }}) — full-screen terminal cockpit alternative
