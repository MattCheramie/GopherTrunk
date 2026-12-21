package composer

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	gtlog "github.com/MattCheramie/GopherTrunk/internal/log"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25"
	"github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1"
	p25p1rx "github.com/MattCheramie/GopherTrunk/internal/radio/p25/phase1/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
	"github.com/MattCheramie/GopherTrunk/internal/voice/cryptocap"
)

// p25p1VoiceIntermediateHz is the rate the wideband IQ is decimated to
// before the P25 Phase 1 receiver runs. 48 kHz gives the 4800-baud
// C4FM symbol stream 10 samples per symbol — ample for the receiver's
// RRC matched filter and Mueller-Müller clock recovery.
const p25p1VoiceIntermediateHz = 48_000

// p25p1DeviationHz is the C4FM peak frequency deviation at symbol ±3
// per TIA-102.BAAA. It calibrates the receiver's 4-level slicer.
const p25p1DeviationHz = 1800.0

// p25p1ChannelSelectHz caps the voice front-end channel filter at half the
// 12.5 kHz P25 channel spacing. A wideband DDC voice tap hands the chain a
// stream already at the intermediate rate but band-limited only to the tap's
// output Nyquist (~±24 kHz), NOT to a single 12.5 kHz channel — so the old
// pass-through front end fed that whole ±24 kHz span into the receiver's FM
// discriminator, where the capture effect locks onto a stronger ±12.5 kHz
// neighbour during the wanted talker's syllable gaps. That decodes foreign
// talkgroups (gated out → short recordings) and raises in-band interference
// (garbled audio) versus SDRTrunk's per-channel channelizer. Filtering to
// ±6.25 kHz drops an adjacent channel centred at ±12.5 kHz deep into the
// 81-tap front end's stopband (~>80 dB) while the wanted C4FM (Carson
// bandwidth ≈ ±4.2 kHz) passes flat.
const p25p1ChannelSelectHz = 6250.0

// newP25P1VoiceFrontEnd builds the channel-select + decimation front end for
// the P25 Phase 1 voice chain. On the dedicated-tuner path (iqHz well above
// the intermediate rate) the decimating FIR already band-limits to the
// operator voice bandwidth as it decimates, so it is left unchanged. On the
// pass-through path (a wideband DDC tap already at the intermediate rate,
// decim==1) the old front end applied NO filter at all; this now channel-
// selects to ±min(bw, p25p1ChannelSelectHz) before the receiver's FM
// discriminator so adjacent channels can't leak in. Factored out so the
// selectivity is unit-testable without the full IQ → LDU pipeline.
func newP25P1VoiceFrontEnd(iqHz float64, bw uint32) *decimatingFIR {
	return newVoiceFrontEnd(iqHz, bw, p25p1VoiceIntermediateHz, p25p1ChannelSelectHz)
}

// resolveP25Phase1DemodMode parses the system-level
// p25_phase1_demod_mode string carried on the grant into a receiver
// mode. Unknown values warn-log and fall back to C4FM so a typo doesn't
// silently kill a previously-working system; empty is the canonical
// default. Factored out so the wiring is unit-testable independently
// of the full IQ → LDU pipeline (issue #356 follow-up).
func (c *Composer) resolveP25Phase1DemodMode(serial, mode string) p25p1rx.DemodMode {
	parsed, ok := p25p1rx.ParseDemodMode(mode)
	if !ok {
		c.log.Warn("composer: unrecognised p25_phase1_demod_mode; voice chain falling back to c4fm",
			"serial", serial, "value", mode)
	}
	return parsed
}

