---
slug: encrypted-call-handling
title: Encrypted-call handling
entry_type: term
category: fn-config
description: "Encrypted-call handling is GopherTrunk's per-system encrypted_calls policy for spending scarce voice SDRs on encrypted traffic, shaped by when encryption is actually detectable and by the skip_encrypted and metadata-mode traps worth knowing in advance."
keywords: encrypted_calls, data_calls, skip_encrypted, metadata_follow_ms, recheck_ms, encryption policy, algorithm id, key id, talker alias, webhook, p25 encryption
aka: [encrypted_calls policy, encryption policy, metadata follow mode]
infobox:
  - { label: Type, value: Config policy }
  - { label: Modes, value: follow / metadata / ignore }
  - { label: Scope, value: "Per system, on each trunking.systems entry" }
  - { label: Key fact, value: Encryption is often only revealed mid-call }
see_also: [p25-encryption, p25-algorithm-id, key-id-algid, encryption, p25-talker-alias, p25-encryption-sync, p25-phase-2, wideband-voice-taps]
related_reading:
  - { title: "From the Issue Tracker, Part 3: Encrypted, Says Who — Four Layers Between a Flag and Its Metadata", url: /blog/solution-postmortem/from-the-issue-tracker-03-phase2-encryption-metadata/ }
cite_urls:
  - https://github.com/MattCheramie/GopherTrunk/issues/711
  - https://github.com/MattCheramie/GopherTrunk/issues/897
  - https://github.com/MattCheramie/GopherTrunk/issues/813
  - https://github.com/MattCheramie/GopherTrunk/issues/1475
---

