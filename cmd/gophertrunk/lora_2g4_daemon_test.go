package main

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/radio/lora"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr/espsdrtest"
	"github.com/MattCheramie/GopherTrunk/internal/storage"
)

// upsampleSinc interpolates in from inRate to the higher outRate with a
// Blackman-windowed sinc written here, so the fixture shares nothing with
// the driver's or the receiver's resamplers.
func upsampleSinc(in []complex64, inRate, outRate float64) []complex128 {
	const half = 24
	out := make([]complex128, int(float64(len(in))*outRate/inRate))
	for k := range out {
		x := float64(k) * inRate / outRate
		i0 := int(math.Floor(x))
		var acc complex128
		for i := i0 - half + 1; i <= i0+half; i++ {
			if i < 0 || i >= len(in) {
				continue
			}
			u := x - float64(i)
			s := 1.0
			if u != 0 {
				s = math.Sin(math.Pi*u) / (math.Pi * u)
			}
			w := 0.42 + 0.5*math.Cos(math.Pi*u/half) + 0.08*math.Cos(2*math.Pi*u/half)
			acc += complex128(in[i]) * complex(s*w, 0)
		}
		out[k] = acc
	}
	return out
}

// TestDaemonDecodes2G4LoRaFromAnS31: an ESP32-S31 on the network, at a
// 2 MS/s sample rate (the board streams 16 MS/s and the driver filters on
// the host), carries a 2.44 GHz LoRa frame at 812.5 kHz, SF7, 200 kHz from
// its centre. The config writes the bandwidth rounded, as "812 kHz", which
// would set the receiver's chirp rate 0.06 % off: the daemon decodes at the
// SX1280's exact 812500 Hz and says so in a start-up warning. The frame is
// published on the bus with the bandwidth it was decoded at. Not tested on
// hardware yet: the air is the fake board's.
func TestDaemonDecodes2G4LoRaFromAnS31(t *testing.T) {
	const (
		center = 2_440_000_000
		offset = 200_000
		sf     = 7
		modOSF = 2
	)
	pl := []byte("2.4 GHz LoRa through an ESP32-S31")
	frame := lora.LoRaModulate(pl, sf, 1, modOSF, lora.BW812, true, 0x12)
	frame = append(frame, make([]complex64, len(frame))...) // a gap as long again
	air := upsampleSinc(frame, float64(lora.BW812)*modOSF, 16_000_000)
	for i := range air {
		air[i] *= 40 // 8-bit steps, beside the fake's noise of 3
	}

	b := espsdrtest.NewS31Board(t)
	b.Set(func(b *espsdrtest.S31Board) {
		b.ToneAmp = 0
		b.Air = air
		b.AirHz = center + offset
	})
	entry := config.ESPSDRConfig{Host: b.Host, SampleRate: 2_000_000, CenterFreqHz: center}
	serial := config.ESPSDRSerial(entry)
	cfg := espSDRDaemonConfig(entry)
	cfg.LoRa.Channels = []config.LoRaChannelConfig{{
		Serial:      serial,
		CenterHz:    center,
		Bandwidth:   812_000,
		SubChannels: []config.LoRaSubChannelConfig{{OffsetHz: offset, SpreadingFactor: sf, SyncWord: 0x12}},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	d, err := NewDaemon(cfg, "lora-2g4-daemon-test", quietLog())
	if err != nil {
		t.Fatalf("NewDaemon: %v", err)
	}
	t.Cleanup(d.Close)
	warned := false
	for _, w := range d.startupWarnings {
		if strings.Contains(w, "812000") && strings.Contains(w, "812500") {
			warned = true
		}
	}
	if !warned {
		t.Errorf("no start-up warning names the rounded bandwidth; warnings %q", d.startupWarnings)
	}
	if len(d.loraReceivers) != 1 || d.loraReceivers[0] == nil {
		t.Fatalf("LoRa receivers %v", d.loraReceivers)
	}
	rcv := d.loraReceivers[0]
	if rcv.InputRateHz() != 2_000_000 {
		t.Fatalf("receiver built for %d S/s, want the board's 2 MS/s", rcv.InputRateHz())
	}

	sub := d.bus.Subscribe()
	defer sub.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		spec := d.loraSpecs[0]
		_ = d.runSingleChannelDecoder(ctx, "lora", spec.serial, spec.freq, nil, rcv.Process)
	}()
	defer func() { cancel(); <-done }()

	deadline := time.After(20 * time.Second)
	for {
		select {
		case ev := <-sub.C:
			if ev.Kind != events.KindLoRaFrame {
				continue
			}
			f, ok := ev.Payload.(storage.LoRaFrame)
			if !ok || !f.CRCOK {
				continue
			}
			if f.PayloadHex != hexBytes(pl) || f.SF != sf || f.BandwidthHz != int(lora.BW812) || f.FrequencyHz != center+offset {
				t.Fatalf("frame %+v, want %q at SF%d, 812500 Hz, %d Hz", f, pl, sf, uint32(center+offset))
			}
			_, boardRate, _, _, transport := b.Settings()
			if boardRate != 16_000_000 || transport != "ethernet" {
				t.Errorf("the board streamed at %d over %q, want 16 MS/s over ethernet", boardRate, transport)
			}
			return
		case <-deadline:
			t.Fatalf("no CRC-valid frame in 20 s; receiver stats %+v", rcv.Stats())
		}
	}
}

func hexBytes(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 2*len(b))
	for i, c := range b {
		out[2*i], out[2*i+1] = digits[c>>4], digits[c&15]
	}
	return string(out)
}