// runP25Phase1VoiceChain consumes IQ for one P25 Phase 1 voice call. It
// decimates the wideband IQ to a C4FM-friendly rate, recovers the dibit
// stream with the Phase 1 receiver, assembles complete 1728-bit LDUs,
// and for each LDU extracts its 9 IMBE voice frames and appends them to
// the recorder's .raw sidecar.
//
// demodMode is the raw system-level p25_phase1_demod_mode string from
// the grant ("c4fm" / "cqpsk" / ""). An empty or unrecognised value
// preserves the legacy C4FM path; "cqpsk" / "lsm" / "linear" routes
// voice IQ through the linear-CQPSK path required for sites that
// transmit a linear/LSM modulation. Without this the voice chain was
// hardcoded to C4FM regardless of the system setting and never decoded
// LDUs on CQPSK sites (issue #356 follow-up).
//
// The recorder maps protocol "p25" to the pure-Go IMBE vocoder
// (voice.DefaultVocoderForProtocol), so WriteRawFrame here decodes each
// 11-byte frame to PCM and into the call's WAV.
func (c *Composer) runP25Phase1VoiceChain(ctx context.Context, serial, system string, iqCh <-chan []complex64, iqHz float64, demodMode string, grantTG uint32, callID uint64, patched []uint32, done chan<- struct{}) {
	defer close(done)
	defer gtlog.Recover(c.log, "voice-chain-p25p1:"+serial, nil)

	// Shared boundary controller: universal hangtime end-of-call,
	// talkgroup gating (so a different talkgroup on a shared voice
	// frequency is never appended), and per-transmission file splitting.
	bt := c.newBoundaryTracker(serial, grantTG, patched)
	go bt.run(ctx)

	// Front-end decimator: an 81-tap anti-alias FIR that convolves ONLY at
	// the output positions, replacing the old full-rate FIR + every-Nth-
	// sample decimation that filtered every input sample and discarded ~98%
	// of the result. At 2.4 MS/s that wasted ~194M MACs/sec per voice call
	// and starved the live IQ consumer until the SDR dropped chunks. Same
	// coefficients and same kept samples as before, so the decode is
	// byte-for-byte unchanged — only the wasted work is removed. decim==1 (a
	// source already at the intermediate rate — a wideband DDC voice tap) is
	// NOT a pass-through: it still channel-selects to a single P25 channel
	// before the FM discriminator (see newP25P1VoiceFrontEnd /
	// p25p1ChannelSelectHz) so an adjacent ±12.5 kHz channel can't capture the
	// demod during the wanted talker's gaps.
	fe := newP25P1VoiceFrontEnd(iqHz, c.bw)
	symbolHz := fe.OutRateHz()

	mode := c.resolveP25Phase1DemodMode(serial, demodMode)

	// Autotune: pre-rotate the voice IQ by this dongle's running-average
	// carrier-error correction so the receiver's AFC starts near lock, then
	// fold the residual back into the average at end-of-call. atManager is
	// nil when sdr.autotune is off (or on the CQPSK path the average stays
	// 0), in which case atNCO stays nil and the loop below is byte-exact
	// with the pre-autotune behaviour. The correction is captured once at
	// call start; the +offset convention matches the control decoder's DDC.
	atManager := c.autotune.Get(serial)
	var (
		atNCO     *dsp.NCO
		atApplied int
	)
	if atManager != nil {
		// Correction() is 0 until the running average has warmed up, so the
		// first few calls on a fresh dongle apply nothing rather than chasing
		// a single noisy measurement.
		atApplied = atManager.Correction()
		if atApplied != 0 {
			atNCO = dsp.NewNCO(float64(atApplied), symbolHz)
		}
	}

	// Surface the resolved demod mode + sample rates once per call so an
	// operator can confirm from logs that voice grants are running the
	// same demod mode the CC pipeline already prints at startup
	// (ccdecoder: p25/phase1 pipeline configured demod=…). Issue #356
	// follow-up: a field log showed the CC locked on cqpsk but gave no
	// way to verify the voice chain wasn't silently still on c4fm.
	// Mirrors the Phase 2 chain's "composer: p25p2 voice chain started"
	// line.
	c.log.Info("composer: p25p1 voice chain started",
		"serial", serial, "demod_mode", mode,
		"iq_rate_hz", iqHz, "symbol_rate_hz", symbolHz)

	rs, _ := c.sink.(rawFrameSink)
	// ers, when the sink supports it, carries the per-frame FEC corrected-bit
	// count to the IMBE decoder's adaptive smoothing (P25 Phase 1 only).
	ers, _ := c.sink.(errAwareRawSink)
	// cas, when the sink supports it, additionally carries this call's
	// CallID so the recorder fences stale frames from a previous call on a
	// reused tap serial (voice-tap mix-up). Preferred over ers when present.
	cas, _ := c.sink.(callAwareRawSink)
	// encTrack decides each transmission's encryption state from its LDU2
	// Encryption Syncs (first ES after a terminator trusted, a mid-over
	// change only on two agreeing ES) and gates the bus publish.
	encTrack := newP25p1EncTracker(c.splitTx)
	// aliasBuf reassembles the per-call Motorola voice-channel
	// talker alias (LCO 0x15 header + N × LCO 0x17 data blocks).
	// Distinct from the Motorola vendor TSBK form on the control
	// channel, which phase1.TalkerAliasAssembler still handles. One
	// buffer per voice chain — each chain handles exactly one call's
	// worth of LDU1s.
	aliasBuf := phase1.NewMotorolaTalkerAliasBuf(nil)
	// lastSourceID is the most recently observed SourceID from an
	// LCO-0 (group voice channel user) LC on this chain. The alias
	// LCs (0x15/0x16/0x17) carry only payload bytes — no SourceID —
	// so the voice channel's own LCO-0 LCs are how we tag a decoded
	// alias with the right radio.
	var lastSourceID uint32
	// publishSource backfills the call's source radio from an LCO-0 link
	// control. A grant set up by a Group Voice Channel Update – Explicit
	// (opcode 0x03) carries no source unit, so the voice channel's LC is
	// the only place the keyed radio is named (#1242: every call on such a
	// site logged SRC=0). Published only when the source changes — every
	// LDU1 repeats the same LC — so a reply from another radio still
	// updates it. The engine's backfill is additive.
	var publishedSourceID uint32
	publishSource := func(src uint32) {
		if src == 0 || src == publishedSourceID {
			return
		}
		publishedSourceID = src
		c.publishCallSource(trunking.CallSourceUpdate{
			DeviceSerial: serial,
			SourceID:     src,
			At:           time.Now().UTC(),
		})
	}
	// publishMotorolaAlias surfaces a completed voice-channel talker
	// alias on the bus (the affiliation tracker binds it onto the RID).
	// Shared by the LDU1 link-control path and the TDULC terminator
	// path — Motorola systems carry these 0x15/0x17 LCs on either
	// (#376), so both feed the same buffer and publish identically.
	publishMotorolaAlias := func(alias string, reliable bool) {
		if lastSourceID == 0 || alias == "" {
			return
		}
		c.log.Info("composer: p25p1 motorola talker alias",
			"system", system, "serial", serial, "src", lastSourceID, "alias", alias,
			"unreliable", !reliable)
		c.bus.Publish(events.Event{
			Kind: events.KindTalkerAlias,
			Payload: trunking.TalkerAlias{
				System:     system,
				Protocol:   "p25-phase1",
				SourceID:   lastSourceID,
				Alias:      alias,
				Unreliable: !reliable,
				At:         time.Now(),
			},
		})
	}
	// frames counts LDUs delivered by the receiver — i.e. real voice
	// activity. The touch ticker (below) only refreshes the engine's
	// LastHeardAt when this counter has advanced since the previous
	// tick. Without this gate, a stalled decoder still kept the call
	// alive forever via an unconditional 1 s heartbeat (issue #356).
	var frames atomic.Uint64
	// Decode-quality telemetry. An LDU whose IMBE FEC could not fully
	// correct a subframe still yields (degraded) audio, so a high
	// uncorrectable rate is the measurable signature of weak signal /
	// wrong gain — exactly the "multiple uncorrectable errors" an
	// operator sees when audio is garbled. Surfacing a rolling summary
	// lets them watch the rate fall as they raise gain (issue #356
	// follow-up). corrErrBits sums the bit errors the FEC *did* correct.
	var (
		uncorrectableLDUs atomic.Uint64
		corrErrBits       atomic.Uint64
		// gatedLDUs counts LDUs whose audio was dropped by the talkgroup gate
		// (the in-band talkgroup didn't match the grant). It is the direct
		// measure of the audio the recording is missing: `frames` counts LDUs
		// delivered, `gatedLDUs` counts how many of those never reached the
		// WAV, so `frames - gatedLDUs` ≈ the recorded length in LDUs. A high
		// value on a call whose wall-clock ran long is the fingerprint of
		// adjacent-channel bleed on a wideband tap.
		gatedLDUs atomic.Uint64
	)
	// Outer-RS telemetry for the Link Control (LDU1) and Encryption Sync
	// (LDU2) words. A rising RS-uncorrectable rate is the measurable
	// signature of marginal signal at the FEC layer that drives the
	// talkgroup-gating decision — high values mean talkgroups can't be
	// trusted and the operator should improve gain/antenna.
	var (
		lcRSUncorrectable  atomic.Uint64
		essRSUncorrectable atomic.Uint64
	)
	// txq splits these counters per transmission and names the radio
	// (#1242). rx is assigned below; the receiver only calls Sink from
	// Process, after that.
	var rx *p25p1rx.Receiver
	// symClock measures the received symbol rate off the receiver's timing
	// loop (issue #1438); assigned with rx.
	var symClock *symbolTiming
	txq := &p25p1TxQuality{log: c.log, serial: serial}
	counters := func() p25p1TxCounters {
		short, missing := rx.FrameSlips()
		return p25p1TxCounters{
			ldus: frames.Load(), uncorrectable: uncorrectableLDUs.Load(),
			corrErrBits: corrErrBits.Load(), lcRS: lcRSUncorrectable.Load(),
			essRS: essRSUncorrectable.Load(), shortLDUs: short, missingSymbols: missing,
		}
	}
	// writeFrame hands one FEC-decoded 11-byte IMBE frame and its
	// corrected-bit count to the recorder. The per-frame count feeds the
	// IMBE decoder's adaptive smoothing (via the recorder) so it can track
	// the channel error rate; the call-aware path also fences stale frames
	// on a reused serial. Falls back through errAwareRawSink then the plain
	// write for sinks that don't support the richer shapes.
	writeFrame := func(f []byte, errs int) {
		if rs == nil {
			return // sink does not take raw frames (nothing is ever held then either)
		}
		var werr error
		switch {
		case cas != nil:
			werr = cas.WriteRawFrameForCall(serial, callID, f, errs)
		case ers != nil:
			werr = ers.WriteRawFrameWithErrors(serial, f, errs)
		default:
			werr = rs.WriteRawFrame(serial, f)
		}
		if werr != nil {
			c.log.Warn("composer: p25p1 raw-frame write failed",
				"serial", serial, "err", werr)
		}
	}
	// In-process ADP (RC4) decryption state, only when the operator has
	// configured keys (issue #1187). Nil leaves the frame path byte-identical
	// to before: ciphertext is recorded as ciphertext.
	var adp *p25ADPState
	if c.keyResolver != nil {
		adp = newP25ADPState(c, serial, system, grantTG)
		defer adp.finish(writeFrame)
	}
	// The receiver's soft / symbol taps for one piece of IQ, handed to the
	// boundary tracker once the piece has been processed.
	var (
		heldSoft []float32
		heldSyms []complex64
	)
	rx = p25p1rx.New(p25p1rx.Options{
		SampleRateHz: symbolHz,
		DeviationHz:  p25p1DeviationHz,
		DemodMode:    mode,
		// Strip the front-end zero-IF DC spur that sits on the on-channel-tuned
		// voice signal. Without it, a tuner with a large centre spike (the
		// HackRF especially) corrupts the FM discriminator and yields zero LDU
		// frames even on a strong clear call (see receiver/dcblock.go).
		EnableDCBlock: true,
		// Feed the demod symbol taps into the boundary tracker's per-call
		// EVM/SNR accumulator. C4FM populates SoftSink (the 4-level soft eye);
		// the CQPSK/LSM path populates SymbolSink (the complex constellation).
		// The tracker computes one figure at end-of-call and stamps it onto the
		// CallEnd, so operators get a per-call demod-quality number to compare
		// against SDRTrunk (issue #878 follow-up).
		//
		// The taps are held and handed over after each piece of IQ is
		// processed (see the loop below), so that the LDUs decoded from a
		// piece reach the tracker before its symbols do: the window then
		// keeps only symbols between two decoded voice frames.
		SoftSink:   func(s []float32) { heldSoft = append(heldSoft, s...) },
		SymbolSink: func(s []complex64) { heldSyms = append(heldSyms, s...) },
		Sink: func(ldu []byte) {
			duid, derr := phase1.LDUDuid(ldu)
			// A Terminator Data Unit (with or without LC) marks the end
			// of a transmission (talker released PTT). In split mode this
			// rolls the recording to a fresh file for the next over; it
			// is not voice, so don't write or count it.
			if derr == nil && (duid == phase1.DUIDTerminator || duid == phase1.DUIDTerminatorWithLC) {
				// A TDULC terminator still carries link control, and on
				// Motorola systems the talker alias (LCO 0x15 header /
				// 0x17 data) rides here rather than in LDU1 (#376). Pull
				// its LC before ending the call so the alias isn't lost
				// on the terminator.
				if duid == phase1.DUIDTerminatorWithLC {
					if lcf, content, _, terr := phase1.ExtractTDULCLinkControl(ldu); terr == nil {
						switch {
						case phase1.IsTalkerAliasLCO(lcf):
							if alias, ok, reliable := aliasBuf.AddFragment(lcf, content); ok {
								publishMotorolaAlias(alias, reliable)
							}
						case lcf == phase1.LCOGroupVoiceChannelUser:
							// A terminator LCO-0 can carry the source ID;
							// keep lastSourceID current so a just-completed
							// alias tags the right radio.
							src := uint32(content[6])<<16 | uint32(content[7])<<8 | uint32(content[8])
							if src != 0 {
								lastSourceID = src
								publishSource(src)
								txq.sourceSeen(src, counters(), rx.AFCOffsetHz())
							}
						}
					}
				}
				if adp != nil {
					adp.flushHeld(writeFrame)
					adp.reset()
				}
				// The next transmission's encryption is its own: decided by
				// its first decoded ES, not carried over from this one.
				encTrack.reset()
				bt.onTransmissionEnd()
				txq.end(counters(), rx.AFCOffsetHz())
				return
			}
			// The counters before this LDU: if its link control names a
			// new radio, the LDU belongs to that radio's transmission.
			preLDU := counters()
			// Count LDU delivery for the decode-quality telemetry.
			frames.Add(1)
			// The carrier offset the receiver is tracking: the autotune
			// correction already mixed out, and on top of it the residual
			// the demodulator tracks, the C4FM AFC's or the CQPSK carrier
			// loop's (each reads 0 in the other mode) (issue #1438).
			bt.noteCarrierParts(float64(atApplied), rx.AFCOffsetHz()+rx.CQPSKCarrierOffsetHz())

			var blocks [phase1.LDULCESBlockCount][]byte
			haveBlocks := false
			if derr == nil {
				if b, berr := phase1.ExtractLCESBlocks(ldu); berr == nil {
					blocks = b
					haveBlocks = true
				}
			}
			// Talkgroup gating: LDU1 carries the talkgroup in its Link
			// Control; LDU2 (and any LDU whose LC didn't decode) passes 0
			// so the tracker inherits the last decision. The tracker
			// returns false when the talkgroup doesn't match the grant —
			// i.e. another talkgroup has taken this shared frequency —
			// and we drop that audio rather than append it.
			tg := uint32(0)
			if duid == phase1.DUIDLogicalLink1 && haveBlocks {
				lc, _, lerr := phase1.ParseLinkControl(blocks)
				switch {
				case errors.Is(lerr, phase1.ErrLinkControlUncorrectable):
					// The outer RS layer could not recover the LC, so its
					// talkgroup is untrustworthy. Leave tg=0 so the boundary
					// tracker INHERITS the last match instead of gating audio
					// (or ending the call) on a garbage talkgroup — the
					// dominant cause of dropped/fragmented recordings in the
					// field capture.
					lcRSUncorrectable.Add(1)
				case lerr == nil && lc.LCFormat == phase1.LCOGroupVoiceChannelUser:
					tg = uint32(lc.TalkgroupID)
				}
			}
			write := bt.onVoice(tg)
			if !write {
				gatedLDUs.Add(1)
			}

			// The LDU2 Encryption Sync is parsed once, ahead of the voice
			// frames: the in-process ADP decrypt needs it before the frames
			// are written, and the metadata publish below reuses it.
			var (
				es       phase1.EncryptionSync
				esErr    error
				esParsed bool
			)
			if duid == phase1.DUIDLogicalLink2 && haveBlocks {
				es, _, esErr = phase1.ParseEncryptionSync(blocks)
				esParsed = true
			}
			// An ES counts only when its outer RS decoded and its ALGID is in
			// the TIA-102 set (#924); anything else neither confirms nor
			// breaks a pending state change.
			esValid := esParsed && esErr == nil && p25.AlgorithmKnown(es.AlgorithmID)
			publishES := false
			if esValid {
				publishES = encTrack.observe(p25p1EncStateOf(es))
			}
			if adp != nil && duid == phase1.DUIDLogicalLink2 {
				adp.onES(es, esValid, encTrack.current(), writeFrame)
			}

			if write && rs != nil {
				fs, frameErrs, errBits, err := phase1.ExtractVoiceFramesDetailed(ldu)
				if errBits > 0 {
					corrErrBits.Add(uint64(errBits))
				}
				if err != nil {
					uncorrectableLDUs.Add(1)
					c.log.Debug("composer: p25p1 voice extract uncorrectable subframe",
						"serial", serial, "err", err)
				}
				if adp != nil {
					// Descrambles in place when the call's MI + key are known,
					// holds the first superframe until its ES decodes, or
					// writes through unchanged (issue #1187).
					adp.frames(duid, &fs, frameErrs, writeFrame)
				} else {
					for i, f := range fs {
						if f == nil {
							continue
						}
						writeFrame(f, frameErrs[i])
					}
				}
			}
			if adp != nil && duid == phase1.DUIDLogicalLink2 {
				adp.endLDU2()
			}

			// Call metadata (talker alias, source ID, encryption sync) is
			// surfaced regardless of the audio gating decision.
			if !haveBlocks {
				return
			}
			switch duid {
			case phase1.DUIDLogicalLink1:
				// Motorola voice-channel talker-alias LCs reuse the
				// LC octets for the alias payload, so dispatch on
				// the opcode byte from ParseLinkControlContent —
				// ParseLinkControl's TG/SRC view is only meaningful
				// for LCOGroupVoiceChannelUser (0x00).
				content, _, cerr := phase1.ParseLinkControlContent(blocks)
				if cerr != nil {
					return
				}
				lcf := content[0]
				switch {
				case phase1.IsTalkerAliasLCO(lcf):
					if alias, ok, reliable := aliasBuf.AddFragment(lcf, content); ok {
						publishMotorolaAlias(alias, reliable)
					}
				default:
					if lc, _, lerr := phase1.ParseLinkControl(blocks); lerr == nil {
						c.log.Debug("composer: p25p1 link control",
							"serial", serial, "lcf", lc.LCFormat,
							"tg", lc.TalkgroupID, "src", lc.SourceID)
						if lc.LCFormat == phase1.LCOGroupVoiceChannelUser && lc.SourceID != 0 {
							lastSourceID = lc.SourceID
							publishSource(lc.SourceID)
							txq.sourceSeen(lc.SourceID, preLDU, rx.AFCOffsetHz())
						}
					}
				}
			case phase1.DUIDLogicalLink2:
				lerr := esErr
				if errors.Is(lerr, phase1.ErrEncryptionSyncUncorrectable) {
					// Outer RS could not recover the ES; do not surface a
					// garbage algorithm/key as a real encryption change.
					essRSUncorrectable.Add(1)
				}
				if lerr == nil && es.Encrypted() && !p25.AlgorithmKnown(es.AlgorithmID) {
					// The outer RS reported success but "corrected" to an
					// Algorithm ID outside the TIA-102 set — a residual-error
					// mis-decode. Surfacing it is worse than omitting it
					// (downstream it's indistinguishable from a real key), and
					// its MI would pollute cryptolab too, so drop it. Issue #924.
					c.log.Debug("composer: p25p1 dropping out-of-set encryption sync",
						"serial", serial, "alg", p25.FormatAlgorithm(es.AlgorithmID), "key", es.KeyID)
				} else if lerr == nil && es.Encrypted() {
					c.log.Debug("composer: p25p1 encryption sync",
						"serial", serial, "alg", es.AlgorithmID, "key", es.KeyID)
					// cryptolab crypto-frame bridge: hand this superframe's
					// MI (the IV) and its encrypted voice frames to the
					// capture sink for offline keystream-reuse analysis. Off
					// (nil) by default, so no extraction work runs otherwise.
					// Captured every encrypted LDU2 — distinct ciphertexts
					// matter even when ALGID/KID are unchanged.
					if c.cryptoSink != nil {
						c.captureCryptoFrame(serial, system, callID, grantTG, es, ldu)
					}
				}
				// Publish on the bus so the engine and the recorder follow the
				// call's encryption state, ALGID 0x80 included: the call's first
				// state, each change, and with per-transmission files the first
				// state of every transmission — not every LDU2.
				if publishES {
					c.bus.Publish(events.Event{
						Kind: events.KindCallEncryption,
						Payload: trunking.CallEncryption{
							DeviceSerial:     serial,
							AlgorithmID:      es.AlgorithmID,
							KeyID:            es.KeyID,
							MessageIndicator: es.MessageIndicator,
							At:               time.Now(),
						},
					})
				}
			}
		},
	})
	symClock = newSymbolTiming(bt, rx, symbolHz)

	// At end-of-call fold this call's residual carrier offset into the
	// dongle's running average — but only from a call that decoded *cleanly*.
	// The AFC residual is only a meaningful carrier-error estimate when the
	// loop actually locked and tracked; a short or error-ridden call yields a
	// data-dependent snapshot that, folded in, drags the correction toward the
	// kHz. So require a minimum run of LDUs and a low uncorrectable rate before
	// trusting the measurement. The residual (AFCOffsetHz) plus what we already
	// applied (atApplied) is the dongle's true error; the next call on this
	// serial picks up the updated correction. centerFreq is 0 here (the
	// chain isn't handed the grant frequency), so the PPM sanity warning is
	// the control decoder's job; the average + suggested value still log.
	if atManager != nil {
		defer func() {
			n := frames.Load()
			bad := uncorrectableLDUs.Load()
			// minAutotuneLDUs ~= 1 s of voice (9 frames/LDU, 180 ms/LDU);
			// drop a call with too few LDUs or >10% uncorrectable.
			const minAutotuneLDUs = 5
			if n < minAutotuneLDUs || bad*10 > n {
				c.log.Debug("composer: p25p1 autotune measurement skipped (call too short or noisy)",
					"serial", serial, "ldus", n, "uncorrectable_ldus", bad)
				return
			}
			observed := int(math.Round(rx.AFCOffsetHz()))
			atManager.AddErrorMeasurement(observed, atApplied, 0)
			// Per-call status at Debug; surface an Info line only when the
			// correction has drifted materially, so a busy system does not print an
			// autotune line for every call (matches the CC path's spam fix).
			status := "composer: p25p1 " + atManager.StatusString(0, 0)
			logStatus := c.log.Debug
			if atManager.LogWorthy() {
				logStatus = c.log.Info
			}
			logStatus(status, "serial", serial, "observed_hz", observed, "applied_hz", atApplied)
		}()
	}

	touchTicker := time.NewTicker(c.touchEvery)
	defer touchTicker.Stop()
	// logDecodeQuality emits a rolling decode-quality summary. Gated to
	// fire only after a burst of LDUs (~4.5 s of voice at 9 frames /
	// 180 ms per LDU) so it does not spam the log every touch tick.
	var lastQualityLogLDUs uint64
	const qualityLogEveryLDUs = 25
	// decodeAttrs is the decode-quality line's counters, also the call's
	// diagnostic record's decode half (issue #1438).
	decodeAttrs := func() []any {
		shortLDUs, missing := rx.FrameSlips()
		attrs := []any{
			"serial", serial, "demod_mode", mode,
			"ldus", frames.Load(), "uncorrectable_ldus", uncorrectableLDUs.Load(),
			"gated_ldus", gatedLDUs.Load(),
			"corrected_bit_errs", corrErrBits.Load(),
			"lc_rs_uncorrectable", lcRSUncorrectable.Load(),
			"ess_rs_uncorrectable", essRSUncorrectable.Load(),
			"short_ldus", shortLDUs, "missing_symbols", missing,
		}
		if mode == p25p1rx.DemodCQPSK {
			// How often the blind equalizer was lost and put back to
			// pass-through (issue #1492): a few per key-up is normal, a count
			// that keeps climbing means the signal is too poor for it.
			attrs = append(attrs, "equalizer_reseeds", rx.CQPSKEqualizerReseeds())
			// The coarse carrier seed, measured window by window until one
			// holds the carrier (the chain starts before the key-up).
			// carrier_seed=none: no window held one for 3 s; the receiver
			// is on the fine loop's ±600 Hz and still looking, one window
			// every 0.25 s.
			switch seedHz, measured, decided, at := rx.CQPSKCarrierSeed(); {
			case measured:
				attrs = append(attrs, "carrier_seed", "measured",
					"carrier_seed_hz", int(math.Round(seedHz)),
					"carrier_seed_ms", at*1000/int64(math.Round(symbolHz)))
			case decided:
				attrs = append(attrs, "carrier_seed", "none")
			default:
				attrs = append(attrs, "carrier_seed", "measuring")
			}
		}
		return attrs
	}
	logDecodeQuality := func(final bool) {
		n := frames.Load()
		if n == 0 || (!final && n-lastQualityLogLDUs < qualityLogEveryLDUs) {
			return
		}
		lastQualityLogLDUs = n
		if final {
			// The chain's last transmission had no terminator yet.
			txq.end(counters(), rx.AFCOffsetHz())
		}
		shortLDUs, missing := rx.FrameSlips()
		c.log.Info("composer: p25p1 decode quality", decodeAttrs()...)
		if final && shortLDUs > 0 {
			// An LDU is always 864 symbols; one whose successor's frame
			// sync arrived early lost IQ before this chain saw it. That
			// garbles its audio at any signal level (#1242: the "noise and
			// tones" calls were 2-3.5 % of the IQ missing in 8-14 ms gaps).
			// Say so here, where the call is, so a log alone tells a
			// dropped stream from a weak signal.
			c.log.Warn("composer: p25p1 voice IQ has holes — frame syncs arrived early, so samples were lost upstream of the decoder and the audio of those LDUs is damaged; check this log for wbvoice dropped-IQ and soapyremote overrun/host_drops lines, and CPU load",
				"serial", serial, "short_ldus", shortLDUs, "ldus", n,
				"missing_symbols", missing,
				"missing_ms", missing*1000/int(p25p1rx.SymbolRate))
		}
	}

	// The record takes the counters even for a call that decoded no LDU,
	// which logs no quality line.
	defer func() { bt.recordDecode(decodeAttrs()) }()
	for {
		select {
		case <-ctx.Done():
			logDecodeQuality(true)
			return
		case <-touchTicker.C:
			// Engine Touch + hangtime end-of-call are handled by the
			// shared boundary tracker (bt.run); this ticker only drives
			// the rolling decode-quality summary.
			logDecodeQuality(false)
		case iq, ok := <-iqCh:
			if !ok {
				logDecodeQuality(true)
				return
			}
			bt.observe(iq)
			samples := fe.Process(nil, iq)
			if atNCO != nil {
				// Shift the estimated carrier (at +atApplied Hz) down to DC.
				// In-place is safe (NCO.Mix supports dst aliasing src).
				samples = atNCO.Mix(samples, samples)
			}
			// In pieces, each piece's symbols handed to the call's EVM/SNR
			// window after the LDUs decoded from it: the window keeps only
			// symbols between two decoded voice frames
			// (boundaryTracker.demodVoice), so the empty channel before the
			// key-up and after the unkey is never measured. A chunk holding
			// several LDUs (a replay, a pre-roll) in one piece would hand its
			// symbols over after all of them, and none would be kept.
			for len(samples) > 0 {
				n := min(len(samples), p25p1ProcessPiece)
				rx.Process(samples[:n])
				samples = samples[n:]
				bt.observeSoft(heldSoft)
				bt.observeSymbols(heldSyms)
				heldSoft, heldSyms = heldSoft[:0], heldSyms[:0]
			}
			// The symbol rate, off the timing loop (issue #1438). A decoded
			// LDU within the last 0.4 s is the evidence that the loop is on
			// the call's carrier, and an LDU that arrived short says the
			// symbol stream has a hole in it: the line being fitted has a
			// step there.
			short, _ := rx.FrameSlips()
			symClock.discontinuity(short)
			symClock.observeFrames(int64(frames.Load()))
		}
	}
}

