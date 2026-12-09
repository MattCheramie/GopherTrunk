---
layout: page
title: Hardening & operations
description: API auth, Prometheus, graceful shutdown, Docker, and RTL-SDR pass-through for production deployments
nav_group: Operate
---

# Hardening & operations

Operator playbook for running GopherTrunk in production: API
authentication, Prometheus metrics, graceful shutdown, the Docker
assets, and the RTL-SDR USB pass-through recipe.

## API authentication

> **Default flipped for closed-LAN deployments.** Empty
> `api.auth.mode` now resolves to `disabled` (was `auto`) and an
> empty `api.cors.allowed_origins` permits any origin. The daemon
> logs a loud warning at startup whenever those defaults take effect
> on a non-loopback bind — see the "Hostile networks" section below
> for the recipe to opt back in. Operators on closed networks who
> just want the TUI / SPA to work no longer need any explicit auth
> config.

Every HTTP mutation endpoint (end-call, talkgroup priority/lockout/
scan, retention sweep, tone-detector reset, scanner cockpit, audio
cockpit, manual tune, **settings PATCH**, **import upload/commit**) is
gated by `api.auth` in `config.yaml`.

### Policy modes

- **`disabled` (default — empty `mode` resolves here).** Wide-open
  mutations, no auth. Equivalent to the legacy `allow_mutations: true`
  behaviour; the daemon logs a warning at startup when bound to a
  non-loopback interface. Appropriate for closed-LAN single-host
  setups where the operator already has shell on the box.
- **`auto`.** Require a bearer token on non-loopback binds; bypass
  the check when bound to `127.0.0.1` / `::1`. Reasonable for
  single-host operator boxes — kernel-enforced reachability is a
  peer-cred proxy. The daemon refuses to start in `auto` mode on a
  public bind without a configured token.
- **`required`.** Every mutation request must carry a valid Bearer
  token, even from loopback. Use when the daemon shares a host with
  untrusted users.

### Hostile networks — opt back into the safer posture

```yaml
api:
  http_addr: "0.0.0.0:8080"
  auth:
    mode: "required"             # or "auto" for the loopback bypass
    token_file: "/etc/gophertrunk/api-token"
  cors:
    allowed_origins:
      - "http://laptop.local:5173"   # only your SPA host
  # TLS optional — see docs/tls.md
  tls_cert: "/etc/ssl/gophertrunk.crt"
  tls_key:  "/etc/ssl/gophertrunk.key"
```

### Generating a token

```sh
# 32 bytes of urandom, hex-encoded — 64 ASCII chars.
openssl rand -hex 32 > /etc/gophertrunk/api-token
chmod 600 /etc/gophertrunk/api-token
chown gophertrunk:gophertrunk /etc/gophertrunk/api-token
```

Reference the file from config:

```yaml
api:
  http_addr: "0.0.0.0:8080"
  auth:
    mode: "required"
    token_file: "/etc/gophertrunk/api-token"
```

The daemon re-reads `token_file` on every mutation request, so
rotation is a one-step `openssl rand` + file write — no SIGHUP, no
restart.

### Client usage

```sh
TOKEN=$(cat /etc/gophertrunk/api-token)

# Probe capability first — always open.
curl -sS http://daemon:8080/api/v1/mutations

# Mutation — Authorization header required.
curl -sS -X POST \
     -H "Authorization: Bearer $TOKEN" \
     -H "Content-Type: application/json" \
     -d '{"reason":"manual"}' \
     http://daemon:8080/api/v1/calls/00000001/end
```

`GET /api/v1/mutations` reports `auth_mode` and `can_mutate` (plus a
`allow_mutations` legacy alias) so TUI / scripts can light up
write-side keybindings without probing real endpoints for 401.

### Trusted networks (LAN bypass)

If the daemon binds to a LAN address and you trust everything on that
segment, list the prefix under `auth.trusted_networks` and run in
`auto` mode:

```yaml
api:
  http_addr: "192.168.1.10:8080"
  auth:
    mode: "auto"
    trusted_networks:
      - "192.168.0.0/16"
```

The middleware honours `RemoteAddr` only — `X-Forwarded-For` is
intentionally ignored so the bypass isn't forgeable by a hostile
upstream proxy. If you front the daemon with an authenticating
reverse proxy (nginx, Caddy, Envoy), point its upstream at the daemon
on loopback and let the proxy handle auth; `auth.mode: auto` then
bypasses on the loopback hop. The proxy may serve the daemon under a
path of its host name (`https://host/sdr-scanner/1/`); see
[Behind a reverse proxy, under a path]({{ '/web.html#behind-a-reverse-proxy-under-a-path-optional' | relative_url }})
for nginx, Caddy and Apache examples.

