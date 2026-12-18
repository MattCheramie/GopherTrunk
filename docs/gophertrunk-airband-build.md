---
layout: page
title: "GopherTrunk Airband and ACARS Build — Parts List for Aviation Monitoring"
description: "A priced parts list for monitoring the VHF air band with GopherTrunk — one RTL-SDR, a dipole set for 118 to 137 MHz and an FM broadcast filter for tower and approach voice, plus ACARS data-link decoding on the same dongle."
keywords: GopherTrunk airband build, ACARS receiver parts list, RTL-SDR air band AM, aviation SDR setup, 131.550 MHz ACARS decoder, airband antenna SDR, tower approach scanner SDR, aircraft radio monitoring build
permalink: /gophertrunk-airband-build/
nav_group: Hardware
affiliate: true
faq:
  - q: "What do I need to listen to air traffic control with GopherTrunk?"
    a: "One RTL-SDR, an antenna set for the 118 to 137 MHz air band, and a computer. The RTL-SDR Blog V3 kit includes a dipole that adjusts to the right length, and an FM broadcast filter is worth adding because the air band starts just above the FM band. Together they cost about $66."
  - q: "Does ACARS need its own dongle?"
    a: "No. GopherTrunk decodes ACARS from an AM channel in the scan list, so the dongle that scans tower and approach can carry an ACARS channel too. A scan list visits one channel at a time, though, so a second dongle that stays on the ACARS channels catches more messages."
  - q: "How long should the dipole elements be for the air band?"
    a: "About 56 cm each, a quarter wave near the middle of the band. That length also suits the ACARS channels around 131 MHz. Mount the dipole vertically, because aircraft and tower antennas are vertically polarized."
  - q: "Why add an FM broadcast filter?"
    a: "The air band begins at 118 MHz, 10 MHz above the top of the FM broadcast band. A strong FM station nearby can overload an RTL-SDR and bury weak aircraft signals. An inline filter removes 88 to 108 MHz before it reaches the dongle."
  - q: "Will I hear both sides of a conversation?"
    a: "You will hear aircraft overhead from a long way off, because they are high and in line of sight. You will hear the tower or approach controller only if your antenna can see the ground station, which usually means living near the airport or mounting the antenna high."
  - q: "Does GopherTrunk decode VDL Mode 2?"
    a: "No. VDL Mode 2 is a different, faster air interface and GopherTrunk does not decode it. This build covers AM voice and classic ACARS."
---

# GopherTrunk Airband and ACARS Build

**One [RTL-SDR](/reference/rtl-sdr/), a dipole set to 56 cm and an FM broadcast filter
receive the VHF air band: tower, approach and the [ACARS](/reference/acars/) data
link.** The whole receiver is about **$66**, and both the voice channels and ACARS
run from one dongle's scan list. [GopherTrunk is free](/downloads.html).

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Receiver:** an [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) with its dipole (~$48).
**Antenna:** the kit's [dipole](/reference/dipole-antenna/), each element 56 cm, mounted
vertically. **Filter:** an [FM broadcast filter](/reference/fm-broadcast-filter/)
(~$18), because the air band starts just above the FM band. **ACARS:** one more
[AM](/reference/amplitude-modulation/) channel in the scan list, no extra dongle.
**Not decoded:** [VDL Mode 2](/reference/vdl-mode-2/).
</div>

