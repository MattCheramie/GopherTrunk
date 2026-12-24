// Package phase2 decodes P25 Phase 2 traffic-channel framing per
// TIA-102.BBAB / BBAC. Phase 2 introduces 2-slot TDMA on top of the
// existing P25 Phase 1 control-channel infrastructure: the control
// channel itself stays Phase 1 (FDMA, 4800 sym/sec, C4FM), but voice
// grants direct subscribers to a Phase 2 traffic channel that runs
// 6000 sym/sec H-DQPSK carrying two concurrent timeslots.
//
// The live decode path is structured: the receiver
// (internal/radio/p25/phase2/receiver) recovers the H-DQPSK dibit
// stream, AirFramer (airframe.go) frames the 30 ms TDMA timeslots of
// the real outbound air format and names each burst's timeslot and
// DUID, DecodeAirMAC (macframe.go) turns a signalling burst into MAC
// PDU bytes and messages, and ControlChannel.ProcessAir (control_air.go)
// routes them into the control-channel state machine while the
// composer voice chain extracts voice (ExtractAirVoiceFrames).
//
// What this package gives you:
//
//	sync.go               Phase 2 outbound + inbound sync constants.
//	airframe.go           AirFramer: dibit stream → timeslot bursts
//	                      (S-ISCH / I-ISCH, DUID, PN44 descrambling
//	                      masks), AMBE+2 voice-frame extraction.
//	macframe.go           Signalling bursts → MAC PDU: RS(63,35) +
//	                      CRC-12 / CRC-16, MAC_PTT / MAC_END_PTT, the
//	                      split into MAC messages.
//	ess.go                Encryption sync from the voice bursts' ESS.
//	control_air.go        ProcessAir: AirFramer + DecodeAirMAC driving
//	                      the control-channel state machine.
//	mac.go / mac_standard.go / mac_vendor.go
//	                      MAC PDU structure, opcode enum, and per-opcode
//	                      accessors — standard plus Motorola/Harris
//	                      vendor messages (patch/regroup, talker alias),
//	                      encryption identification.
//	talker_alias.go       Multi-fragment talker-alias reassembly.
//	identifier.go         Band-plan accumulator: resolves a grant's
//	                      (ChannelID, ChannelNumber) to a frequency.
//	control.go            State machine that ingests MAC PDUs and
//	                      publishes events.KindGrant / KindCCLocked /
//	                      KindPatch / KindAffiliation / KindTalkerAlias,
//	                      with trunking.Grant.Protocol set to
//	                      "p25-phase2".
//	airframe_encode.go    Synthesized air-format encoders (test
//	                      scaffolding and siglab fixtures).
//
// Honest non-goals and working models:
//
//   - Decryption. Like SDRtrunk, this package identifies encryption
//     (algorithm ID, key ID) but does not decrypt voice.
//   - Inbound (MS → BS) uplink decoding. Only the outbound downlink is
//     decoded — the inbound sync constant in sync.go is unused.
//   - The repo has no TIA-102.BBAC PDF. The air format follows OP25 and
//     SDRTrunk, which agree on every constant (airframe.go, macframe.go);
//     the tests pin those constants with literal values from both
//     references and with real-air captures, not with round trips
//     through this package's own encoders.
package phase2
