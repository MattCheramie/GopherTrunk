package composer

import (
	"context"
	"sync/atomic"
	"time"

	gtlog "github.com/MattCheramie/GopherTrunk/internal/log"
	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
	"github.com/MattCheramie/GopherTrunk/internal/radio/ysf"
	ysfrx "github.com/MattCheramie/GopherTrunk/internal/radio/ysf/receiver"
)

// ysfVoiceIntermediateHz / ysfChannelSelectHz / ysfVoiceDeviationHz mirror
// the NXDN chain: YSF is 4800-baud C4FM on a 12.5 kHz channel. The deviation
// only sets the slicer's scale, which the receiver's symbol AGC normalises
// to (the first real System Fusion radio, issue #1261, deviated ±2.8 kHz).
const (
	ysfVoiceIntermediateHz = 48_000
	ysfChannelSelectHz     = 6250.0
	ysfVoiceDeviationHz    = 1800.0
)

func newYSFVoiceFrontEnd(iqHz float64, bw uint32) *decimatingFIR {
	return newVoiceFrontEnd(iqHz, bw, ysfVoiceIntermediateHz, ysfChannelSelectHz)
}

// runYSFVoiceChain consumes IQ for one System Fusion call (issue #1261): the
// YSF receiver recovers dibits, ysf.AirFramer cuts them into frames at each
// sync word, and the on-air FICH says which frames carry voice and in which
// of the three voice modes:
//
//   - V/D mode 2 (the "DN" mode radios use by default): ysf.DecodeVD2Voice,
//     five AMBE+2 frames a frame;
//   - V/D mode 1: ysf.DecodeVD1Voice, five AMBE+2 frames a frame;
//   - Voice Full Rate ("VW"): ysf.DecodeVFRVoice, five IMBE frames a frame,
//     two in the first frame of a transmission.
//
// AMBE+2 frames go to the recorder as 7 bytes and IMBE frames as 11; the
// recorder decodes a "ysf" call with the vocoder the frame size names
// (voice.frameVocoders: "ambe2-dmr", the 49-bit AMBE+2 payload DMR carries,
// or "imbe", the P25 Phase 1 vocoder).
//
// V/D mode 2 has decoded a real radio (the 23 Dec capture, see
// ysf_voice_realair_test.go). V/D mode 1 and Voice Full Rate have NOT: their
// layouts are held to the reference decoders and, for Voice Full Rate, to
// OP25's encoder (ysf/airvoice_test.go).
func (c *Composer) runYSFVoiceChain(ctx context.Context, serial, system string, iqCh <-chan []complex64, iqHz float64, groupID uint32, done chan<- struct{}) {
	defer close(done)
	defer gtlog.Recover(c.log, "voice-chain-ysf:"+serial, nil)

	// YSF voice carries a callsign, not a talkgroup: no talkgroup gating.
	bt := c.newBoundaryTracker(serial, 0, nil)
	go bt.run(ctx)

	c.log.Info("composer: ysf voice chain started",
		"serial", serial, "system", system, "group", groupID)

	fe := newYSFVoiceFrontEnd(iqHz, c.bw)
	rs, _ := c.sink.(rawFrameSink)
	ers, _ := c.sink.(errAwareRawSink)

	var (
		voiceFrames  atomic.Uint64
		vd2Frames    atomic.Uint64
		vd1Frames    atomic.Uint64
		vfrFrames    atomic.Uint64
		otherFrames  atomic.Uint64 // Data FR: carries no voice
		fichFailures atomic.Uint64
		syncHits     atomic.Uint64 // frames cut at a frame sync, FICH good or bad
		rail         iqRailMeter
		iqSamples    uint64
		// lastMode is the voice mode the call's last good FICH named, so
		// that a frame whose FICH failed its CRC still decodes, as
		// MMDVMHost does with its last FICH. A header or terminator
		// clears it.
		lastMode = ysfModeNone
		// saidMode is the last mode logged, so each change is logged once.
		saidMode = ysfModeNone
	)
	framer := ysf.NewAirFramer(2)
	write := func(frame []byte, corrected int) {
		voiceFrames.Add(1)
		bt.onVoice(0)
		var werr error
		switch {
		case ers != nil:
			werr = ers.WriteRawFrameWithErrors(serial, frame, corrected)
		case rs != nil:
			werr = rs.WriteRawFrame(serial, frame)
		}
		if werr != nil {
			c.log.Warn("composer: ysf raw-frame write failed", "serial", serial, "err", werr)
		}
	}
	rx := newYSFVoiceReceiver(fe.OutRateHz(), func(dibits []uint8, baseIdx int) {
		for _, af := range framer.Process(dibits, baseIdx) {
			syncHits.Add(1)
			mode := lastMode
			subHeader := false
			if af.FICHOK {
				mode = ysfVoiceMode(af.FICH)
				lastMode = mode
				subHeader = ysf.VFRSubHeader(af.FICH)
				if mode != saidMode && af.FICH.FI == ysf.AirFIComms {
					saidMode = mode
					c.log.Info("composer: ysf voice mode", "serial", serial,
						"mode", mode.String(), "data_type", af.FICH.DT)
				}
				if mode == ysfModeNone && af.FICH.FI == ysf.AirFIComms {
					otherFrames.Add(1)
				}
			} else {
				fichFailures.Add(1)
			}
			switch mode {
			case ysfModeVD2:
				vd2Frames.Add(1)
				for _, fr := range ysf.DecodeVD2Voice(af.Payload) {
					write(framing.PackBitsMSB(fr.Info), fr.Corrected)
				}
			case ysfModeVD1:
				vd1Frames.Add(1)
				for _, fr := range ysf.DecodeVD1Voice(af.Payload) {
					write(framing.PackBitsMSB(fr.Info), fr.Corrected)
				}
			case ysfModeVoiceFR:
				vfrFrames.Add(1)
				// A frame whose FICH failed is read as an ordinary
				// frame: the sub header is the first frame after the
				// header, and a header clears the mode.
				for _, fr := range ysf.DecodeVFRVoice(af.Payload, subHeader) {
					write(fr.Frame, fr.Corrected)
				}
			}
		}
	})

	touchTicker := time.NewTicker(c.touchEvery)
	defer touchTicker.Stop()
	ended := func(how string) {
		attrs := []any{"serial", serial,
			"voice_frames", voiceFrames.Load(), "vd2_frames", vd2Frames.Load(),
			"vd1_frames", vd1Frames.Load(), "voice_fr_frames", vfrFrames.Load(),
			"data_frames", otherFrames.Load(), "fich_failures", fichFailures.Load(),
			"sync_hits", syncHits.Load(), "adc_rail_pct", rail.pct(), "iq_samples", iqSamples}
		c.log.Info("composer: ysf voice chain ended"+how, attrs...)
		bt.recordDecode(attrs)
		// A call with NO frame sync at all was not a System Fusion
		// transmission as this receiver saw it. The first #1261 YSF
		// capture was an analog FM carrier carrying a 1 kHz test tone,
		// 57 % of its samples at the ADC rail; the chain logged nothing
		// that said so, and the operator read it as "YSF decodes no sound".
		if syncHits.Load() == 0 && float64(iqSamples) >= 0.5*iqHz {
			c.log.Warn("composer: ysf call carried no YSF frame sync at all — the carrier was not System Fusion C4FM (analog FM, a test tone, another digital mode), or the front end was overloaded; check adc_rail_pct and lower the gain if it is high",
				"serial", serial, "system", system, "seconds", float64(iqSamples)/iqHz, "adc_rail_pct", rail.pct())
		}
	}
	for {
		select {
		case <-ctx.Done():
			ended("")
			return
		case <-touchTicker.C:
		case iq, ok := <-iqCh:
			if !ok {
				ended(" (iq closed)")
				return
			}
			bt.observe(iq)
			rail.observe(iq)
			iqSamples += uint64(len(iq))
			rx.Process(fe.Process(nil, iq))
		}
	}
}

