---
slug: quansheng-uv-k5
title: Quansheng UV-K5
entry_type: hardware
category: ham-radios
description: "The Quansheng UV-K5 is a $30 handheld transceiver known for wide-band receive (50–600 MHz, with AM on the air band) and for community firmware that adds a spectrum display and SSB receive. An honest look at what it is, and what a license does and does not allow."
keywords: Quansheng UV-K5, UV-K5 review, UV-K5(8), UV-K6, UV-K5 firmware, egzumer firmware, UV-K5 spectrum analyzer, UV-K5 air band, cheap ham handheld, UV-K5 vs UV-5R
aka: [UV-K5, UVK5, UV-K5(8), UV-K6]
autolink: true
affiliate: true
product:
  name: "Quansheng UV-K5(8)"
  brand: Quansheng
  category: Ham handheld transceiver
  lowPrice: "28"
  highPrice: "35"
  url: https://www.amazon.com/dp/B0CMPD7TQM?tag=gophertrunk-20
infobox:
  - { label: Type, value: Handheld FM transceiver }
  - { label: Receive, value: "50–600 MHz (AM on 108–136 MHz), per the listing" }
  - { label: Modes, value: "Analog FM; AM receive; no digital voice" }
  - { label: Channels, value: "200" }
  - { label: Power, value: "7.4 V Li-ion pack, USB-C charging" }
  - { label: Known for, value: "Community firmware (spectrum display, SSB receive)" }
  - { label: Price, value: around $30 }
  - { label: Buy, value: "<a class=\"btn btn--buy\" href=\"https://www.amazon.com/dp/B0CMPD7TQM?tag=gophertrunk-20\" rel=\"nofollow sponsored noopener\">View on Amazon &rarr;</a>" }
see_also: [baofeng-uv-5r, baofeng-uv-5rm, btech-uv-pro, yaesu-ft-60r, rtl-sdr, firmware, fcc]
related_lessons:
  - { title: "Analog vs. digital voice", url: /learn/rf-sdr/digital-voice/ }
  - { title: "Legal & ethical monitoring", url: /learn/rf-sdr/legal-ethical/ }
related_reading:
  - { title: "Best handheld ham radios", url: /best-handheld-ham-radios/ }
  - { title: "Best 2 m / 70 cm ham antennas", url: /best-ham-radio-antennas/ }
  - { title: "Police scanner vs GopherTrunk", url: /police-scanner-vs-sdr/ }
cite_urls:
  - https://spectrum.ieee.org/quansheng-uv-k5-hacking
  - https://github.com/egzumer/uv-k5-firmware-custom
faq:
  - q: "What is the Quansheng UV-K5 known for?"
    a: "Two things: a receiver that tunes far beyond the ham bands for the price (the Amazon listing gives 50–600 MHz, including AM on the 108–136 MHz air band), and firmware that hobbyists have opened up. IEEE Spectrum called it 'the most hackable handheld ham radio yet' in 2024. Community builds add features such as a spectrum display, better AM reception and SSB demodulation."
  - q: "Do I need a license to use a UV-K5?"
    a: "To listen, no. To transmit on the amateur bands in the United States, yes: an FCC amateur license, Technician class or higher. A license covers amateur frequencies only. It does not authorize transmitting on aviation, marine, public-safety, business or GMRS frequencies with this radio, whatever the firmware allows."
  - q: "Is custom firmware safe to install?"
    a: "It is at your own risk. A widely cited project, egzumer's, says so in its README: 'Use this firmware at your own risk (entirely)', with a warning that it 'may even brick your radio'. Match the firmware to your exact hardware; several versions of the radio are sold under similar names, and newer revisions have separate firmware projects."
  - q: "Can the UV-K5 receive digital voice such as P25 or DMR?"
    a: "No. It is an analog radio. It has no vocoder and cannot follow trunked systems. For P25, DMR and NXDN you need a digital scanner or an SDR with decoding software such as GopherTrunk."
  - q: "What is the difference between the UV-K5, UV-K5(8) and UV-K6?"
    a: "They are case and trim variants of one radio family, and sellers use the names loosely. The egzumer firmware project describes itself as covering the 'UV-K5/K6/5R'. Check the exact model and hardware version of the unit you receive before flashing anything."
  - q: "UV-K5 or an RTL-SDR for listening?"
    a: "For listening alone, an RTL-SDR dongle at about the same price receives a wider range, shows a real waterfall on a computer, and with free software decodes digital voice the UV-K5 cannot. The UV-K5 wins when you want a self-contained handheld, or when you hold a ham license and want to transmit."
---
**The Quansheng UV-K5** is a **$30 handheld transceiver** that became popular for
two reasons: its receiver tunes well outside the ham bands, and hobbyists worked
out how to replace its firmware.[^ieee] The current Amazon listing is for the
**UV-K5(8)** variant and gives receive coverage of **50–600 MHz**, with **AM on
the 108–136 MHz air band**, 200 channels and USB-C charging. It is an analog
radio with no digital voice, and transmitting with it needs a license and stays
inside the amateur bands.

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0CMPD7TQM?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Wide receive for $30:** 50–600 MHz per the listing, AM air band included.
**Open to modification:** community firmware adds a spectrum display, SSB
receive and more, at your own risk. **Analog only:** no
[P25](/reference/project-25/), [DMR](/reference/dmr/) or
[NXDN](/reference/nxdn/). **Transmitting needs an amateur license** and is legal
only on amateur frequencies. **For pure listening**, a
[$30–40 RTL-SDR](/reference/rtl-sdr/) covers more and decodes digital with free
software. **Same class as the [Baofeng UV-5R](/reference/baofeng-uv-5r/)**; the
community firmware is the main difference.
</div>

## Overview

