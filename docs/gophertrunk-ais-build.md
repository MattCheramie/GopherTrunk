---
layout: page
title: "GopherTrunk AIS Build — Parts List for Tracking Ships on Marine VHF"
description: "A priced parts list for receiving AIS vessel positions with GopherTrunk — one RTL-SDR and a VHF dipole for a single AIS channel, a second dongle for both, and what the decoder has and has not been checked against."
keywords: GopherTrunk AIS build, AIS receiver parts list, RTL-SDR AIS setup, ship tracking SDR, marine VHF antenna SDR, 161.975 MHz 162.025 MHz receiver, AIS dipole antenna, vessel tracking build
permalink: /gophertrunk-ais-build/
nav_group: Hardware
affiliate: true
faq:
  - q: "What do I need to receive AIS with GopherTrunk?"
    a: "One RTL-SDR, a VHF antenna set for about 162 MHz, and a computer. The RTL-SDR Blog V3 kit includes a dipole that adjusts to that length, so a one-channel receiver is about $48. A second dongle on the other AIS channel roughly doubles the number of reports you receive."
  - q: "Do I need two dongles?"
    a: "Not to start. AIS uses two channels, 161.975 and 162.025 MHz, and a vessel alternates its reports between them. One dongle on one channel hears about half of a vessel's reports, which is still enough to follow it. A second dongle on the other channel hears the rest."
  - q: "How long should the dipole elements be for AIS?"
    a: "About 44 cm each, which is a quarter wave at 162 MHz. Extend both long telescopic elements of the dipole kit to that length and mount the dipole vertically, because ship antennas are vertically polarized."
  - q: "How far away will I see ships?"
    a: "AIS is line of sight on VHF. Range depends mostly on how high your antenna is and whether it can see the water. An antenna on a hill or roof overlooking a harbour hears far more than one indoors behind buildings."
  - q: "Has GopherTrunk's AIS decoder been checked on real signals?"
    a: "Not yet in the project's own tests. The AIS page lists real-recording validation as pending: the receiver is exercised with synthetic test data. Treat this build as untested on air until you see vessels on your own receiver."
  - q: "Will ship names appear?"
    a: "Sometimes. Position reports and the single-slot Class B static report are decoded. Message types that span two slots, including the Class A static and voyage report that carries a ship's name and destination, are not reassembled yet."
---

# GopherTrunk AIS Build

**One [RTL-SDR](/reference/rtl-sdr/) and a VHF dipole set to 162 MHz are the whole
receiver for [AIS](/reference/ais/), the position reports ships broadcast on
[marine VHF](/reference/marine-vhf/).** This list covers a one-channel starter at about
**$48** and a two-channel receiver at about **$96**. [GopherTrunk is free](/downloads.html).

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Receiver:** an [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) with its dipole (~$48).
**Antenna:** the kit's [dipole](/reference/dipole-antenna/), each element 44 cm, mounted
vertically. **Two channels:** AIS uses 161.975 and 162.025 MHz; one dongle hears one of
them, a second dongle hears the other. **Each dongle is dedicated** to its AIS channel.
**Status:** the decoder has not been checked against a real AIS recording yet.
</div>

