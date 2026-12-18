---
layout: page
title: "GopherTrunk APRS Build — Parts List for a Receive-Only Packet Station"
description: "A priced parts list for receiving APRS packets with GopherTrunk — one RTL-SDR, a 2 m dipole set to 49 cm, an optional outdoor 2 m antenna, the config for 144.390 MHz, and what the decoder has been checked against."
keywords: GopherTrunk APRS build, APRS receiver parts list, RTL-SDR APRS 144.390, receive-only APRS station, 2 meter antenna SDR, AX.25 packet SDR, APRS decoder hardware, amateur radio packet receive
permalink: /gophertrunk-aprs-build/
nav_group: Hardware
affiliate: true
faq:
  - q: "What do I need to receive APRS with GopherTrunk?"
    a: "One RTL-SDR, a 2 m antenna and a computer. The RTL-SDR Blog V3 kit includes a dipole that adjusts to the 49 cm APRS needs, so the receiver is about $48. No amateur licence is needed to receive."
  - q: "What frequency is APRS on?"
    a: "144.390 MHz in North America and 144.800 MHz in most of Europe. Other regions use other 2 m frequencies, and the International Space Station's packet system is on 145.825 MHz. Check the frequency for your country before you set it."
  - q: "How long should the dipole elements be for APRS?"
    a: "About 49 cm each, a quarter wave at 144.39 MHz. Mount the dipole vertically, because APRS stations and digipeaters use vertical antennas."
  - q: "Do I need a licence?"
    a: "Not to receive. APRS is amateur radio, and a licence is required only to transmit. GopherTrunk is a receiver and this build transmits nothing."
  - q: "Can the same dongle follow a trunked system too?"
    a: "No. A dongle named in the APRS section is reserved for that decoder and stays on the APRS frequency. Add a second dongle for a trunked system."
  - q: "Has GopherTrunk's APRS decoder been checked on real signals?"
    a: "Not yet in the project's own tests. The APRS page lists real-recording validation as pending: the chain decodes its own synthetic packet, and a capture from a real APRS channel has not been replayed through it."
---

# GopherTrunk APRS Build

**One [RTL-SDR](/reference/rtl-sdr/) and a 2 m dipole receive
[APRS](/reference/aprs/), the amateur-radio packet network that carries position
beacons, weather reports and short messages.** The receive-only station is about
**$48**, and no licence is needed to listen. [GopherTrunk is free](/downloads.html).

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Receiver:** an [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) with its dipole (~$48).
**Antenna:** the kit's [dipole](/reference/dipole-antenna/), each element 49 cm, mounted
vertically. **Frequency:** 144.390 MHz in North America, 144.800 MHz in most of
Europe. **The dongle is dedicated** to APRS, and can run at a low sample rate to save
CPU. **Status:** the decoder has not been checked against a real APRS recording yet.
</div>

