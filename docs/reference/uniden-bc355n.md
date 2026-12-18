---
slug: uniden-bc355n
title: Uniden BC355N
entry_type: hardware
category: consumer-scanners
description: "The Uniden BC355N is a compact 300-channel analog base/mobile scanner with Close Call RF capture and preset service searches. It covers 800 MHz but decodes no digital voice and follows no trunked system."
keywords: Uniden BC355N, BC355N scanner, BC355N review, analog base scanner, mobile police scanner, 300 channel scanner, Close Call scanner, cheap base scanner, Uniden Bearcat BC355N, 800 MHz analog scanner
aka: [BC355N, BC-355N, Bearcat BC355N]
autolink: true
affiliate: true
product:
  name: "Uniden BC355N"
  brand: Uniden
  category: Police scanner (analog base/mobile)
  lowPrice: "120"
  highPrice: "130"
  url: https://www.amazon.com/dp/B00972M9VK?tag=gophertrunk-20
infobox:
  - { label: Type, value: Analog base/mobile scanner }
  - { label: Modes, value: "Analog only — no digital voice, no trunking" }
  - { label: Channels, value: "300, plus preset service searches" }
  - { label: Coverage, value: "25–54, 108–174, 225–380, 406–512, 806–956 MHz" }
  - { label: Extras, value: "Close Call RF capture, backlit display" }
  - { label: Power, value: "AC adapter and 12 V vehicle cords included" }
  - { label: Price, value: around $125 }
  - { label: Buy, value: "<a class=\"btn btn--buy\" href=\"https://www.amazon.com/dp/B00972M9VK?tag=gophertrunk-20\" rel=\"nofollow sponsored noopener\">View on Amazon &rarr;</a>" }
see_also: [uniden-bc365crs, uniden-bc125at, uniden-sr30c, uniden-bcd160dn, police-scanner, trunking-scanner, base-scanner-antenna]
related_lessons:
  - { title: "What is trunked radio?", url: /learn/digital-trunking/ }
related_reading:
  - { title: "Handheld vs base scanner", url: /handheld-vs-base-scanner/ }
  - { title: "Digital vs analog scanner", url: /digital-vs-analog-scanner/ }
  - { title: "Police scanner vs GopherTrunk", url: /police-scanner-vs-sdr/ }
cite_urls:
  - https://uniden.com/products/bc355n
faq:
  - q: "Does the Uniden BC355N receive digital police radio?"
    a: "No. Uniden says the BC355N is not a digital scanner and cannot monitor digital systems such as Project 25, DMR or NXDN. It receives analog FM and AM only. Look up your county on RadioReference before buying: if the agencies you want are listed as P25, DMR or NXDN, this scanner will not decode them."
  - q: "Can the BC355N follow a trunked radio system?"
    a: "No. It is a conventional scanner with no trunk tracking, so it cannot read a control channel or follow talkgroups, on analog or digital systems. It does tune 806–956 MHz, which is useful for conventional analog channels in that band, not for the trunked systems that fill most of it."
  - q: "How many channels does the BC355N have?"
    a: "300. Uniden describes it as saving up to 300 frequencies that are scanned along with the preset frequencies in its service searches for police, fire and EMS, marine, air, weather and CB."
  - q: "Does the BC355N work in a car?"
    a: "Yes. It is built as a base/mobile unit, and the Amazon listing says it ships with an AC adapter, a DC power cable and an automotive outlet plug. It has no internal battery, so it is not a handheld."
  - q: "BC355N or BC365CRS?"
    a: "The BC355N is the one for a vehicle or a shelf where you want 800 MHz coverage and Close Call. The BC365CRS has more channels (500) and adds an FM radio and alarm clock for a bedside table, but its listing shows no 800 MHz band. Neither decodes digital voice."
  - q: "What is the cheapest way to hear digital systems the BC355N cannot?"
    a: "A digital scanner starts at several hundred dollars. The low-cost alternative is an RTL-SDR dongle for about $30 to $40 running free GopherTrunk on a computer, which decodes P25, DMR and NXDN and follows trunked systems. It is not a self-contained radio, and no scanner or SDR decodes encrypted traffic."
---
**The Uniden BC355N** is a compact **analog base/mobile** scanner: 300 channels,
[Close Call](/reference/police-scanner/) RF capture, and one-button service
searches, for around **$125**.[^uniden] It tunes from 25 MHz up through the
800 MHz band, runs from the wall or a vehicle, and is about as simple as a
scanner gets. The limit is the same as every analog model: it **decodes no
digital voice** and **follows no trunked system**, so it is the wrong radio
wherever agencies use [P25](/reference/project-25/), [DMR](/reference/dmr/) or
[NXDN](/reference/nxdn/).

<a class="btn btn--buy" href="https://www.amazon.com/dp/B00972M9VK?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Analog only.** Uniden states plainly that the BC355N is "not a digital
scanner". **Base or vehicle use:** AC adapter and 12 V cords in the box, no
battery. **300 channels** plus preset searches for police, fire/EMS, marine, air,
weather and CB. **Covers 806–956 MHz**, unlike the bedside
[BC365CRS](/reference/uniden-bc365crs/), but cannot follow the trunked systems
there. **Around $125.** Check your county on
[RadioReference](/reference/radioreference/) first; if it went digital, see the
[digital scanners](/best-police-scanners/) or an
[SDR with GopherTrunk](/police-scanner-vs-sdr/).
</div>