> **What is confirmed.** The [AIS page](/ais.html) lists "real-fixture validation" as
> pending. The receiver is tested with synthetic data, and no recorded off-air AIS
> signal has been run through it in the project's tests. Message types that span two
> slots (5, 19 and 26) are not reassembled, so a Class A ship's name and destination
> may be missing. Buy this build knowing you may be the first to try it on your
> coast, and [report what you see](https://github.com/MattCheramie/GopherTrunk/issues).

## The complete parts list

| # | Item | Why | Pick | Approx $ |
|---|---|---|---|---|
| 1 | **Computer** | Runs GopherTrunk | One you own, or a [Raspberry Pi](/gophertrunk-sbc-build/) | $0 |
| 2 | **SDR dongle with dipole** | Receives one AIS channel | [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) | ~$48 |
| 3 | **Second dongle with dipole** (optional) | Receives the other AIS channel | A second [V3 kit](/reference/rtl-sdr/) | ~$48 |
| + | **FM broadcast filter** (optional) | Stops strong FM stations overloading the dongle | [RTL-SDR Blog FM block filter](/reference/fm-broadcast-filter/) | ~$18 |
| + | **Outdoor antenna** (optional) | Height and a view of the water | [Tram discone](/reference/discone-antenna/) | ~$70 |

**Running total: about $48 for one AIS channel, about $96 for both.**

## The picks

<div class="pick-cards" markdown="0">
<div class="pick-card pick-card--top">
<span class="pick-card__badge">The receiver</span>
<h3>RTL-SDR Blog V3 with dipole kit</h3>
<p class="pick-card__price">around $48</p>
<p>The V3 dongle with the multipurpose dipole kit: two long telescopic elements (23 cm to 1 m), two short ones, a tripod, a suction mount and extension coax. The long elements reach the 44 cm AIS needs.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 kit on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/rtl-sdr/">RTL-SDR details</a> · <a href="/reference/dipole-antenna/">dipole details</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">If FM stations are close</span>
<h3>RTL-SDR Blog FM block filter</h3>
<p class="pick-card__price">around $18</p>
<p>AIS sits not far above the FM broadcast band. If a strong station nearby overloads the dongle, this inline filter removes 88 to 108 MHz and leaves 162 MHz alone.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B01LE9LRPM?tag=gophertrunk-20" rel="nofollow sponsored noopener">Filter on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/fm-broadcast-filter/">filter details</a> · <a href="/sdr-filters/">filters guide</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Outdoor upgrade</span>
<h3>Tram 1410 discone</h3>
<p class="pick-card__price">around $70</p>
<p>A wideband outdoor antenna that receives 25 MHz to 1.3 GHz, so it covers AIS and the marine voice channels together. It needs a mast, coax and an adapter to the dongle.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B07BCCVBLZ?tag=gophertrunk-20" rel="nofollow sponsored noopener">Discone on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/discone-antenna/">discone details</a> · <a href="/antenna-mast-and-mounting-guide/">mounting guide</a></p>
</div>
</div>

## Setting up the antenna

AIS transmits on 161.975 MHz (channel 87B) and 162.025 MHz (channel 88B). A quarter
wave at 162 MHz is about 44 cm.

- **Extend both long elements to 44 cm.** The two channels are only 50 kHz apart, so
  one length serves both.
- **Mount the dipole vertically**, one element up and one down. Ship antennas are
  vertical, and a horizontal dipole loses much of the signal.
- **Put it where it can see the water.** VHF travels in a straight line. A window that
  faces the harbour is a start; a roof or mast is better.

## One channel or two

A vessel alternates its position reports between the two AIS channels. Each entry in
GopherTrunk's `ais.channels` pins one dongle to one of them:

- **One dongle** on 161.975 MHz hears about every second report from each vessel. That
  is enough to follow traffic.
- **Two dongles**, one per channel, hear both halves. Give the second dongle its own
  dipole, or share one antenna through a [splitter](/reference/splitter-combiner/).

Two identical dongles ship with the same serial number. Give each a unique serial
before you name them in the config; the
[multi-dongle setup guide](/multi-dongle-sdr-setup/) shows how.

## Setup in brief

1. [Download GopherTrunk](/downloads.html) and plug in the dongle and antenna.
2. Run `gophertrunk sdr list` to read the dongle's serial.
3. Add the device, the AIS channel and a storage path to the config:

   ```yaml
   storage:
     path: ./gophertrunk.db        # decoded messages are kept in the SQLite log

   sdr:
     devices:
       - serial: "00000001"        # from `gophertrunk sdr list`
         gain: "auto"

   ais:
     channels:
       - serial: "00000001"
         frequency_hz: 161_975_000 # channel 87B
       # a second dongle hears the other channel:
       # - serial: "00000002"
       #   frequency_hz: 162_025_000 # channel 88B
   ```

4. Start GopherTrunk and open the AIS panel of the [web console](/web.html). Vessels
   with a decoded position appear in the list and on the map.

The [AIS page](/ais.html) documents the message types, the log table and the REST
endpoint. The same antenna receives marine [DSC](/reference/dsc/) on channel 70
(156.525 MHz), which the [DSC decoder](/dsc.html) handles with a dongle of its own.

## Where to buy

Start with the [**RTL-SDR Blog V3 kit**](https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$48). Add the [**FM block filter**](https://www.amazon.com/dp/B01LE9LRPM?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$18) only if strong FM stations overload the dongle, and a second kit when you want
both channels.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

*As an Amazon Associate, GopherTrunk earns from qualifying purchases — at no extra cost to
you. It never changes what we recommend.*

## Bottom line

A **V3 kit with its dipole set to 44 cm** is a one-channel AIS receiver for about
**$48**, and a second kit covers the other channel. The decoder is **not yet checked
on real recordings**, so treat the first session as a test. To listen to the marine
voice channels as well, see the [marine scanner guide](/best-marine-scanner/), and
compare every setup on the [build-lists hub](/gophertrunk-build-lists/).
