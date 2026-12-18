---
layout: page
title: "GopherTrunk Android Phone Kit — Parts List for Termux and an RTL-SDR"
description: "A priced parts list for running GopherTrunk on an Android phone in Termux — an RTL-SDR, the right USB OTG adapter for your phone's port, a compact antenna, and the limits the Termux docs list."
keywords: GopherTrunk Android, Termux SDR, RTL-SDR Android phone, USB OTG SDR adapter, rtl_tcp Android driver, phone SDR kit, wireless M-Bus phone receiver, portable spectrum sweep Android
permalink: /gophertrunk-android-build/
nav_group: Hardware
affiliate: true
faq:
  - q: "What do I need to run GopherTrunk on an Android phone?"
    a: "An Android 5.0 or later phone with the Termux app, an RTL-SDR dongle, a USB OTG adapter that fits the phone's port, and an antenna. With a phone you already own, the kit is about $55 to $60."
  - q: "Which OTG adapter do I need?"
    a: "It depends on the phone's port. A phone with a USB-C port needs a USB-C to USB-A adapter. An older phone with a micro-USB port needs a micro-USB OTG cable. Both give the dongle a full-size USB socket to plug into."
  - q: "Can I listen to calls on the phone's speaker?"
    a: "No. Android does not give Termux programs access to the sound hardware, so the daemon runs without live audio. Recordings, the web console and the command-line tools still work."
  - q: "What works well on a phone?"
    a: "The command-line tools: a spectrum power sweep and the Wireless M-Bus meter receiver both run in Termux and have been used on real phones. The full daemon also runs, with the dongle listed as an rtl_tcp device."
  - q: "Will my old phone be fast enough?"
    a: "Maybe not at the full rate. The Termux page warns that an older phone may struggle at 2.4 MS/s. In measurements on the project's issue tracker, a Galaxy S5 kept up at that rate and a Galaxy S5 Neo managed about 38 percent of it. Lowering the sample rate fixes it."
  - q: "Does the phone need to be rooted?"
    a: "No. Without root, an rtl_tcp driver app owns the dongle and GopherTrunk connects to it on a local port. With root, GopherTrunk can open the dongle directly."
---

# GopherTrunk Android Phone Kit

**An Android phone, an [RTL-SDR](/reference/rtl-sdr/) and a USB OTG adapter run
GopherTrunk's tools from a pocket.** GopherTrunk publishes [Android](/reference/android/)
builds for [Termux](/termux.html); the hardware to go with a phone you own is about
**$55 to $60**.

<div class="tldr" markdown="1">
<span class="tldr__label">Key takeaways</span>
**Phone:** Android 5.0 or later, with Termux. **Receiver:** an
[RTL-SDR Blog V3 kit](/reference/rtl-sdr/) (~$48) with its dipole and tripod.
**Adapter:** a USB OTG adapter for your phone's port (~$7 to $10). **How it connects:**
an [rtl_tcp](/reference/rtl-tcp/) driver app owns the dongle and GopherTrunk connects to
it. **Limits:** no live audio, and older phones may need a lower sample rate.
</div>

> **What is confirmed.** The [Termux page](/termux.html) asks for reports from real
> devices. The [power sweep](/power-sweep.html) and
> [Wireless M-Bus](/wmbus.html) pages record runs on real phones: a Galaxy S5 kept up
> at 2.4 MS/s, and a Galaxy S5 Neo managed about 38 % of that rate. Those are reports
> for the command-line tools. This page does not claim the full scanner daemon is
> proven on a phone.

## The complete parts list

| # | Item | Why | Pick | Approx $ |
|---|---|---|---|---|
| 1 | **Android phone** | Runs GopherTrunk in Termux | One you own (Android 5.0 or later) | $0 |
| 2 | **SDR dongle with dipole** | The radio and a compact antenna | [RTL-SDR Blog V3 kit](/reference/rtl-sdr/) | ~$48 |
| 3 | **USB OTG adapter** | Gives the dongle a USB socket on the phone | USB-C adapter or micro-USB OTG cable | ~$7–10 |
| + | **USB extension cable** (optional) | Moves the dongle away from the phone's noise | [USB extension cable](/reference/usb-extension-cable/) | varies |

**Running total: about $55 to $60 with a phone you own.**

## The picks