## Overview

The BC355N is the entry-level base/mobile model in Uniden's current line. It is
a small box, about 5.75 by 5.2 by 1.6 inches according to the Amazon listing,
with a backlit display, a telescoping antenna, and a handful of buttons. You can
store up to 300 frequencies of your own, and they are scanned along with the
preset frequencies in its service searches.

Two features do most of the work. The **service searches** step through
factory-loaded ranges for police, fire and EMS, marine, aircraft, weather and CB,
so the radio finds activity before you have programmed anything. **Close Call**
watches for a strong transmission near you and tunes to it, which helps at an
incident, a race track or an air show where you do not know the frequency.

## What it hears — and what it can't

- **Hears (analog):** conventional analog police, fire and EMS; civilian aircraft
  (AM, 108–137 MHz); marine VHF; railroad; racing; CB at 27 MHz; business
  two-way; and NOAA weather. It also tunes 225–380 MHz, where military aircraft
  operate. The listing gives its
  ranges as 25–54, 108–174, 225–380, 406–512 and 806–956 MHz, with the cellular
  band excluded.
- **Cannot hear (digital):** any [P25 Phase I or II](/reference/p25-phase-2/),
  [DMR](/reference/dmr/) or [NXDN](/reference/nxdn/) voice. Uniden's own page
  says the BC355N "is not capable of Digital Radio system monitoring".[^uniden]
- **Cannot follow trunking.** It is not a
  [trunking scanner](/reference/trunking-scanner/). It can park on one frequency
  of an analog trunked system, but it cannot read the
  [control channel](/reference/control-channel/) and follow a conversation as it
  moves between frequencies.

> **Check before you buy.** Look up your city or county on
> [RadioReference](/reference/radioreference/). If the police and fire entries
> say P25, DMR or NXDN, or list a trunked system, the BC355N will not follow
> them.

## Setup and antenna

Programming is done from the front panel: enter a frequency, store it in a
channel, repeat. For a few dozen local channels that is quick. The service
searches cover the rest with no programming at all.

The supplied telescoping antenna is fine near strong transmitters. As with any
base scanner, the cheapest real improvement is an outdoor or window-mounted
antenna on good coax. See the [best scanner antennas](/best-scanner-antenna/)
guide and the [scanner accessories](/scanner-accessories/) page for what plugs
into what.

## GopherTrunk alternative

If everything you want to hear is analog, the BC355N does the job with no
computer. If any of it is digital, no setting on this radio will help, because
the decoder is not in it.

That is the gap **GopherTrunk** fills. An [RTL-SDR](/reference/rtl-sdr/) dongle
for about $30 to $40 plus free, open-source GopherTrunk decodes
[P25](/reference/project-25/), [DMR](/reference/dmr/) and
[NXDN](/reference/nxdn/), follows [trunked systems](/reference/trunked-radio/),
and records and logs each call. It needs a computer and some setup, and it is
not a self-contained radio you can put on a shelf and forget. The
[police scanner vs GopherTrunk](/police-scanner-vs-sdr/) comparison covers the
trade-offs.

Neither the BC355N nor GopherTrunk, nor any scanner or SDR, can decode
[encrypted](/police-scanner-encryption/) traffic.

## Who it's for

- **Buy the BC355N** if your area is still analog and you want a simple scanner
  for a vehicle, a desk or a workshop, with 800 MHz coverage.
  <a class="btn btn--buy" href="https://www.amazon.com/dp/B00972M9VK?tag=gophertrunk-20" rel="nofollow sponsored noopener">View on Amazon &rarr;</a>
- **Consider the [BC365CRS](/reference/uniden-bc365crs/)** for a bedside scanner
  with more channels, an FM radio and an alarm clock.
- **Consider the [BC125AT](/reference/uniden-bc125at/)** if you want the same
  analog coverage in a handheld with alpha tags.
- **Skip it** for a [digital scanner](/best-police-scanners/) or an
  [SDR with GopherTrunk](/police-scanner-vs-sdr/) if your agencies run P25, DMR
  or NXDN.

## Bottom line

The BC355N is a plain, inexpensive analog scanner that works in a car or on a
desk and finds activity on its own through service searches and Close Call. It
suits [analog listening on a budget](/cheap-police-scanner/): aircraft, marine,
rail, racing, weather, and public safety in areas that never moved to digital.
Confirm that before buying. If your agencies are digital or trunked, this radio
will stay silent on them.

## Sources

[^uniden]: [Uniden BC355N product page](https://uniden.com/products/bc355n) — Uniden America, on the 300-channel memory, Close Call, the service searches, the box contents, and the statement that the BC355N is not a digital scanner. Frequency ranges, dimensions and the power cords are taken from Uniden's Amazon listing, checked 2026-12-18.