> **What is confirmed.** The AM voice chain was corrected against an operator's
> on-air air-band captures (changelog, issue #1219). The [ACARS page](/acars.html)
> reports that the decoder reads all seven real messages in the acarsdec project's
> test recording, and the changelog adds that ACARS has not yet been confirmed on a
> live scanner run. Expect air-band voice to work, and treat ACARS on your own antenna
> as a first test.

## The complete parts list

| # | Item | Why | Pick | Approx $ |
|---|---|---|---|---|
| 1 | **Computer** | Runs GopherTrunk | One you own, or a [Raspberry Pi](/gophertrunk-sbc-build/) | $0 |
| 2 | **SDR dongle with dipole** | Receives 118 to 137 MHz | [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) | ~$48 |
| 3 | **FM broadcast filter** | Keeps FM stations out of the dongle | [RTL-SDR Blog FM block filter](/reference/fm-broadcast-filter/) | ~$18 |
| + | **Second dongle** (optional) | Stays on ACARS while the first scans voice | [RTL-SDR Blog V3](/reference/rtl-sdr/) | ~$38 |
| + | **Outdoor antenna** (optional) | Height, to hear ground stations | [Tram discone](/reference/discone-antenna/) | ~$70 |

**Running total: about $66 for items 2 and 3.**

## The picks

<div class="pick-cards" markdown="0">
<div class="pick-card pick-card--top">
<span class="pick-card__badge">The receiver</span>
<h3>RTL-SDR Blog V3 with dipole kit</h3>
<p class="pick-card__price">around $48</p>
<p>The V3 dongle with the multipurpose dipole kit. Its long telescopic elements run from 23 cm to 1 m, so they reach the 56 cm the air band needs, and the tripod or suction mount holds the dipole upright at a window.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 kit on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/rtl-sdr/">RTL-SDR details</a> · <a href="/reference/dipole-antenna/">dipole details</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Worth adding</span>
<h3>RTL-SDR Blog FM block filter</h3>
<p class="pick-card__price">around $18</p>
<p>Blocks 88 to 108 MHz by more than 50 dB and, by its listing, loses less than 0.5 dB elsewhere below 1 GHz. It screws in between the antenna and the dongle.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B01LE9LRPM?tag=gophertrunk-20" rel="nofollow sponsored noopener">Filter on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/fm-broadcast-filter/">filter details</a> · <a href="/sdr-filters/">filters guide</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Outdoor upgrade</span>
<h3>Tram 1410 discone</h3>
<p class="pick-card__price">around $70</p>
<p>A wideband outdoor antenna that receives 25 MHz to 1.3 GHz. On a mast it hears the tower and ground stations a window antenna misses. It needs coax and an adapter to the dongle.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B07BCCVBLZ?tag=gophertrunk-20" rel="nofollow sponsored noopener">Discone on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/discone-antenna/">discone details</a> · <a href="/antenna-mast-and-mounting-guide/">mounting guide</a></p>
</div>
</div>

## Setting up the antenna

Civil aircraft talk to controllers on 118 to 137 MHz using AM. A quarter wave near the
middle of that band is about 56 cm.

- **Extend both long dipole elements to 56 cm** and mount the dipole vertically.
- **Aircraft are easy, ground stations are not.** An aircraft at altitude is in line
  of sight from far away. The tower's antenna is near the ground, so you hear the
  controller only if your antenna can see the airport. Height fixes that.
- **Fit the FM filter** between the antenna and the dongle if strong FM stations are
  nearby. An overloaded dongle raises the noise across the air band and can put FM
  stations where they do not belong.

## Voice and ACARS on one dongle

GopherTrunk's conventional scanner steps through a list of channels on one dongle.
An air-band channel is a scan-list entry with `mode: am`. ACARS is the same kind of
entry with `decoders: [acars]` added, so it needs no hardware of its own.

The limit is that a scan list is on one channel at a time. While the dongle sits on
a busy tower frequency, it misses ACARS messages. If ACARS is what you came for, add
a second dongle, name it with `device:` on the ACARS channels, and it stays on them
while the first dongle scans voice. The
[Windows user guide](/user-guide-windows.html) describes scanning on several SDRs.

ACARS channels in common use include 131.550, 131.525, 130.025, 129.125 and
131.125 MHz. Which ones are active depends on where you are.

## Setup in brief

1. [Download GopherTrunk](/downloads.html) and plug in the dongle, filter and antenna.
2. Run `gophertrunk sdr list` to read the dongle's serial.
3. Add the device, the scan list, and the recording and storage paths to the config:

   ```yaml
   sdr:
     devices:
       - serial: "00000001"        # from `gophertrunk sdr list`
         role: voice               # the scan list runs on a voice SDR
         gain: "auto"

   scanner:
     conventional:
       - label: "Tower"
         frequency_hz: 118_300_000 # your airport's tower frequency
         mode: am
       - label: "ACARS primary"
         frequency_hz: 131_550_000
         mode: am
         decoders: [acars]

   recordings:
     dir: "./recordings"           # where voice calls are saved

   storage:
     path: ./gophertrunk.db        # decoded ACARS blocks are kept in the SQLite log
   ```

4. Start GopherTrunk and open the [web console](/web.html). Voice calls appear in the
   call history, and decoded blocks appear in the ACARS panel.

Enter each channel's carrier frequency. Where 8.33 kHz channel names are used, the
channel called "118.005" is the 118.000 MHz carrier. The
[ACARS page](/acars.html) lists the decoder's known limits: multi-block messages are
logged block by block, and labels are shown raw.

## Where to buy

Start with the [**RTL-SDR Blog V3 kit**](https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$48) and the [**FM block filter**](https://www.amazon.com/dp/B01LE9LRPM?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$18). For a second, ACARS-only receiver, the
[**V3 dongle alone**](https://www.amazon.com/dp/B0BMKZCKTF?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$38) shares the antenna through a [splitter](/reference/splitter-combiner/) or uses
a dipole of its own.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

*As an Amazon Associate, GopherTrunk earns from qualifying purchases — at no extra cost to
you. It never changes what we recommend.*

## Bottom line

A **V3 kit, its dipole at 56 cm and an FM filter** make an air-band receiver for
about **$66**, and ACARS rides on the same dongle as one more AM channel. Mount the
antenna high if you want to hear controllers as well as aircraft. For aircraft
positions on a map, add the [ADS-B build](/gophertrunk-adsb-build/); if you would
rather carry a handheld, see the [aviation scanner guide](/best-aviation-scanner/).
Compare every setup on the [build-lists hub](/gophertrunk-build-lists/).