### Migrating from `allow_mutations`

Existing configs with `allow_mutations: true` still work: the daemon
logs a deprecation warning at startup and maps the flag to
`auth.mode: disabled` (the wide-open legacy behaviour). Migrate to
explicit `auth.mode` at the next config edit:

```diff
 api:
   http_addr: "127.0.0.1:8080"
-  allow_mutations: true
+  auth:
+    mode: "auto"      # loopback-bypass; switch to required on public binds
```

## Metrics

GopherTrunk exposes Prometheus metrics on the HTTP API at
`GET /metrics` when the daemon is started with metrics enabled. The
collector lives in [`internal/metrics`](https://github.com/MattCheramie/GopherTrunk/tree/main/internal/metrics).

Series exposed:

| Series                                                          | Type    | Description                                                                                                |
| --------------------------------------------------------------- | ------- | ---------------------------------------------------------------------------------------------------------- |
| `gophertrunk_events_total{kind=...}`                            | counter | Every event observed on the internal bus, by kind                                                          |
| `gophertrunk_calls_started_total{system,protocol,encrypted}`    | counter | Calls started; more reliable rate signal than `_total` when the daemon dies mid-call                       |
| `gophertrunk_calls_total{system,protocol,encrypted,reason}`     | counter | Calls completed, labelled by `Grant` dimensions and `EndReason`                                            |
| `gophertrunk_calls_active{system,protocol}`                     | gauge   | Active calls per system+protocol; use `sum()` for the daemon-wide total                                    |
| `gophertrunk_control_channel_locked{system=...}`                | gauge   | `1` while the named system has its CC locked, `0` otherwise                                                |
| `gophertrunk_control_channel_frequency_hz{system=...}`          | gauge   | Currently-locked CC frequency in Hz; series is deleted on loss                                             |
| `gophertrunk_control_channel_transitions_total{system,event}`   | counter | CC lock/lost transitions (`event` ∈ `locked`,`lost`) — useful for spotting churn under poor SNR            |
| `gophertrunk_sdr_attached{driver,serial,role}`                  | gauge   | Event-driven attach state — `1` per currently-attached SDR                                                 |
| `gophertrunk_sdr_gain_db{driver,serial,role}`                   | gauge   | Configured gain in dB; `NaN` under AGC (pair with `gophertrunk_sdr_gain_auto` to filter)                   |
| `gophertrunk_sdr_gain_auto{driver,serial,role}`                 | gauge   | `1` when the tuner is running AGC, `0` otherwise                                                           |
| `gophertrunk_sdr_ppm{driver,serial,role}`                       | gauge   | Configured frequency-error correction in parts-per-million                                                 |
| `gophertrunk_sdr_bias_tee{driver,serial,role}`                  | gauge   | `1` when the SDR's 5 V bias-tee output is enabled                                                          |
| `gophertrunk_sdr_iq_underruns_total{driver,serial}`             | counter | IQ pipeline drops because a downstream stage was too slow                                                  |
| `gophertrunk_sdr_iq_power_dbfs{system}`                         | gauge   | Mean IQ power on the control SDR (window ≈ 1 s). Idle ≈ -45 dBFS; healthy signal ≈ -25 dBFS; > -3 clips    |
| `gophertrunk_sdr_usb_reconnects_total{driver,serial}`           | counter | Times the USB driver had to re-open a device                                                               |
| `gophertrunk_decode_errors_total{protocol,stage}`               | counter | Decode failures by protocol + stage (e.g. `p25`/`tsbk-crc`)                                                |
| `gophertrunk_tetra_viterbi_corrections{system,channel}`         | histogram | **Opt-in** (`metrics.detailed_fec: true`). Channel bits the TETRA §8.3.1 FEC chain corrected per recovered burst (`channel` ∈ `bsch`,`schhd`); healthy margin p95 ≤ 8, p99 ≤ 12 |
| `gophertrunk_conventional_channels_configured{kind}`            | gauge   | Conventional channels configured; `kind` ∈ `scan` (the sequential scan list), `wideband` (continuous channels on a wideband dongle). Their calls count in `calls_*` under protocol `fm-conv`, `am-conv`, `p25`, … |
| `gophertrunk_conventional_channels_active{kind}`                | gauge   | Conventional channels whose squelch (and tone / NAC / call gate) is open now                               |
| `gophertrunk_conventional_channels_stalled{kind="wideband"}`    | gauge   | Wideband conventional channels whose tap has delivered no IQ for 3 s while the pump should be running: a stopped stream, never a quiet channel |
| `gophertrunk_recordings_completed_total`                        | counter | Recording files finished and announced (`call.complete`)                                                   |
| `gophertrunk_recordings_discarded_total{reason}`                | counter | Recordings dropped instead of announced: `empty` (no audio), `no_speech` (idle frames only), `too_short` (under `recordings.min_duration_ms`), `encrypted` (`recordings.skip_encrypted`) |
| `gophertrunk_recording_errors_total{stage}`                     | counter | Recording file operations that failed: `open`, `write`, `close`, `normalize`, `sidecar`                     |
| `gophertrunk_recordings_truncated_total`                        | counter | Calls finalized on the drain timeout because the voice chain never signalled it had flushed (the file may lack its last frames) |
| `gophertrunk_recordings_partial_total`                          | counter | Recordings announced whose call lost IQ (dropped to a lagging voice tap, or by the SDR driver): the audio has gaps. The `call.complete` event, the `.json` sidecar and `GET /api/v1/recordings` carry the count (`iq_lost_chunks`, `partial`) |
| `gophertrunk_recording_finalize_seconds`                        | histogram | Time to finalize a recording (close, loudness normalize, sidecar) before it is announced — a slow disk shows here |
| `gophertrunk_delivery_sent_total{backend}`                      | counter | Items delivered to an outbound feed: completed calls to the `broadcast:` backends, grants to each grant webhook (`grant_webhook:<name>`) |
| `gophertrunk_delivery_failures_total{backend}`                  | counter | Items a feed gave up on after its retries                                                                  |
| `gophertrunk_delivery_dropped_total`                            | counter | Items dropped before delivery because a bounded delivery queue was full                                    |
| `gophertrunk_delivery_queue_depth`                              | gauge   | Items waiting in the delivery queues                                                                       |
| `gophertrunk_build_info{version}`                               | gauge   | Always `1`; carries the build version as a label                                                           |

### Receiver health, layer by layer (issue #1288 §12)

Each layer of a receiver has its own signal, so a fault can be placed without
mistaking a quiet channel for a broken one:

| Layer | Signal | Healthy reading |
|---|---|---|
| 1. Hardware | `gophertrunk_sdr_attached`, `gophertrunk_sdr_usb_reconnects_total`; `/api/v1/devices` | attached = 1, reconnects flat |
| 2. IQ capture | `gophertrunk_sdr_iq_underruns_total`; a wideband conventional channel's `health` / `last_iq_at` / `iq_drops` in `GET /api/v1/scanner` and `gophertrunk_conventional_channels_stalled` | underruns flat, `health: ok`, stalled = 0 |
| 3. Channel processing | `gophertrunk_decode_errors_total`, `control_channel_locked`; per-call `decode quality` log lines | locked, errors growing slowly if at all |
| 4. RF activity | `gophertrunk_conventional_channels_active`, `calls_active` | anything — zero is a quiet air, not a fault |
| 5. Recording | `gophertrunk_recording_errors_total`, `recordings_truncated_total`, `recordings_partial_total`, `recording_finalize_seconds`, `recordings_discarded_total`; `partial` per file in `GET /api/v1/recordings` | errors, truncations and partials flat; finalize p99 well under a second |
| 6. External delivery | `gophertrunk_delivery_failures_total`, `_dropped_total`, `_queue_depth`; consumers catch up from `GET /api/v1/recordings` | failures and drops flat, queue near 0 |

A wideband conventional channel's `health` never looks at the air: the
channelizer emits noise IQ on a channel nobody is using, so only a stream that
stopped reads `stalled`. `suspended` means the dongle is lent to a
control-channel hunt and resumes on its own; `no_iq` is the moment after
start-up before the first chunk. The web Scanner page and the TUI flag a
non-`ok` tap next to the channel.

The bus-driven counters and gauges (`events_total`, `calls_started_total`,
`calls_total`, `calls_active`, `control_channel_locked`,
`control_channel_frequency_hz`, `control_channel_transitions_total`)
update automatically as the trunking engine fires events. Subsystems
push `iq_underruns_total`, `usb_reconnects_total`, `decode_errors_total`,
and the event-driven `sdr_attached` gauge via `Metrics.RecordIQUnderrun`,
`RecordUSBReconnect`, `RecordDecodeError`, and `SetSDRAttached`. The
per-device tuning gauges (`sdr_gain_db`, `sdr_gain_auto`, `sdr_ppm`,
`sdr_bias_tee`) come from a scrape-time snapshot collector that reads
`sdr.Pool.Snapshot()` on every `/metrics` request, so the values always
reflect live pool state.

## Graceful shutdown

The daemon (`cmd/gophertrunk run`) installs a `signal.NotifyContext`
for `SIGINT` / `SIGTERM`. Each long-lived component (`api.Server`,
`metrics.Metrics`, `storage.CallLog`, `trunking.Engine`) accepts a
context and a `Close()` method, so the shutdown sequence is:

1. Signal cancels the root context.
2. Each component returns from `Run` / cleans up its bus subscription.
3. The engine drains active calls — every active `ActiveCall` gets a
   final `events.KindCallEnd` with `EndReasonNormal` so the call log
   captures it before the database closes.

The pre-built `engine.Engine.shutdown()` already implements step 3;
the wiring for steps 1-2 lives in `cmd/gophertrunk` (and lands in
the demod-pipeline composer follow-up).

### Connection-drain window

The HTTP server's `Shutdown` ctx is bounded at 30 s (was 5 s before).
The window covers in-flight SSE / WebSocket / per-call audio-stream
subscribers — those connections see a clean close instead of being
torn down mid-frame on a daemon restart. Static REST requests
complete in milliseconds either way; the extra headroom only
matters for streaming endpoints. gRPC uses
`grpc.Server.GracefulStop()`, which waits for every in-flight RPC
(including `AudioService.StreamAudio` subscribers) to finish or
voluntarily close.

## Transport encryption (TLS)

Both the HTTP API (REST + SSE + WebSocket) and the gRPC server
support optional TLS. Plain TCP stays the default — bearer-token
auth in `api.auth` is sufficient for loopback / trusted-LAN
deployments and TLS adds operational overhead (cert rotation, CA
choice). Public-bind operators should enable TLS.

Wire up by adding two paths to `api` in `config.yaml`:

```yaml
api:
  http_addr: ":8080"
  grpc_addr: ":50051"
  tls_cert: "/etc/gophertrunk/tls/cert.pem"
  tls_key:  "/etc/gophertrunk/tls/key.pem"
```

Both keys must be set together — setting one without the other is
a config error the daemon refuses to start with rather than
silently falling back to plain HTTP. The same cert / key pair
is used for both the HTTP and gRPC listeners. Generate a real
cert with `certbot`, your CA's tooling, or for testing:

```sh
openssl req -x509 -newkey rsa:2048 -nodes -days 365 \
    -keyout /etc/gophertrunk/tls/key.pem \
    -out    /etc/gophertrunk/tls/cert.pem \
    -subj "/CN=gophertrunk.example.com" \
    -addext "subjectAltName=DNS:gophertrunk.example.com,IP:10.0.0.1"
```

Cert rotation requires a daemon restart — `internal/api/server.go`'s
`ServeTLS` reads both files at start-up. SIGHUP / auto-reload is a
follow-up.

Once TLS is up, clients use `https://` and `grpc+tls://`:

```sh
curl --cacert /etc/gophertrunk/tls/cert.pem \
     -H "Authorization: Bearer $TOKEN" \
     https://gophertrunk.example.com:8080/api/v1/health

grpcurl -cacert /etc/gophertrunk/tls/cert.pem \
        gophertrunk.example.com:50051 \
        gophertrunk.v1.AudioService/StreamAudio
```

## Health endpoint diagnostics

`GET /api/v1/health` returns a JSON body shaped like:

```json
{
  "status":              "ok",
  "now":                 "2026-05-13T19:00:00Z",
  "version":             "v1.2.3",
  "pool_attached_count": 2,
  "active_calls":        1,
  "db_connected":        true,
  "metrics_enabled":     true,
  "auth_mode":           "auto"
}
```

The endpoint is always open (no token required) so liveness /
readiness probes can hit it from outside the auth boundary. Every
field beyond `status` and `now` is best-effort — a daemon
configured without a particular collaborator (no SDR pool, no
engine, no history DB) just reports the corresponding field at its
zero value rather than failing the request.

Suggested probe semantics:

| Probe type | Condition |
| --- | --- |
| Liveness | HTTP 200 + body decodes |
| Readiness | `status == "ok"` AND `pool_attached_count >= 1` AND `db_connected == true` |

The two-field readiness check distinguishes "the daemon process
is up" from "the daemon process is actually doing work" so
orchestrators (k8s, Nomad) can roll deployments cleanly.

## Timeouts and keep-alive

| Knob | Value | What it bounds |
| --- | --- | --- |
| `http.Server.ReadHeaderTimeout` | 10 s | Slowloris-style header send delays |
| `http.Server.ReadTimeout` | 30 s | Total request-read time (bounds slow uploads) |
| `http.Server.WriteTimeout` | 30 s | Per-request write window for non-streaming handlers; **disabled per-request** for SSE (`/api/v1/events`) and audio-streaming endpoints via `http.ResponseController.SetWriteDeadline(time.Time{})`; not enforced after WebSocket Upgrade hijacks the connection |
| `http.Server.IdleTimeout` | 120 s | Idle keep-alive socket lifetime |
| `grpc.KeepaliveParams.Time` | 30 s | Server pings idle clients after this much inactivity |
| `grpc.KeepaliveParams.Timeout` | 10 s | Server waits this long for a ping ack before closing the connection |
| `grpc.KeepaliveEnforcementPolicy.MinTime` | 5 s | Floors how often clients are allowed to ping the server (anti-flood) |
| `grpc.KeepaliveEnforcementPolicy.PermitWithoutStream` | `true` | Long-lived idle `StreamAudio` subscribers stay open through their keep-alive pings |

The bounds are conservative — every standard REST endpoint
completes in well under 30 s, and live streaming endpoints (SSE,
WebSocket, gRPC `StreamAudio`) opt out of HTTP `WriteTimeout`
explicitly so they aren't torn down mid-frame.

## Docker

The repository ships a multi-stage `Dockerfile`:

```sh
docker build -t gophertrunk:dev .
```

For a single-daemon, single-dongle deployment use the
[`docker-compose.yml`](https://github.com/MattCheramie/GopherTrunk/blob/main/docker-compose.yml) at the repo root. It
bind-mounts `config.yaml`, `recordings/`, and `calls.db` from the
host so data persists across container restarts.

### USB pass-through

RTL-SDR dongles need three things to work inside a container:

1. **Host udev rules** that grant a non-root group access to the
   device node. Place this at `/etc/udev/rules.d/20-rtlsdr.rules`:

   ```
   SUBSYSTEM=="usb", ATTRS{idVendor}=="0bda", ATTRS{idProduct}=="2838", \
       MODE="0660", GROUP="plugdev"
   ```

   Reload with `sudo udevadm control --reload && sudo udevadm trigger`,
   then unplug / replug the dongle.

2. **DVB blacklist** so the kernel doesn't claim the device first:

   ```
   # /etc/modprobe.d/blacklist-dvb_usb_rtl28xxu.conf
   blacklist dvb_usb_rtl28xxu
   ```

3. **Container privileges:**
   - Map the device node into the container with `devices:` in compose
     (or `--device` with `docker run`).
   - Use `group_add:` to put the container's user in the same group
     as the host's udev rule (`plugdev` = GID 46 on Debian; check
     `getent group plugdev`).
   - Add `cap_add: DAC_OVERRIDE` so the non-root user inside the
     container can open the device node.

The provided `docker-compose.yml` does all of this; verify the
`devices:` path matches your `lsusb` output.

## Validation

After `docker compose up -d`, smoke-test:

```sh
curl -s http://localhost:8080/api/v1/health
curl -s http://localhost:8080/api/v1/version
curl -s http://localhost:8080/metrics | grep gophertrunk_build_info
docker exec gophertrunk gophertrunk sdr list
```

The last command should list the dongle by index, serial, tuner type,
and supported gains. If it reports no devices, the udev rules and / or
USB pass-through are misconfigured — check `dmesg` on the host for
DVB driver claims, and `ls -l /dev/bus/usb/...` from inside the
container.

## Integration test

`make integration` boots the wired daemon end-to-end (no real SDR),
publishes a synthetic call grant on the events bus, and asserts every
component agrees: the call appears in the SQLite history, a `.wav`
lands under `<recordings>/<system>/<talkgroup>/`, `/metrics` reflects
`gophertrunk_calls_active 1`, and `CallEnd` ticks
`gophertrunk_calls_total{reason="normal"}`. The target runs on every
CI build alongside the unit tests.

A live-IQ replay variant (replay a recorded `.cfile` through the
real SDR mock + protocol decoders + composer chain and diff the
resulting event totals against a golden manifest) is future work —
it needs live grant publication from the protocol decoders, which is
gated on the channel-coding pieces still in flight (P25 trellis +
TSBK interleaver, DMR slot-type Hamming(20,8), NXDN SACCH FEC).