> **What is confirmed.** The [APRS page](/aprs.html) lists "real-fixture validation"
> as pending. The receive chain decodes its own synthetic packet, and a capture from a
> real APRS channel has not been replayed through it in the project's tests. Populated
> areas have steady APRS traffic, so you will usually know within minutes whether
> packets decode on your antenna. If they do not,
> [a report helps](https://github.com/MattCheramie/GopherTrunk/issues).

## The complete parts list

| # | Item | Why | Pick | Approx $ |
|---|---|---|---|---|
| 1 | **Computer** | Runs GopherTrunk | One you own, or a [Raspberry Pi](/gophertrunk-sbc-build/) | $0 |
| 2 | **SDR dongle with dipole** | Receives the 2 m APRS channel | [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) | ~$48 |
| + | **Outdoor 2 m antenna** (optional) | Hears distant stations directly | [Tram 1477 dual-band base antenna](/reference/collinear-antenna/) | ~$70 |
| + | **FM broadcast filter** (optional) | Stops strong FM stations overloading the dongle | [RTL-SDR Blog FM block filter](/reference/fm-broadcast-filter/) | ~$18 |

**Running total: about $48.** Where a digipeater repeats local packets from a high
site, an indoor dipole usually hears it.

## The picks

<div class="pick-cards" markdown="0">
<div class="pick-card pick-card--top">
<span class="pick-card__badge">The receiver</span>
<h3>RTL-SDR Blog V3 with dipole kit</h3>
<p class="pick-card__price">around $48</p>
<p>The V3 dongle with the multipurpose dipole kit. Extend the two long elements to 49 cm and stand the dipole upright on the tripod or the window suction mount.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 kit on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/rtl-sdr/">RTL-SDR details</a> · <a href="/reference/dipole-antenna/">dipole details</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Outdoor upgrade</span>
<h3>Tram 1477 dual-band base antenna</h3>
<p class="pick-card__price">around $70</p>
<p>A 43-inch, pre-tuned base antenna for the 2 m and 70 cm amateur bands, with 3.5 dBd of gain on 2 m by its listing. On a mast it hears stations directly as well as through the digipeater. It needs coax and an adapter to the dongle.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B07K9V35VZ?tag=gophertrunk-20" rel="nofollow sponsored noopener">Tram 1477 on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/collinear-antenna/">antenna details</a> · <a href="/antenna-mast-and-mounting-guide/">mounting guide</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">If FM stations are close</span>
<h3>RTL-SDR Blog FM block filter</h3>
<p class="pick-card__price">around $18</p>
<p>The 2 m band is not far above the FM broadcast band. If a strong station overloads the dongle, this inline filter removes 88 to 108 MHz before it gets there.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B01LE9LRPM?tag=gophertrunk-20" rel="nofollow sponsored noopener">Filter on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/fm-broadcast-filter/">filter details</a> · <a href="/sdr-filters/">filters guide</a></p>
</div>
</div>

## Setting up the antenna

APRS is 1200 baud [AFSK](/reference/afsk/) packet on a single FM channel in the 2 m
amateur band. A quarter wave at 144.39 MHz is about 49 cm.

- **Extend both long dipole elements to 49 cm** and mount the dipole vertically.
- **Use your region's frequency.** North America uses 144.390 MHz and most of Europe
  uses 144.800 MHz. Other regions differ; a local amateur radio club will know.
- **Height helps, as always.** A window that faces the nearest hill or tower site is a
  good start.

## One dongle, reserved for APRS

A dongle named under `aprs.channels` is reserved for the decoder: nothing else in
GopherTrunk retunes it. That has two consequences.

- **It cannot do anything else.** To follow a trunked system as well, add a second
  dongle; the [multi-dongle build](/gophertrunk-multi-dongle-build/) covers the hub
  and the serial numbers.
- **It can run slowly.** APRS occupies one narrow channel, so the dongle can run at
  its own low sample rate, which cuts the CPU the decoder uses. That is useful on a
  [Raspberry Pi](/reference/raspberry-pi/).

## Setup in brief

1. [Download GopherTrunk](/downloads.html) and plug in the dongle and antenna.
2. Run `gophertrunk sdr list` to read the dongle's serial.
3. Add the device, the APRS channel and a storage path to the config:

   ```yaml
   storage:
     path: ./gophertrunk.db        # decoded packets are kept in the SQLite log

   sdr:
     devices:
       - serial: "00000001"        # from `gophertrunk sdr list`
         gain: "auto"
         sample_rate: 240000       # this dongle's own rate; APRS needs very little

   aprs:
     channels:
       - serial: "00000001"
         frequency_hz: 144_390_000 # North America; 144_800_000 in most of Europe
   ```

4. Start GopherTrunk and open the APRS panel of the [web console](/web.html). Packets
   appear in the list, and stations that send a position appear on the map.

The [APRS page](/aprs.html) documents the packet types, the log table and the REST
endpoint. GopherTrunk receives only: it does not transmit, and this build needs no
licence.

## Where to buy

Start with the [**RTL-SDR Blog V3 kit**](https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$48). Add the [**Tram 1477**](https://www.amazon.com/dp/B07K9V35VZ?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$70) when you want to hear more than the local digipeater.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

*As an Amazon Associate, GopherTrunk earns from qualifying purchases — at no extra cost to
you. It never changes what we recommend.*

## Bottom line

A **V3 kit with its dipole at 49 cm** is a receive-only APRS station for about
**$48**. The decoder is **not yet checked on real recordings**, and where APRS is
active a few minutes on the air will tell you. For antenna choices beyond the
dipole, see the [SDR antenna guide](/best-sdr-antenna/), and compare every setup on
the [build-lists hub](/gophertrunk-build-lists/).