**Encrypted-call handling** is the per-system policy for how scarce voice SDRs are spent on
[encrypted](/reference/encryption/) traffic, configured in the `encrypted_calls` block on
each `trunking.systems[]` entry. Without a policy, a heavily encrypted system ties up the
whole voice pool recording noise while clear calls on other systems starve
([#711](https://github.com/MattCheramie/GopherTrunk/issues/711)). The block is deliberately
per-system — it moved there from a global key as a breaking change — so one system can run
`metadata` while another runs `follow` or `ignore`.

- `mode: follow` (default) — hold a voice SDR for the full encrypted call, like a clear call.
- `mode: metadata` — follow briefly so traffic-channel metadata (talker alias, source RID,
  [encryption sync](/reference/p25-encryption-sync/)) is captured, then release the tuner.
  The release fires when the alias completes or after `metadata_follow_ms`, whichever comes
  first (0 uses the 1500 ms engine default).
- `mode: ignore` — never tie up a voice SDR on an encrypted call.

A call whose key you hold (a matching `encryption_keys` entry) is exempt and always followed.
The grant seldom names the key; the voice channel does, in its encryption sync. So under
`ignore`, on a system with `encryption_keys`, a call flagged encrypted is followed until its key is
named: your key keeps it, another key ends it. A call whose key is never named (no encryption sync
decoded) is followed to its end, as under `follow`. On a system with no keys an encrypted grant is
not followed at all. The keys GopherTrunk applies in-process (P25 ADP / DES / AES, DMR Enhanced
Privacy, the NXDN scrambler) are listed in [encryption](/dmr-encryption.html).

## Encryption is often not known at grant time

The policy cannot be a grant-time-only check. Where the encrypted flag actually appears:

- **P25 Phase 2 full grants** signal encryption in the grant's service options — known up front.
- **P25 Phase 1** reveals it mid-call, in the LDU2 encryption sync.
- **P25 Phase 2 compressed grants** arrive with no source and `encrypted: false`; the real
  state lands mid-call via a source update ([#897](https://github.com/MattCheramie/GopherTrunk/issues/897)).

So `ignore` and `metadata` must be able to release a tuner that is *already bound* when the
mid-call update arrives — and any consumer of call records must expect the encrypted flag to
change after the call starts. That is exactly what bit the webhook: it was built from a
grant-time snapshot while the history API used the backfilled end-of-call state, so the
webhook reported `encrypted: false` forever until the recorder learned to mirror mid-call
facts onto its session ([#897](https://github.com/MattCheramie/GopherTrunk/issues/897)).

## The control channel keeps repeating the grant

A P25 control channel repeats a call's grant for as long as the call is up, so that a radio
that tuned in late still finds it. Most repeats are the *update* form, which names a channel
and a talkgroup and nothing else: no service options, no radio. To the engine such a grant
looks clear whatever the call is.

Until [#1475](https://github.com/MattCheramie/GopherTrunk/issues/1475) the engine kept no
record of a call the policy had turned away, so each repeat started the same transmission
again as a new call:

- under `ignore`, one encrypted transmission became a string of calls about 0.4 s long (the
  time it takes the voice channel to show the encryption sync), each a row in History;
- under `metadata`, each repeat started another follow window, so the voice SDR the mode
  exists to free was held for nearly the whole transmission.

The engine now remembers a P25 transmission it has found to be encrypted, by system,
talkgroup, timeslot and frequency, for `recheck_ms` (default 4000 ms). A grant that matches
is not followed again. The memory is deliberately short and deliberately easy to override,
because a talkgroup can carry a clear reply right after an encrypted transmission:

| The next grant | What the engine does |
| --- | --- |
| Update form (no radio, no service options) inside the time | Not followed: it is a repeat |
| Names **another radio** than the one that was transmitting | Followed at once: another transmission |
| Says the call is **clear**, in a form that carries service options | Followed at once, unless the control channel already said that about a transmission the voice channel then showed to be encrypted |
| On another frequency or timeslot | Followed at once: another channel assignment |
| Emergency | Followed, as emergency grants bypass the policy everywhere else |
| Any grant after the time is up | Followed. If the transmission is still encrypted it is turned away again and remembered for another `recheck_ms` |

The last row is the backstop. The time is not extended by the repeats it skips, so a clear
transmission that none of the other rows announced is picked up at most `recheck_ms` after
the encrypted one was last looked at. OP25 treats an encrypted talkgroup the same way: it
skips it for 4 seconds and then looks again.

```yaml
trunking:
  systems:
    - name: County P25
      encrypted_calls:
        mode: ignore
        recheck_ms: 4000    # 0 = this default; -1 = follow every repeat again, as before
```

What to expect from it:

- A long encrypted transmission is one short call in History per `recheck_ms`, not one per
  repeated grant. A longer time means fewer of them and a longer wait before a clear reply
  that nothing announced is heard.
- Under `metadata`, each look at the transmission is one follow window (`metadata_follow_ms`),
  so the talker alias and source radio get one window per `recheck_ms` to arrive, where the
  repeats used to start window after window.
- On a system with `encryption_keys`, a call that was ended before the voice channel named
  its key is not remembered: the engine cannot tell yet whether it is one you hold the key
  for.
- Only P25 (Phase 1 and Phase 2). Other protocols are followed as before.
- A skipped grant is logged at debug level (`grant repeats a transmission already found
  encrypted; not followed again`), and the daemon names the systems and their recheck time
  once at start-up.

## Traps

| Symptom | Looks like | Actually | Fix / check |
| --- | --- | --- | --- |
| A mostly-encrypted talkgroup fills History with sub-second calls ended `encrypted` | Many short transmissions | One transmission, followed again on every repeat of its grant ([#1475](https://github.com/MattCheramie/GopherTrunk/issues/1475)) | Fixed by the memory above; `recheck_ms` sets how often a long one is looked at again |
| No completed-call webhook for encrypted calls | Webhook or policy bug | `recordings.skip_encrypted: true` discards the call **without publishing CallComplete** — it silences the webhook and Rdio Scanner backends too ([#897](https://github.com/MattCheramie/GopherTrunk/issues/897)) | Keep `skip_encrypted: false` if downstream consumers need encrypted-call events |
| Webhook says `encrypted: false`, history says `true` | Data corruption | Two snapshots of one call: stale grant-time state vs backfilled mid-call state ([#897](https://github.com/MattCheramie/GopherTrunk/issues/897)) | Fixed; a reminder that the flag legitimately changes mid-call |
| `metadata` mode still starves the tuner pool | Policy not applied | On some systems the talker alias **never completes**, so nothing triggers the early release and the call is followed to timeout — reproducing the starvation the mode was built to solve ([#711](https://github.com/MattCheramie/GopherTrunk/issues/711)) | `metadata_follow_ms` is the backstop; keep it modest (1500–2000 ms) |
| Aliases truncated / failing CRC in metadata mode | Decode problem | Releasing too early: on Phase 2 the alias arrives during call *hangtime*, not at call start ([#711](https://github.com/MattCheramie/GopherTrunk/issues/711)) | Allow 1500–2000 ms so the full alias block sequence lands |
| `encrypted: true` but no `algorithm_id`/`key_id` | Missing feature | Normal on some traffic: the encrypted flag and the ALGID/KID travel separately, and the IDs are gated to known TIA-102 algorithm values so bit-error garbage is not published ([#813](https://github.com/MattCheramie/GopherTrunk/issues/813)) | Absent IDs with a true flag is a valid, honest state |

## Metadata that survives encryption

The [talker alias](/reference/p25-talker-alias/) rides link control *outside* the encrypted
voice payload, which is why `metadata` mode can harvest it from encrypted calls at all
([#711](https://github.com/MattCheramie/GopherTrunk/issues/711)). Two caveats:

- Timing: on Phase 2 it arrives as FACCH-S blocks during hangtime, hence the follow window above.
- Reliability: the alias passes through a vendor cipher that can launder bit errors into a
  plausible-but-wrong name; decodes that trip the plausibility checks are flagged
  (`talker_alias_unreliable` on the RID API) rather than silently published
  ([#711](https://github.com/MattCheramie/GopherTrunk/issues/711)).

The [algorithm ID](/reference/p25-algorithm-id/) and [key ID](/reference/key-id-algid/) have
their own hard-won path: on [P25 Phase 2](/reference/p25-phase-2/) they ride the MAC_PTT
message, and after a stretch where field decodes produced uniformly smeared garbage values,
the composer now validates the ALGID against the TIA-102 algorithm registry before
publishing — an unknown ID is withheld, not guessed
([#813](https://github.com/MattCheramie/GopherTrunk/issues/813)). So a populated
`algorithm_id` is a claim with evidence behind it, and its absence on an encrypted call is
information, not a bug.

## Data calls: the sibling policy

Data (non-voice) grants have a policy of their own, `data_calls`, on the same
`trunking.systems[]` entry ([#1429](https://github.com/MattCheramie/GopherTrunk/issues/1429)).
Today the only decoder that flags a data grant is P25 Phase 1, for SNDCP data channel grants.
A data call carries no audio, but under the default it takes a voice SDR for the whole call,
and on a busy system data grants can outnumber clear voice calls several to one.

- `mode: follow` (default) — take a voice SDR for the data call, like a voice grant.
- `mode: metadata` — never take one; log each data grant once at INFO (the control channel
  repeats a grant while the session runs, and the repeats are not logged again).
- `mode: ignore` — never take one; log at DEBUG only.

Unlike `encrypted_calls: metadata` there is nothing to follow briefly for: a data channel has
no talker alias to harvest. Either skipping mode leaves the grant on the events stream and the
grant webhook, writes no call-log row and no recording, and follows emergency grants anyway.

```yaml
trunking:
  systems:
    - name: County P25
      data_calls:
        mode: metadata
```

## Provenance

- [#711](https://github.com/MattCheramie/GopherTrunk/issues/711) — the `encrypted_calls` policy, mid-call detection requirement, hangtime alias timing, the never-completing-alias failure, and the alias reliability flag.
- [#897](https://github.com/MattCheramie/GopherTrunk/issues/897) — the stale-snapshot webhook bug and the `skip_encrypted` webhook-suppression trap.
- [#1429](https://github.com/MattCheramie/GopherTrunk/issues/1429) — the `data_calls` policy for data grants.
- [#813](https://github.com/MattCheramie/GopherTrunk/issues/813) — where Phase 2 ALGID/KID really live and the validity gate that keeps garbage IDs out of the API.
- [#1475](https://github.com/MattCheramie/GopherTrunk/issues/1475) — calls ended as encrypted but stored as clear, and the repeated grants that turned one encrypted transmission into many calls (`recheck_ms`).
