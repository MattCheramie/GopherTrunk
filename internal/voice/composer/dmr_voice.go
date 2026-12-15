package composer

import (
	"context"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MattCheramie/GopherTrunk/internal/events"
	gtlog "github.com/MattCheramie/GopherTrunk/internal/log"
	"github.com/MattCheramie/GopherTrunk/internal/radio/dmr"
	dmrrx "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/receiver"
	dmrvoice "github.com/MattCheramie/GopherTrunk/internal/radio/dmr/voice"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// dmrVoiceIntermediateHz is the rate the wideband IQ is decimated to
// before the DMR receiver runs. 48 kHz gives the 4800-baud DMR symbol
// stream 10 samples per symbol — ample for the receiver's RRC matched
// filter and Mueller-Müller clock recovery, without the cost of
// running them at the SDR's native multi-MS/s rate.
const dmrVoiceIntermediateHz = 48_000

// dmrVoiceChannelSelectHz caps the voice front-end channel filter at half the
// 12.5 kHz DMR channel spacing. A wideband DDC voice tap hands the chain a
// stream already at the intermediate rate but band-limited only to the tap's
// output Nyquist (~±24 kHz), NOT to a single 12.5 kHz channel — so the old
// pass-through front end fed that whole ±24 kHz span into the receiver's FM
// discriminator, where the capture effect locks onto a stronger ±12.5 kHz
// neighbour during voice gaps. DMR gating is disabled (grantTG 0), so a leaked
// neighbour is recorded AS the call — wrong audio, not just dropped. Filtering
// to ±6.25 kHz drops an adjacent channel centred at ±12.5 kHz deep into the
// 81-tap front end's stopband while the wanted 4FSK (deviation ±1944 Hz,
// Carson ≈ ±4.8 kHz) passes flat. Both DMR timeslots share the one 12.5 kHz
// carrier, so the filter isolates the carrier without splitting the slots.
const dmrVoiceChannelSelectHz = 6250.0

// newDMRVoiceFrontEnd builds the channel-select + decimation front end for the
// DMR voice chain. Mirrors newP25P1VoiceFrontEnd: the dedicated-tuner path
// (iqHz well above the intermediate rate) already band-limits as it decimates;
// the pass-through path (a wideband DDC tap already at the intermediate rate,
// decim==1) applied NO filter, so this channel-selects to
// ±min(bw, dmrVoiceChannelSelectHz) before the FM discriminator. Factored out
// so the selectivity is unit-testable.
func newDMRVoiceFrontEnd(iqHz float64, bw uint32) *decimatingFIR {
	return newVoiceFrontEnd(iqHz, bw, dmrVoiceIntermediateHz, dmrVoiceChannelSelectHz)
}

// aliasPrintable reports whether a reassembled talker alias looks like a
// clean decode: it holds at least one printable character and no C0/C1
// control characters or Unicode replacement runes (the hallmark of a
// bit-error-corrupted or wrong-format decode). Unlike the P25 ASCII-only
// cleaner it tolerates accented / non-Latin names, since DMR aliases carry
// a UTF-8 / UTF-16 format bit. Mirrors the trunking.TalkerAlias.Unreliable
// contract (#711).
func aliasPrintable(s string) bool {
	if s == "" {
		return false
	}
	printable := false
	for _, r := range s {
		if r == utf8.RuneError || r < 0x20 || (r >= 0x7F && r < 0xA0) {
			return false
		}
		if !unicode.IsSpace(r) {
			printable = true
		}
	}
	return printable
}

// rawFrameSink is the subset of voice.Recorder the DMR voice chain
// needs. The composer holds its sink as a PCMSink; runDMRVoiceChain
// type-asserts to this, so a sink that only implements WritePCM
// (analog-only callers, test stubs) still works for the FM path.
type rawFrameSink interface {
	WriteRawFrame(deviceSerial string, frame []byte) error
}

// errAwareRawSink is the optional richer sink the P25 Phase 1 voice chain
// uses to pass the per-frame FEC corrected-bit count to the IMBE decoder's
// adaptive smoothing. The recorder implements it; sinks that don't are
// handled via the plain rawFrameSink path.
type errAwareRawSink interface {
	WriteRawFrameWithErrors(deviceSerial string, frame []byte, correctedBits int) error
}

// drainCoordinator is the optional recorder capability that lets the composer
// tell the recorder when a voice call's chain has fully drained its buffered
// audio, so the recorder finalizes the recording only AFTER the tail frames
// have been written — closing the finalize race that dropped the last speech
// frames of a transmission. The recorder implements it; sinks that don't (test
// stubs, analog-only callers) skip coordination and the recorder finalizes on
// CallEnd as before.
type drainCoordinator interface {
	EnableDrainCoordination()
	NotifyDrainComplete(deviceSerial string)
}

// callAwareRawSink is the richest sink: it carries the per-frame FEC
// corrected-bit count AND the call identity (Grant.CallID) the frame was
// decoded for, so the recorder can reject a stale frame from the call that
// previously held this tap serial (the voice-tap mix-up fence). The recorder
// implements it; a chain that finds the sink supports it routes frames here
// in preference to errAwareRawSink, falling back when it doesn't.
type callAwareRawSink interface {
	WriteRawFrameForCall(deviceSerial string, callID uint64, frame []byte, correctedBits int) error
}

// runDMRVoiceChain consumes IQ for one DMR voice call. It decimates
// the wideband IQ to a DMR-symbol-friendly rate, recovers the dibit
// stream with the shared DMR receiver, assembles A–F voice
// superframes, FEC-decodes each superframe's 18 AMBE+2 frames to
// their 49-bit vocoder payload, and appends them (packed into 7
// bytes) to the recorder's .raw sidecar.
//
// AMBE forward-error-correction is applied per frame
// (dmrvoice.DecodeAMBEFrame): the 72-bit on-air frame is FEC-decoded
// to its 49-bit vocoder payload before being written. Vocoder decode
// to PCM is still out of scope — the .raw sidecar carries the
// post-FEC frames for out-of-band decode (issue #276).
//
// When interleaved is true (System.DMRInterleavedVoice), the carrier is
// decoded as 2-slot TDMA: the interleaved decoder emits a superframe per
// timeslot and a slotRouter keeps only the ones belonging to this call's
// groupID (by embedded-LC talkgroup, then by bound phase). Otherwise the
// single-slot decoder runs and every superframe is written.
//
// slotRouter decides which superframes of a 2-slot interleaved DMR
// carrier belong to this call. A carrier runs two calls (one per
// timeslot) whose burst-A voice sync is identical, so the preferred
// discriminator is the embedded Link Control: once a superframe's LC
// names this call's talkgroup, its Phase is bound and subsequent
// superframes are routed by Phase even when their LC is absent or fails
// CRC. Superframes whose LC names a different talkgroup are dropped.
//
// When no call LC arrives in the first superframes (a weak signal, a late
// entry, or a superframe whose embedded LC carried a talker alias or GPS
// block rather than the call's addresses) the router would otherwise bind
// nothing and drop the whole call, recording empty files (issue #644). To
// degrade gracefully it falls back to the active slot's Phase after a short
// grace window with no LC bind, so audio still records; a later valid LC
// re-binds and corrects the routing.
//
// groupID 0 is FOLLOW mode, for a conventional scan-list channel (issue
// #1261): its grant's GroupID is a synthetic channel ID no on-air LC ever
// names, so there is no talkgroup to bind by. The router instead binds the
// first timeslot that carries a call — by an LC naming any destination, or
// the phase fallback — and follows it, whatever talkgroup a later over on
// that slot names, while the other slot of a repeater stays out.
type slotRouter struct {
	groupID          uint32
	bound            int   // -1 until a phase is bound (by LC or by fallback)
	unboundSeen      int   // LC-less superframes seen while still unbound
	foreignPhaseMask uint8 // bit p set when phase p was positively another talkgroup
	byFallback       bool  // bound was set by the phase fallback, not an embedded LC
	// metadataLCs counts superframes seen while unbound whose embedded LC
	// decoded but named no call destination (talker alias, GPS), so the
	// fallback log can say the embedded signalling was decoding (#753).
	metadataLCs int
}

// unboundPhaseFallbackGrace is how many consecutive LC-less voice superframes
// the router tolerates before binding the active slot's phase. Two lets a
// clean embedded LC on superframe 1 or 2 bind the correct phase first while
// losing at most one leading superframe to the fallback.
const unboundPhaseFallbackGrace = 2

func newSlotRouter(groupID uint32) *slotRouter {
	return &slotRouter{groupID: groupID, bound: -1}
}

// lcCallDestination returns the destination address a voice embedded LC
// names — a talkgroup for a group call or the called subscriber for a
// unit-to-unit (private) call — so a call's slot can be bound by its
// grant's GroupID regardless of call type. ok is false for any other FLCO
// (talker alias, GPS, terminator, …), which carries no call destination.
func lcCallDestination(lc dmr.FLC) (uint32, bool) {
	if gv, ok := lc.AsGroupVoiceUser(); ok {
		return gv.GroupAddress, true
	}
	if uu, ok := lc.AsUnitToUnitVoice(); ok {
		return uu.DestinationID, true
	}
	return 0, false
}

// accept reports whether sf belongs to this call's timeslot. An embedded LC
// naming this call's talkgroup is authoritative and binds (or re-binds) the
// phase. Absent a usable LC, once a phase is bound we route by it; while still
// unbound we wait a couple of superframes for an LC and otherwise fall back to
// the active slot's phase so the call still records rather than dropping it.
func (r *slotRouter) accept(sf dmrvoice.VoiceSuperframe) bool {
	if r.groupID == 0 {
		return r.acceptFollow(sf)
	}
	if sf.HasLC {
		if dest, ok := lcCallDestination(sf.LC); ok {
			if dest == r.groupID {
				r.bound = int(sf.Phase)
				r.byFallback = false
				return true
			}
			// LC names a different destination (talkgroup or called unit) — this
			// phase is positively the other slot, so never fall back onto it.
			r.foreignPhaseMask |= 1 << (sf.Phase & 1)
			return false
		}
		if r.bound < 0 {
			r.metadataLCs++
		}
	}
	if r.bound >= 0 {
		// Phase already known (by LC or fallback): route by it.
		return int(sf.Phase) == r.bound
	}
	// Unbound and no usable group LC. Never fall back onto a phase we've
	// positively identified as another talkgroup (if the embedded LC decodes
	// well enough to read the other TG on a slot, that slot isn't ours).
	if r.foreignPhaseMask&(1<<(sf.Phase&1)) != 0 {
		return false
	}
	// Otherwise give a valid LC a couple of superframes to bind the correct
	// phase; if none decodes, fall back to this slot's phase so audio records
	// instead of the whole call being dropped.
	r.unboundSeen++
	if r.unboundSeen >= unboundPhaseFallbackGrace {
		r.bound = int(sf.Phase)
		r.byFallback = true
		return true
	}
	return false
}

// acceptFollow is accept in follow mode (groupID 0): bind the first slot
// that carries a call and keep it. An LC naming a destination binds while
// unbound and is authoritative over a phase-fallback bind; once a slot is
// bound by LC, the other slot is a different call and stays out.
func (r *slotRouter) acceptFollow(sf dmrvoice.VoiceSuperframe) bool {
	if sf.HasLC {
		if _, ok := lcCallDestination(sf.LC); ok {
			if r.bound < 0 || r.byFallback {
				r.bound = int(sf.Phase)
				r.byFallback = false
				return true
			}
			return int(sf.Phase) == r.bound
		}
		if r.bound < 0 {
			r.metadataLCs++
		}
	}
	if r.bound >= 0 {
		return int(sf.Phase) == r.bound
	}
	r.unboundSeen++
	if r.unboundSeen >= unboundPhaseFallbackGrace {
		r.bound = int(sf.Phase)
		r.byFallback = true
		return true
	}
	return false
}

// fallbackLog is the one-shot log line for a phase-fallback bind. It names
// why no call LC bound the slot: a superframe whose embedded LC decoded but
// carried a talker alias or GPS block is not a decode failure, and saying
// it was sent a reporter whose aliases decoded fine after #644 (issue #753).
func (r *slotRouter) fallbackLog() string {
	if r.metadataLCs > 0 {
		return "composer: DMR slot router bound by phase fallback — the embedded LC decoded but carried only talker alias / GPS before the grace window ended; a later call LC re-binds the slot"
	}
	return "composer: DMR slot router bound by phase fallback — no embedded LC decoded in the first superframes (weak signal or late entry); a later call LC re-binds the slot (see #644)"
}

func (c *Composer) runDMRVoiceChain(ctx context.Context, serial, system string, iqCh <-chan []complex64, iqHz float64, groupID uint32, interleaved, grantEncrypted, conventional bool, done chan<- struct{}) {
	defer close(done)
	defer gtlog.Recover(c.log, "voice-chain-dmr:"+serial, nil)

	// Shared boundary controller: universal hangtime end-of-call + Touch
	// heartbeat. Talkgroup gating is left disabled (grantTG 0) until the
	// DMR chain surfaces a per-superframe embedded-LC talkgroup.
	bt := c.newBoundaryTracker(serial, 0, nil)
	go bt.run(ctx)

	// Front-end decimator: an 81-tap anti-alias FIR that convolves ONLY at
	// the output positions, replacing the old full-rate FIR + every-Nth-
	// sample decimation that filtered every input sample and discarded ~98%
	// of the result. At 2.4 MS/s that wasted ~194M MACs/sec per voice call
	// and starved the live IQ consumer until the SDR dropped chunks. Same
	// coefficients and same kept samples as before, so the decode is
	// byte-for-byte unchanged — only the wasted work is removed. decim==1 (a
	// source already at the intermediate rate — a wideband DDC voice tap) is NOT
	// a pass-through: it still channel-selects to a single DMR channel before the
	// FM discriminator (see newDMRVoiceFrontEnd / dmrVoiceChannelSelectHz) so an
	// adjacent ±12.5 kHz channel can't capture the demod and be recorded as this
	// call.
	fe := newDMRVoiceFrontEnd(iqHz, c.bw)
	symbolHz := fe.OutRateHz()

	rs, _ := c.sink.(rawFrameSink)
	// ers, when the sink supports it, carries the per-frame FEC corrected-bit
	// count into the AMBE+2 decoder's adaptive smoothing (the recorder
	// implements it). Falls back to the plain rawFrameSink path otherwise.
	ers, _ := c.sink.(errAwareRawSink)
	// routeTG is the talkgroup the call's slot is routed and released by:
	// the grant's for a trunked call, none (0) for a conventional scan-list
	// channel, whose GroupID is a synthetic ID no on-air LC names (#1261).
	// The scanner's squelch ends a conventional call, not a terminator.
	routeTG := voiceGateTalkgroup(trunking.Grant{GroupID: groupID, Conventional: conventional})
	voiceDec := dmrvoice.NewDecoder()
	var router *slotRouter
	if interleaved {
		voiceDec = dmrvoice.NewInterleavedDecoder()
		router = newSlotRouter(routeTG)
	}
	// Talker-alias reassembly and GPS Info both ride the embedded LC, which
	// carries no source address, so both are attributed to the most recent
	// SourceID seen from a group-voice embedded LC on this call.
	aliasAsm := dmr.NewTalkerAliasAssembler(nil)
	var callSrc uint32
	publishAlias := func(src uint32, alias string) {
		if src == 0 || alias == "" || c.bus == nil {
			return
		}
		unreliable := !aliasPrintable(alias)
		c.log.Info("composer: dmr talker alias",
			"system", system, "serial", serial, "src", src, "alias", alias,
			"unreliable", unreliable)
		c.bus.Publish(events.Event{
			Kind: events.KindTalkerAlias,
			Payload: trunking.TalkerAlias{
				System:     system,
				Protocol:   "dmr",
				SourceID:   src,
				Alias:      alias,
				Unreliable: unreliable,
				At:         time.Now(),
			},
		})
	}
	// lastGPS dedupes repeated identical fixes — a stationary radio rebroadcasts
	// the same GPS Info LC, and one row per superframe would flood the log.
	var lastGPS dmr.GPSInfo
	var haveGPS bool
	publishGPS := func(src uint32, g dmr.GPSInfo) {
		if src == 0 || c.bus == nil || !g.Valid() {
			return
		}
		if haveGPS && g == lastGPS {
			return
		}
		lastGPS, haveGPS = g, true
		c.log.Info("composer: dmr gps",
			"system", system, "serial", serial, "src", src,
			"lat", g.Latitude, "lon", g.Longitude)
		c.bus.Publish(events.Event{
			Kind: events.KindLocation,
			Payload: trunking.Location{
				System:    system,
				Protocol:  "dmr",
				RadioID:   src,
				Talkgroup: groupID,
				Latitude:  g.Latitude,
				Longitude: g.Longitude,
				At:        time.Now(),
			},
		})
	}
	// publishSource backfills the call's source + encryption / emergency /
	// priority from the embedded voice LC. A DMR Tier III channel-grant CSBK
	// carries no service-options octet, so without this an encrypted / emergency
	// Tier III call is logged clear — the voice LC is where those bits actually
	// arrive. Deduped so a repeated LC does not spam the bus; the engine's
	// backfill is additive, so re-sending unchanged values is also harmless.
	var lastSrcUpd trunking.CallSourceUpdate
	var haveSrcUpd bool
	publishSource := func(src uint32, enc, emer bool, prio uint8) {
		if src == 0 {
			return
		}
		upd := trunking.CallSourceUpdate{DeviceSerial: serial, SourceID: src, Encrypted: enc, Emergency: emer, Priority: prio}
		if haveSrcUpd && upd == lastSrcUpd {
			return
		}
		lastSrcUpd, haveSrcUpd = upd, true
		upd.At = time.Now().UTC()
		c.publishCallSource(upd)
	}
	// Terminator detection: end the call at once when the followed traffic
	// channel carries a valid Terminator-with-LC for this call's group,
	// rather than waiting out the boundary tracker's hangtime. Publish once —
	// the engine's release handling is idempotent, and a stationary end may
	// repeat the terminator. Only a terminator whose LC destination matches
	// this call's groupID ends it, so the other timeslot of an interleaved
	// carrier never tears this call down; if no terminator ever decodes (real
	// embedded/data-burst FEC is capture-pending, #644) the hangtime path
	// still ends the call, so this is strictly additive.
	termDet := dmrvoice.NewTerminatorDetector()
	// Enhanced Privacy (issue #1187): the PI header detector runs beside the
	// terminator detector on the same dibit stream; ep follows the Message
	// Indicator across superframes and descrambles with a configured key.
	piDet := dmrvoice.NewPIHeaderDetector()
	ep := c.newDMREPState(serial, system, groupID, grantEncrypted)
	var released bool
	publishRelease := func() {
		if released || c.bus == nil || routeTG == 0 {
			return
		}
		released = true
		c.log.Debug("composer: dmr terminator — releasing call",
			"system", system, "serial", serial, "group", groupID)
		c.bus.Publish(events.Event{
			Kind: events.KindCallRelease,
			Payload: trunking.CallRelease{
				System:  system,
				GroupID: groupID,
				Reason:  trunking.EndReasonReleased,
				At:      time.Now(),
			},
		})
	}
	// superframes counts DMR voice superframes the receiver delivered —
	// i.e. real voice activity. The touch ticker (below) only refreshes
	// the engine's LastHeardAt when this counter has advanced since the
	// previous tick. Without this gate a stalled decoder still kept the
	// call alive forever via an unconditional 1 s heartbeat (issue #356).
	var superframes atomic.Uint64
	// Decode-quality telemetry — see runP25Phase1VoiceChain for the
	// rationale. A high uncorrectable AMBE-frame rate is the measurable
	// signature of weak signal / wrong gain behind garbled audio (issue
	// #356 follow-up).
	var (
		uncorrectableFrames atomic.Uint64
		corrErrBits         atomic.Uint64
		// lcSuperframes counts superframes that carried a CRC-valid embedded
		// LC, so the decode-quality log shows whether slot routing is driven
		// by embedded signalling or by the phase fallback (issue #644).
		lcSuperframes atomic.Uint64
		// unroutedSuperframes counts the superframes an interleaved
		// (two-slot) chain's slot router did not give this call: the other
		// timeslot's, or any before the call's slot was bound (issue #1438).
		unroutedSuperframes atomic.Uint64
		loggedFallback      bool
		loggedRC            bool
	)
	// rx is read inside its own dibit sink (the carrier measurement below),
	// which only runs from rx.Process, after the assignment.
	var rx *dmrrx.Receiver
	var afcMean trackSmoother
	rx = dmrrx.New(dmrrx.Options{
		SampleRateHz: symbolHz,
		// DMR spec peak deviation per ETSI TS 102 361-1 §6.3 — matches
		// the control-channel receiver in internal/scanner/ccdecoder.
		DeviationHz: 1944.0,
		ClockGain:   0.025,
		// Channel-select low-pass (dmrrx.ChannelCutoffHz): the voice DDC's
		// 48 kHz stream passes two channels either side and a co-passband
		// carrier of comparable power blinds the discriminator (16 Sep).
		EnableChannelFilter: true,
		DibitSink: func(dibits []uint8, baseIdx int) {
			// End the call promptly on an explicit Terminator for this group.
			for _, flc := range termDet.Process(dibits, baseIdx) {
				if dest, ok := lcCallDestination(flc); ok && routeTG != 0 && dest == routeTG {
					publishRelease()
				}
			}
			for _, h := range piDet.Process(dibits, baseIdx) {
				ep.onPIHeader(h)
			}
			for _, sf := range voiceDec.Process(dibits, baseIdx) {
				if sf.HasLC {
					lcSuperframes.Add(1)
					// Learn the call's source radio from either a group-voice or a
					// unit-to-unit voice LC, so talker-alias / GPS metadata (which
					// carry no address of their own) is attributed on private calls too,
					// and backfill the call's source + service-options (encrypted /
					// emergency / priority) — a Tier III grant carries none of these.
					if gv, ok := sf.LC.AsGroupVoiceUser(); ok && gv.SourceID != 0 {
						callSrc = gv.SourceID
						publishSource(gv.SourceID, gv.Encrypted, gv.Emergency, gv.Priority)
						ep.noteLC(gv.Encrypted)
					} else if uu, ok := sf.LC.AsUnitToUnitVoice(); ok && uu.SourceID != 0 {
						callSrc = uu.SourceID
						publishSource(uu.SourceID, uu.Encrypted, uu.Emergency, uu.Priority)
						ep.noteLC(uu.Encrypted)
					}
				}
				// Talker-alias header/block and GPS Info embedded LCs are
				// call-metadata, not this slot's audio, so they run on every
				// superframe (both slots) before the slot-router gate.
				if sf.HasTalkerAlias {
					if alias, done := aliasAsm.Add(callSrc, sf.TalkerAlias); done {
						publishAlias(callSrc, alias)
					}
				}
				if sf.HasGPS {
					publishGPS(callSrc, sf.GPS)
				}
				if router != nil && !router.accept(sf) {
					// A superframe from the other timeslot (or an
					// as-yet-unbound phase) — not this call's audio.
					unroutedSuperframes.Add(1)
					continue
				}
				// One-shot: surface when the call records via the active-slot
				// phase fallback rather than an embedded-LC bind, so empty-vs-
				// fallback recordings are diagnosable from the logs (#644).
				if router != nil && router.byFallback && !loggedFallback {
					loggedFallback = true
					c.log.Info(router.fallbackLog(),
						"serial", serial, "phase", router.bound, "metadata_lcs", router.metadataLCs)
				}
				superframes.Add(1)
				bt.onVoice(0)
				// The carrier this superframe was decoded on (issue #1438):
				// what the coarse acquirer froze at key-up, and on top of it
				// the post-clock AFC, steadied over the last superframes
				// because that loop follows the data (trackSmoother).
				coarseHz := rx.CoarseCarrierOffsetHz()
				bt.noteCarrierParts(coarseHz, afcMean.add(coarseHz, rx.AFCOffsetHz()))
				if sf.HasRC && !loggedRC {
					// In-call Reverse Channel signalling — control-plane
					// visibility only (see dmr/rc.go); it does not affect the
					// audio path. Log once per call: it recurs every superframe
					// on a carrier that uses the reverse channel and otherwise
					// floods the log.
					loggedRC = true
					c.log.Debug("composer: DMR reverse channel present",
						"serial", serial, "rc_info", sf.RC.Info, "phase", sf.Phase)
				}
				if rs == nil {
					continue
				}
				// FEC-decode the whole superframe first: the Enhanced Privacy
				// descramble is a per-superframe operation (one keystream span
				// per superframe, 7 bytes per frame in transmission order), so
				// a frame that failed FEC must keep its slot as nil.
				var infos [dmrvoice.FramesPerSuperframe][]byte
				var frameErrs [dmrvoice.FramesPerSuperframe]int
				for i := range sf.Frames {
					info, errBits, err := dmrvoice.DecodeAMBEFrame(sf.Frames[i])
					if errBits > 0 {
						corrErrBits.Add(uint64(errBits))
					}
					if err != nil {
						// Counted only; a per-frame log floods (up to 18 frames
						// per superframe) and the total surfaces in the rolling
						// "dmr decode quality" line via uncorrectableFrames.
						uncorrectableFrames.Add(1)
						continue
					}
					infos[i], frameErrs[i] = info, errBits
				}
				ep.superframe(sf, infos[:])
				for i, info := range infos {
					if info == nil {
						continue
					}
					errBits := frameErrs[i]
					packed := packBits(info)
					var werr error
					if ers != nil {
						werr = ers.WriteRawFrameWithErrors(serial, packed, errBits)
					} else {
						werr = rs.WriteRawFrame(serial, packed)
					}
					if werr != nil {
						c.log.Warn("composer: DMR raw-frame write failed",
							"serial", serial, "err", werr)
					}
				}
			}
		},
	})

	touchTicker := time.NewTicker(c.touchEvery)
	defer touchTicker.Stop()
	// logDecodeQuality emits a rolling decode-quality summary, gated to a
	// burst of superframes so it does not spam the log every touch tick
	// (issue #356 follow-up). See runP25Phase1VoiceChain.
	var lastQualityLogSuperframes uint64
	const qualityLogEverySuperframes = 25
	decodeAttrs := func() []any {
		attrs := []any{
			"serial", serial,
			"superframes", superframes.Load(), "uncorrectable_frames", uncorrectableFrames.Load(),
			"corrected_bit_errs", corrErrBits.Load(),
			"lc_superframes", lcSuperframes.Load(),
		}
		if router != nil {
			// Which slot phase the call was bound to (-1: never), and
			// whether by its embedded LC or by the phase fallback.
			attrs = append(attrs,
				"unrouted_superframes", unroutedSuperframes.Load(),
				"slot_phase", router.bound, "slot_by_fallback", router.byFallback)
		}
		return attrs
	}
	logDecodeQuality := func(final bool) {
		n := superframes.Load()
		if n == 0 || (!final && n-lastQualityLogSuperframes < qualityLogEverySuperframes) {
			return
		}
		lastQualityLogSuperframes = n
		// Debug (not Info): this fires every ~9 s for every active call, so at
		// Info it was steady per-call noise. The counters remain available at
		// debug level for weak-signal diagnosis (issue #356).
		c.log.Debug("composer: dmr decode quality", decodeAttrs()...)
		ep.logQuality(final)
	}

	// The call's diagnostic record takes the counters even for a call that
	// decoded no superframe (issue #1438).
	defer func() { bt.recordDecode(decodeAttrs()) }()
	for {
		select {
		case <-ctx.Done():
			logDecodeQuality(true)
			return
		case <-touchTicker.C:
			// Touch + hangtime end-of-call handled by the shared boundary
			// tracker; this ticker only drives the decode-quality summary.
			logDecodeQuality(false)
		case iq, ok := <-iqCh:
			if !ok {
				logDecodeQuality(true)
				return
			}
			bt.observe(iq)
			rx.Process(fe.Process(nil, iq))
		}
	}
}

// packBits packs a bit slice (one bit per byte, MSB-first) into bytes
// — 49 FEC-decoded AMBE payload bits become a 7-byte .raw frame.
func packBits(bits []byte) []byte {
	out := make([]byte, (len(bits)+7)/8)
	for i := range bits {
		if bits[i]&1 != 0 {
			out[i>>3] |= 1 << uint(7-(i&7))
		}
	}
	return out
}