// ysfMode is the voice mode of a System Fusion frame, from its FICH.
type ysfMode uint8

const (
	ysfModeNone    ysfMode = iota // header, terminator, data: no voice frames
	ysfModeVD1                    // V/D mode 1
	ysfModeVD2                    // V/D mode 2 ("DN")
	ysfModeVoiceFR                // Voice Full Rate ("VW")
)

func (m ysfMode) String() string {
	switch m {
	case ysfModeVD1:
		return "V/D mode 1"
	case ysfModeVD2:
		return "V/D mode 2 (DN)"
	case ysfModeVoiceFR:
		return "Voice Full Rate (VW)"
	}
	return "data (no voice)"
}

// ysfVoiceMode reads a frame's voice mode from its FICH: a communications
// frame's data type, and no voice in a header, a terminator or a Data FR
// frame.
func ysfVoiceMode(f ysf.AirFICH) ysfMode {
	if f.FI != ysf.AirFIComms {
		return ysfModeNone
	}
	switch f.DT {
	case ysf.AirDTVDMode1:
		return ysfModeVD1
	case ysf.AirDTVDMode2:
		return ysfModeVD2
	case ysf.AirDTVoiceFR:
		return ysfModeVoiceFR
	}
	return ysfModeNone
}

// iqRailMeter counts input samples whose I or Q sits at the ADC rail, on
// every 64th sample (the figure is a percentage, not a per-sample gate). A
// u8 RTL-SDR sample at either rail scales to ±1.0 exactly; a cs16 one to
// ±0.99997.
type iqRailMeter struct{ seen, rail uint64 }

const iqRailLevel = 0.99

func (m *iqRailMeter) observe(iq []complex64) {
	for i := 0; i < len(iq); i += 64 {
		m.seen++
		re, im := real(iq[i]), imag(iq[i])
		if re >= iqRailLevel || re <= -iqRailLevel || im >= iqRailLevel || im <= -iqRailLevel {
			m.rail++
		}
	}
}

// pct is the share of observed samples at the rail, in whole percent.
func (m *iqRailMeter) pct() int {
	if m.seen == 0 {
		return 0
	}
	return int(100 * m.rail / m.seen)
}

// newYSFVoiceReceiver is the voice chain's System Fusion receiver, with
// carrier correction and a ±6.25 kHz channel filter on (issue #1261). Without
// the correction the 4-level slicer fails from ~200 Hz of carrier offset, and a
// real radio is routinely a few hundred hertz off; without the filter the
// discriminator sees the front end's whole ±24 kHz stream, neighbours
// included. Measured on synthetic streams; the only on-air capture so far
// (11 Nov) was not a System Fusion transmission (see TestYSFReplay).
func newYSFVoiceReceiver(sampleHz float64, sink ysf.DibitSink) *ysfrx.Receiver {
	rx := ysfrx.New(ysfrx.Options{
		SampleRateHz:        sampleHz,
		DeviationHz:         ysfVoiceDeviationHz,
		EnableAFC:           true,
		EnableChannelFilter: true,
		DibitSink:           sink,
	})
	// The chain starts at the grant, on a transmission that is already
	// running at an arbitrary symbol phase; seed the timing loop
	// feed-forward rather than lose the first frames to its pull-in.
	rx.ArmTimingAcquisition()
	return rx
}
