---
layout: page
title: Windows install
description: Five-minute path from a fresh download to a working gophertrunk sdr list on Windows 11
nav_group: Install
hide_ctas: true
---

# Installing GopherTrunk on Windows 11

This is the path the prebuilt installer lays down for you. Five
minutes from a fresh download to a working `gophertrunk sdr list`.

> **Still need the radio?** The
> [hardware checklist]({{ '/what-do-i-need-for-gophertrunk/' | relative_url }})
> lists the dongle, antenna, and adapters for a first rig, and the
> [PC build list]({{ '/gophertrunk-pc-build/' | relative_url }}) is the
> full parts list for a desktop or laptop.

## 1. Download the installer

Go to the **[GopherTrunk releases page]** and download the
asset named:

```
gophertrunk-<version>-windows-amd64-setup.exe
```

If you'd rather skip the installer and run from a folder, grab the
matching `gophertrunk-<version>-windows-amd64.zip` and extract it
anywhere. It holds the same `gophertrunk.exe`; the web consoles are
built into it (see [the web consoles](#the-web-consoles-in-the-portable-zip)
below).

[GopherTrunk releases page]: https://github.com/MattCheramie/GopherTrunk/releases

> **Why is the download blocked?** Windows SmartScreen sometimes
> warns on installers it hasn't seen before. Click **More info →
> Run anyway**, or right-click the file → Properties → check
> **Unblock**. The installer is unsigned today; signing is on the
> roadmap.

### If Microsoft Defender removes the download

Defender can do more than warn: it removed the v1.4.8 portable `.zip`
while the browser was downloading it, and accepted the installer from
the same release (issue
[#1460](https://github.com/MattCheramie/GopherTrunk/issues/1460)). The
detection was `Program:Script/Wacapew.A!ml`, on the `.zip` itself. The
builds are not signed, and every release is a file Defender has never
seen, which is the kind of file its cloud checks are most suspicious of.
A detection whose name ends in `!ml` is such a guess, not a match
against known malware, and `Script` names the kind of content it judged:
script, not a program.

The only script content in that `.zip` was the JavaScript of the
standalone web consoles in its `gophertrunk-web\` folder. From the
release after v1.5.0 the portable `.zip` no longer carries that folder,
and the release build fails if a script file gets back into it. Whether
that is enough for Defender is not known: nobody has run Defender on the
new archive yet. If it still removes it, the steps below apply as before.

What to do:

1. **Use the installer** (`…-windows-amd64-setup.exe`) if you have no
   reason to prefer the folder. It installs the same `gophertrunk.exe`.
2. **To keep the `.zip`**, open **Windows Security → Virus & threat
   protection → Protection history**, open the entry for the download,
   and note the detection name and the file under **Affected items**.
   Then choose **Actions → Restore** (or **Allow on device**), and
   check the file before you extract or run anything:

   ```powershell
   # SHA256SUMS is published with every release, next to the downloads.
   $expected = (Get-Content SHA256SUMS | Select-String "windows-amd64.zip").ToString().Split(" ")[0]
   $actual = (Get-FileHash gophertrunk-<version>-windows-amd64.zip -Algorithm SHA256).Hash.ToLower()
   if ($actual -ne $expected) { throw "checksum mismatch: delete the file" }
   ```

   A file that matches is the one the release workflow built from the
   tagged source. Do not switch real-time protection off to get the
   download through.
3. **Tell us what Defender called it.** Add the detection name and the
   affected file (the `.zip` itself, `gophertrunk.exe` or `zadig.exe`
   inside it) to the issue above. Without the name nobody can tell which
   file or which rule it was.
4. **Report it to Microsoft** as a false positive at
   <https://www.microsoft.com/wdsi/filesubmission> ("Incorrectly detected
   as malware"). Reports from the people a detection actually hit are
   what gets it withdrawn.

From v1.5.0, `gophertrunk.exe` carries a version resource
(right-click → **Properties → Details** shows the product, the version and
the original file name) and an application manifest. A Go program has
neither unless they are added, and their absence is one of the things
that makes an unsigned program look anonymous. Whether that changes
Defender's verdict is not known; it is not a signature.

### The web consoles in the portable ZIP

`gophertrunk.exe` serves all three web consoles itself: the standard
console at the daemon's address (`http://127.0.0.1:8080` by default),
Signal Lab and the Config Builder beside it. `gophertrunk -web` opens it
in the browser. Nothing from the `.zip` is needed for that.

Until v1.5.0 the portable `.zip` also carried a standalone copy in a
`gophertrunk-web\` folder, for opening from disk or hosting on another
web server. That copy is now its own download,
`gophertrunk-<version>-web-consoles.zip`, on the same releases page. Only
download it if you want the standalone copy; Defender may judge it the
way it judged the old `.zip`. The installer still puts the same copy in
`<data folder>\web`.

## 2. Run the installer

Double-click `setup.exe` and accept the defaults. After the license
page, the installer shows the short GopherTrunk **Terms of Service**
(lawful monitoring only, no warranty — the usual scanner-software
ground rules) and asks you to tick the acknowledgment box before it
will continue; your acceptance is recorded locally so the CLI never
asks again. If you use the portable ZIP instead, `gophertrunk` shows
the same terms once on first run. The installer:

- Copies `gophertrunk.exe` to `C:\Program Files\GopherTrunk\` —
  a single static binary, no DLLs to ship. **This is the only
  thing that goes in Program Files.**
- Asks you for **one data folder** (the "Select your GopherTrunk
  data folder" page after the Tasks step, defaulting to
  `%USERPROFILE%\Documents\GopherTrunk`). Everything that *isn't*
  the program lives here, in a tidy subfolder tree Setup creates:

  ```
  Documents\GopherTrunk\
    config\       config.yaml + your talkgroup / RID CSVs
    recordings\   voice-call recordings (.wav / .raw)
    iq\           raw IQ baseband captures
    exports\      CSV / PDF exports
    data\         calls.db + caches
    logs\         decoded-message logs
    web\          the browser consoles (standard + Signal Lab + Config Builder)
  ```

  You can point this anywhere you can write to — a USB stick, a
  network drive, your desktop. Setup seeds a starter `config.yaml`
  into `config\` (an existing one is never overwritten).
- Bundles **Zadig** (the WinUSB driver-binding tool) next to the
  daemon and adds a Start Menu shortcut "Install RTL-SDR driver
  (Zadig)" so you don't have to chase a separate download.
- Adds Start Menu entries for the daemon, the config template,
  the three **browser-based web consoles** (open them straight
  from `web\` — setup + quick-start guide: **[Web console]({{ '/web.html' | relative_url }})**),
  and these instructions.
- Optionally adds `C:\Program Files\GopherTrunk` to your system
  PATH so you can run `gophertrunk` from any PowerShell window
  (off by default — tick the "Add GopherTrunk to my PATH"
  checkbox during install if you want it).

When the wizard finishes, it'll offer to open this document, a
console window, Zadig (to bind the WinUSB driver — see §3), and
the web console in your default browser. All are harmless to skip;
the Zadig one defaults off.

## 3. Install the WinUSB driver via Zadig (one-time, for each dongle)

Windows ships an RTL-SDR DVB-T receiver driver by default — that
driver is what you'd use to watch broadcast TV, and it's the wrong
driver for SDR work. We need to swap it for **WinUSB** on a
per-device basis. The installer **bundles Zadig** (GPL-3.0, from
<https://zadig.akeo.ie>) so you don't have to chase a download.

1. Plug in the RTL-SDR dongle. The same flow works for any
   `0bda:2838` device — generic RTL-SDR Blog units, the **NooElec
   NESDR Smart v5**, and equivalent clones.
2. Launch Zadig via **Start Menu → GopherTrunk → "Install RTL-SDR
   driver (Zadig)"**. Approve the UAC prompt. (Alternatively, on the
   last page of the installer there's an unchecked **"Run Zadig now
   to bind the WinUSB driver"** option — tick it before clicking
   Finish.)
3. **Options → List All Devices** so the RTL-SDR shows up.
4. From the dropdown, pick the dongle. It'll typically appear as
   **Bulk-In, Interface (Interface 0)** or **RTL2832U** (the
   NESDR Smart v5 reports as `RTL2838UHIDIR`).
5. With **WinUSB** selected as the target driver, click
   **Replace Driver** (or **Install Driver**, first time).
6. Wait ~10 seconds for the success dialog.

You only do this once per dongle. If you ever want the dongle to
work as a TV tuner again, run Zadig in reverse and pick the
manufacturer driver.

## 4. Verify everything works

Open **Windows Terminal** (or PowerShell) and run:

```powershell
gophertrunk version
gophertrunk sdr list
```

`sdr list` should print one line per attached dongle with its
driver, index, serial, and product string. The TUNER and gains
columns are blank by design — they need the device to be opened
(USB claim + RTL2832U baseband init + I2C tuner probe), which `sdr
list` skips so the command is fast and never collides with a
running daemon. Pass `--probe` when you want those columns filled:

```powershell
gophertrunk sdr list --probe
```

If you see `no SDR devices found` and you're sure the dongle is
plugged in, the WinUSB driver swap probably didn't take — re-run
Zadig with **Options → List All Devices** checked and verify the
"Driver" column shows **WinUSB** for your dongle.

If you didn't tick the PATH option during install, run from the
install folder instead:

```powershell
cd "C:\Program Files\GopherTrunk"
.\gophertrunk.exe sdr list
```

## 5. Configure and start the daemon

The installer asked you for a data folder (default
`Documents\GopherTrunk`) and seeded a `config.yaml` in its
`config\` subfolder. It also set the `GOPHERTRUNK_CONFIG` user
environment variable to point at that file, so the daemon discovers
it automatically — no `-config` flag needed. (A second variable,
`GOPHERTRUNK_HOME`, points at the data folder itself.) Use the Start
Menu shortcut "Edit my config.yaml (Notepad)" to open it, set your
device serial + control-channel frequencies, and save.

The seeded `config.yaml` uses **config-relative paths**
(`../recordings`, `../data/calls.db`, `../iq`, `../logs`), so the
daemon writes recordings, the database, IQ captures, and logs into
the sibling folders under your data root automatically — no absolute
paths to edit. You can still hard-code an absolute path (or use
`%GOPHERTRUNK_HOME%\...`) if you want files somewhere else.

Then start the daemon:

```powershell
gophertrunk run
```

The daemon prints `config: loaded <path>` on startup so you can
confirm it picked up the right file. To override (e.g. running
against a second config for testing), use `-config`:

```powershell
gophertrunk run -config "C:\path\to\other.yaml"
```

If you drop multiple `*.yaml` files into the `config\` folder
(e.g. `config.yaml` + `prod.yaml` + `test.yaml`), the daemon prints
a numbered menu on startup and asks which one to load. Pick the
number, press Enter, and that file is used. Set `-config` or
`GOPHERTRUNK_CONFIG` to skip the prompt for unattended runs (a
non-interactive launch — Windows service, scheduled task —
auto-selects the first file and logs the choice).

A read-only reference copy of the full annotated template lives at
`C:\Program Files\GopherTrunk\config.example.yaml` (Start Menu →
"Configuration template").

Logs stream to the terminal. Press `Ctrl+C` to stop cleanly.

For a long-running setup, register GopherTrunk as a Windows service
with [NSSM](https://nssm.cc) — that's the simplest path until a
native service manifest ships:

```powershell
nssm install GopherTrunk "C:\Program Files\GopherTrunk\gophertrunk.exe" `
  run -config "%USERPROFILE%\Documents\GopherTrunk\config\config.yaml"
nssm set GopherTrunk AppDirectory "C:\Program Files\GopherTrunk"
nssm start GopherTrunk
```

> Point `-config` at the `config.yaml` inside your data folder's
> `config\` subfolder. A service runs as a different account, so use
> the absolute path here rather than relying on the per-user
> `GOPHERTRUNK_CONFIG` variable.

## Uninstall

**Settings → Apps → Installed apps → GopherTrunk → Uninstall.**
The uninstaller removes the install folder and every Start Menu
entry, strips GopherTrunk from your PATH (if you opted in), and
clears the `GOPHERTRUNK_CONFIG` / `GOPHERTRUNK_HOME` env vars. It
then asks whether to also delete the Setup-managed parts of your
data folder — the `config`, `data`, `logs`, and `web` subfolders.
The default is **No**. Even if you say Yes, your **captures**
(`recordings`, `iq`, `exports`) are always kept so you never lose
recordings on an uninstall.

## Troubleshooting

| Symptom                                | Likely cause                                       |
| -------------------------------------- | -------------------------------------------------- |
| `gophertrunk` not recognised           | PATH wasn't added — open a fresh terminal or run from `C:\Program Files\GopherTrunk` directly. |
| `sdr list` prints nothing              | Zadig WinUSB swap didn't take — see step 3.        |
| `usb: device disconnected` mid-stream  | The DVB driver re-attached itself — re-run Zadig. |
| `WinUsb_Initialize` fails              | The dongle is bound to the wrong driver — re-run Zadig and pick **WinUSB**. |
| `ERROR_GEN_FAILURE` / `device rejected request` on `sdr list` | Clone-dongle cold-start quirk — a USB control transfer is NAK'd during bring-up. v0.2.x absorbs this automatically: the sacrificial warmup probe, a control-pipe clear-and-retry, and (for R820T/R828D tuner init on NESDR v5 silicon) a per-chunk retry + chunk-size halving fallback all recover from it. If it still persists, the probe error prints a **`--- USB diagnostics ---`** block (bound driver, device/config descriptors, a control-IN read probe) — copy that whole block into a GitHub issue. Meanwhile: try a different USB port (front vs. rear use different host controllers), avoid hubs and extension cables, and confirm `gophertrunk sdr doctor` shows **WinUSB** (not libusbK) bound to interface 0. |
| Smart Screen blocks the installer      | Right-click → Properties → Unblock, or **More info → Run anyway**. |

For anything else: open an issue at
<https://github.com/MattCheramie/GopherTrunk/issues> with the
`gophertrunk version` output and the first few lines of the
daemon log.