<div class="pick-cards" markdown="0">
<div class="pick-card pick-card--top">
<span class="pick-card__badge">The receiver</span>
<h3>RTL-SDR Blog V3 with dipole kit</h3>
<p class="pick-card__price">around $48</p>
<p>The dongle plus a dipole with a small tripod and a suction mount, which pack into a bag. GopherTrunk's hardware page lists the RTL-SDR Blog V3 among its tested dongles.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">V3 kit on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/rtl-sdr/">RTL-SDR details</a> · <a href="/gophertrunk-portable-build/">portable build</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Phones with USB-C</span>
<h3>Anker USB-C to USB-A adapter (2-pack)</h3>
<p class="pick-card__price">around $10</p>
<p>A USB-C plug on one side and a full-size USB-A socket on the other. Plug it into the phone and the dongle into it.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B08HZ6PS61?tag=gophertrunk-20" rel="nofollow sponsored noopener">Adapter on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/reference/usb/">USB details</a></p>
</div>
<div class="pick-card">
<span class="pick-card__badge">Phones with micro-USB</span>
<h3>UGREEN micro-USB OTG cable</h3>
<p class="pick-card__price">around $7</p>
<p>A short cable with a micro-USB plug and a USB-A socket, for older phones. Its listing notes that it cannot charge the phone while a device is attached.</p>
<a class="btn btn--buy" href="https://www.amazon.com/dp/B00LN3LQKQ?tag=gophertrunk-20" rel="nofollow sponsored noopener">OTG cable on Amazon &rarr;</a>
<p class="pick-card__note"><a href="/termux.html">Termux setup</a></p>
</div>
</div>

## How the phone reaches the dongle

A Termux program cannot open a USB device on an unrooted phone. The
[Termux page](/termux.html) describes the route that works:

1. Install an rtl_tcp driver app, such as "Rtl-sdr driver" from F-Droid.
2. Plug the dongle into the phone through the OTG adapter, start the app's server and
   grant it USB access. By default it listens on `127.0.0.1:1234`.
3. Point GopherTrunk at that address with `-rtltcp`, or list it under `sdr.rtl_tcp`
   for the daemon.

On a rooted phone GopherTrunk can open the dongle itself, with no driver app.

## What to run on it

- **A spectrum sweep.** `./gophertrunk power -rtltcp 127.0.0.1:1234 -f 88M:108M:10k -i 30 -out fm.csv`
  logs signal power across a band to a CSV file. See the
  [power sweep page](/power-sweep.html).
- **Utility meters.** `./gophertrunk wmbus -rtltcp 127.0.0.1:1234` receives
  [Wireless M-Bus](/reference/wireless-mbus/) meter telegrams at 868.95 MHz, the band
  used in Europe. Set the dipole's short elements to about 8 cm. See the
  [Wireless M-Bus page](/wmbus.html).
- **The daemon.** It runs with the dongle listed under `sdr.rtl_tcp`, and the
  [web console](/web.html) and recordings work. Live audio does not.

## Limits to plan around

- **No live audio.** Android gives Termux no access to the sound hardware. Set
  `audio.enabled: false` and listen to recordings instead.
- **CPU.** If GopherTrunk warns that it is dropping IQ, lower the sample rate.
- **Screen off.** Android throttles Termux when the screen goes off or the app is in
  the background. Keep the screen on, run `termux-wake-lock` before a long session,
  and exempt Termux from battery optimisation.
- **Battery.** The phone powers the dongle, so the battery drains faster than usual.
- **Noise.** A phone next to the dongle can add interference. If decoding is poor,
  move the dongle away on a short USB extension cable.

## Where to buy

Start with the [**RTL-SDR Blog V3 kit**](https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$48), then add the adapter for your phone's port: the
[**Anker USB-C to USB-A adapter**](https://www.amazon.com/dp/B08HZ6PS61?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$10) or the
[**UGREEN micro-USB OTG cable**](https://www.amazon.com/dp/B00LN3LQKQ?tag=gophertrunk-20){:rel="nofollow sponsored noopener"}
(~$7).

<a class="btn btn--buy" href="https://www.amazon.com/dp/B0BMKB3L47?tag=gophertrunk-20" rel="nofollow sponsored noopener">Check price on Amazon &rarr;</a>

*As an Amazon Associate, GopherTrunk earns from qualifying purchases — at no extra cost to
you. It never changes what we recommend.*

## Bottom line

A **dongle kit and the right OTG adapter** turn a phone you own into a pocket receiver
for about **$55 to $60**. It suits the command-line tools best: sweeps and meter
reading. For a field scanner with live audio, a laptop or Raspberry Pi is the better
host; see the [portable build](/gophertrunk-portable-build/), and compare every setup
on the [build-lists hub](/gophertrunk-build-lists/).