// p25p1ProcessPiece is the most IQ the P25 Phase 1 chain hands its receiver
// in one call: 960 samples, 20 ms (96 symbols) at the 48 kHz the front end
// delivers. The receiver is the same whatever the piece size.
const p25p1ProcessPiece = 960

// captureCryptoFrame records one encrypted LDU2 superframe to the crypto-frame
// sink: the Message Indicator becomes the IV and the concatenated (still
// encrypted) IMBE voice frames become the ciphertext. The caller has already
// confirmed c.cryptoSink != nil and that the LDU is encrypted. Best-effort —
// an extract failure is logged at debug and skipped so capture never disturbs
// the voice path.
func (c *Composer) captureCryptoFrame(serial, system string, callID uint64, tg uint32, es phase1.EncryptionSync, ldu []byte) {
	frames, _, err := phase1.ExtractVoiceFrames(ldu)
	if err != nil {
		// A partially-uncorrectable superframe still yields usable encrypted
		// frames; only a hard extract failure (nil everywhere) is skipped.
		c.log.Debug("composer: p25p1 crypto-capture extract failed", "serial", serial, "err", err)
	}
	var ct []byte
	for _, f := range frames {
		ct = append(ct, f...)
	}
	if len(ct) == 0 {
		return
	}
	mi := make([]byte, len(es.MessageIndicator))
	copy(mi, es.MessageIndicator[:])
	c.cryptoSink.WriteCryptoFrame(cryptocap.Frame{
		System:   system,
		Protocol: "p25-phase1",
		Serial:   serial,
		CallID:   callID,
		TG:       tg,
		AlgID:    es.AlgorithmID,
		KeyID:    es.KeyID,
		MI:       mi,
		CT:       ct,
		At:       time.Now(),
	})
}