On the surface the UV-K5 is one more inexpensive dual-band handheld in the mould
of the [Baofeng UV-5R](/reference/baofeng-uv-5r/): a keypad, an LCD, a
removable Li-ion pack and a rubber antenna. The Amazon listing for the UV-K5(8)
describes a handheld for licensed amateur operators with channel scanning, dual
watch, voice prompts, a desktop charger plus a USB-C charging port, and 200
memory channels. It also states that the radio is not waterproof.

What set it apart was a receiver that covers a continuous sweep of VHF and UHF.
The listing breaks receive-only coverage into 50–76, 76–108, 108–136 (AM),
136–174, 174–350, 350–470 and 470–600 MHz. That takes in FM broadcast, the
civil air band, marine VHF, railroad, NOAA weather and a good deal of business
and public-safety spectrum, all as analog signals.

## The firmware scene

In March 2024 IEEE Spectrum published a hands-on piece titled "The Most
Hackable Handheld Ham Radio Yet", in which the author bought a UV-K5 for $30 and
modified it.[^ieee] The article describes a browser-based patcher and flasher
that writes firmware over the ordinary USB programming cable, and lists the
kinds of changes people make: a spectrum analyzer with adjustable bandwidth and
automatic tuning to detected peaks, text messaging between radios, improved AM
reception, and cosmetic changes such as fonts and the start-up screen.

A widely cited open firmware is maintained by a developer known as egzumer. Its
README describes it as an "open re-implementation of the Quansheng UV-K5/K6/5R
v2.1.27 firmware", built on earlier community work, and lists a fix that
improves AM reception, an optional spectrum analyzer, SSB demodulation, faster
scanning, a signal-strength meter and configurable buttons.[^egzumer]

Three cautions belong next to that list:

- **It is at your own risk.** The README says exactly that, and warns the
  firmware may brick the radio.
- **Hardware versions differ.** Radios sold as UV-K5, UV-K5(8), UV-K6 and
  similar names are closely related, and newer hardware revisions have their
  own firmware projects. Confirm what you have before flashing.
- **Firmware does not change the law.** IEEE Spectrum notes that the stock
  firmware blocks transmitting on the aviation band "to prevent illegal and
  hazardous interference", and that a patch can remove the block. Removing it
  does not make such transmissions legal.

## What it hears — and what it can't

- **Hears:** analog FM across 50–600 MHz and AM on the air band, per the
  listing. With suitable community firmware, SSB signals within its range as
  well.
- **Cannot hear:** any digital voice. No [P25](/reference/project-25/),
  [DMR](/reference/dmr/), [NXDN](/reference/nxdn/), D-STAR or System Fusion, and
  no [trunked systems](/reference/trunked-radio/).
- **Not a scanner replacement.** It scans memory channels, but it has no
  service searches, no trunk tracking and far fewer channels than a dedicated
  scanner such as the [BC125AT](/reference/uniden-bc125at/).

## Transmitting and licensing

Listening needs no license. Transmitting does. In the United States an amateur
license, Technician class or higher, covers the amateur allocations inside this
radio's range, including 144–148 MHz and 420–450 MHz. It does not cover
anything else the radio can physically reach. GMRS, marine, aviation,
business and public-safety frequencies each have their own rules and their own
approved equipment. The [legal and ethical monitoring](/learn/rf-sdr/legal-ethical/)
lesson goes through the basics.

## GopherTrunk alternative

For someone who wants to listen and has no plans to transmit, the comparison
that matters is with a receiver, not another transceiver. An
[RTL-SDR](/reference/rtl-sdr/) dongle costs about the same as a UV-K5. Plugged
into a computer it tunes a wider range, shows a full waterfall, and with free
**GopherTrunk** decodes [P25](/reference/project-25/), [DMR](/reference/dmr/)
and [NXDN](/reference/nxdn/), follows trunked systems, and records each call.

The UV-K5 offers what the dongle cannot: it is self-contained, runs on its own
battery, and can transmit when you are licensed. Many people end up
with both.

## Who it's for

- **Buy the UV-K5** if you want a cheap handheld to carry for analog listening,
  you are studying for or hold a ham license, or you enjoy tinkering with
  firmware.
  <a class="btn btn--buy" href="https://www.amazon.com/dp/B0CMPD7TQM?tag=gophertrunk-20" rel="nofollow sponsored noopener">View on Amazon &rarr;</a>
- **Consider the [Yaesu FT-60R](/reference/yaesu-ft-60r/)** if you want a
  handheld from an established amateur-radio maker; see the
  [best handheld ham radios](/best-handheld-ham-radios/) guide.
- **Add a better antenna** either way; the
  [2 m / 70 cm antenna guide](/best-ham-radio-antennas/) covers handheld whips.
- **Buy an [RTL-SDR](/reference/rtl-sdr/) instead** if listening to digital or
  trunked systems is the goal.

## Bottom line

The UV-K5 is a cheap analog handheld with unusually wide receive coverage and a
community that keeps finding new things for it to do. Treat it as a fun,
inexpensive radio to learn on. Keep the limits in view: no digital voice, a
real risk when flashing firmware, and a license that authorizes amateur
frequencies and nothing more.

## Sources

[^ieee]: [The Most Hackable Handheld Ham Radio Yet](https://spectrum.ieee.org/quansheng-uv-k5-hacking) — Stephen Cass, IEEE Spectrum, 27 March 2024, on the $30 purchase price, the browser-based flasher, the features modified firmware adds, and the stock aviation-band transmit block. Receive ranges, channel count, charging and accessories are from the UV-K5(8) Amazon listing, checked 2026-12-18.
[^egzumer]: [egzumer/uv-k5-firmware-custom](https://github.com/egzumer/uv-k5-firmware-custom) — project README, on what the firmware is, its feature list, and its use-at-your-own-risk warning.
