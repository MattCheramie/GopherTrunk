package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/listen"
	gtlog "github.com/MattCheramie/GopherTrunk/internal/log"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

const (
	// listenBlock is how much audio one PCM block carries: short enough
	// that the listener hears a change of frequency at once, long enough
	// that the HTTP stream is not a write per IQ chunk.
	listenBlock = 20 * time.Millisecond
	// listenQueue is how much audio may wait for the HTTP writer before the
	// session drops blocks. A reader that far behind is not going to catch
	// up, and the demodulator must never wait for it: it would stop reading
	// IQ and the broker would start dropping that instead.
	listenQueue = time.Second
)

// The API finds the listen half of the spectrum provider by type assertion,
// so a drifted method signature would turn the route into a quiet 503.
var _ api.SpectrumListenProvider = (*spectrumProvider)(nil)

// listenRoleRefusal says why an SDR in this role cannot be listened to, or
// returns "" when it can; streaming is whether the device's iqtap broker is
// carrying IQ right now.
//
// A trunking voice SDR is streamed by the call it is following, through the
// device itself and not its broker, and acquireViewerIQ will not start a
// stream on one (it would collide with the next call): a session there would
// open and never receive a sample. The conventional scanner's SDR is a voice
// SDR too, but the scanner streams it through the broker, so that one can be
// listened to.
func listenRoleRefusal(serial string, role sdr.Role, streaming bool) string {
	if role == sdr.RoleVoice && !streaming {
		return serial + " is a voice SDR: its IQ goes straight to the call it is following, so there is nothing here to listen to. Pick a control, wideband or dedicated SDR"
	}
	return ""
}

// OpenListen implements api.SpectrumListenProvider: it demodulates one
// frequency out of the IQ the named SDR is already delivering and returns
// the audio as PCM blocks.
//
// The session is one more subscriber on the device's iqtap broker, like a
// spectrum view, so it changes nothing about the SDR: no retune, no gain or
// rate change. Where the frequency sits in the stream is worked out again
// for every chunk from the broker's current centre, so a device that is
// retuned under the session (a hunting control SDR, the scanner) is followed
// and the audio goes silent while the frequency is out of its span.
func (p *spectrumProvider) OpenListen(ctx context.Context, serial string, req api.ListenRequest) (<-chan []int16, uint32, func(), error) {
	if p == nil {
		return nil, 0, nil, errors.New("spectrum: provider not wired")
	}
	if _, ok := p.groupPlanFor(serial); ok {
		return nil, 0, nil, &api.ListenRefusedError{Reason: serial + " is an SDR group: listening needs one SDR's stream, so open one of its members"}
	}
	br, ok := p.brokers[serial]
	if !ok {
		return nil, 0, nil, fmt.Errorf("spectrum: serial %q is not a known SDR: %w", serial, api.ErrUnknownDevice)
	}
	if reason := burstIQRefusal(serial, br, "listening"); reason != "" {
		return nil, 0, nil, &api.ListenRefusedError{Reason: reason}
	}
	if p.pool != nil {
		if e := p.pool.FindBySerial(serial); e != nil {
			if reason := listenRoleRefusal(serial, e.Role, br.Stats().Streaming); reason != "" {
				return nil, 0, nil, &api.ListenRefusedError{Reason: reason}
			}
		}
	}
	rate := br.SampleRateHz()
	if rate == 0 {
		return nil, 0, nil, &api.ListenRefusedError{Reason: serial + " has no sample rate yet: tune it first"}
	}
	rx, err := listen.New(listen.Options{
		SampleRateHz: float64(rate),
		Mode:         req.Mode,
		DeemphasisUs: req.DeemphasisUs,
	})
	if err != nil {
		// The device cannot carry this mode (broadcast FM on a narrow
		// stream) or the request names no mode: both are the request's
		// fault, in words written for whoever sent it.
		return nil, 0, nil, &api.ListenRefusedError{Reason: strings.TrimPrefix(err.Error(), "listen: ")}
	}

	audioRate := rx.AudioRateHz()
	blockLen := int(listenBlock.Seconds() * float64(audioRate))
	out := make(chan []int16, int(listenQueue/listenBlock))

	release := p.viewerIQ.acquire(serial)
	sub := br.Subscribe()
	streamCtx, cancel := context.WithCancel(ctx)
	started := time.Now()
	done := make(chan struct{})
	// Written by the demodulator goroutine only; read after done closes.
	var lateBlocks uint64

	p.log.Info("spectrum: listen started",
		"serial", serial, "frequency_hz", req.FreqHz, "mode", string(req.Mode),
		"sdr_rate_hz", rate, "audio_rate_hz", audioRate)

	go func() {
		defer close(done)
		defer close(out)
		defer gtlog.Recover(p.log, "spectrum-listen", nil)
		var pcm []int16
		block := make([]int16, 0, blockLen)
		for {
			select {
			case <-streamCtx.Done():
				return
			case chunk, ok := <-sub.C:
				if !ok {
					return
				}
				if br.SampleRateHz() != rate {
					// The receiver was built for the old rate. Ending the
					// stream is the honest answer: the client asks again
					// and gets one built for the new rate.
					p.log.Info("spectrum: listen ended because the SDR's sample rate changed",
						"serial", serial, "was_hz", rate, "now_hz", br.SampleRateHz())
					return
				}
				pcm = rx.Process(pcm, chunk, float64(req.FreqHz)-float64(br.CenterHz()))
				for rest := pcm; len(rest) > 0; {
					n := min(blockLen-len(block), len(rest))
					block = append(block, rest[:n]...)
					rest = rest[n:]
					if len(block) < blockLen {
						break
					}
					select {
					case out <- block:
					default:
						lateBlocks++
					}
					block = make([]int16, 0, blockLen)
				}
			}
		}
	}()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			cancel()
			sub.Close()
			release()
			<-done
			lasted := time.Since(started).Round(time.Millisecond)
			p.log.Info("spectrum: listen ended",
				"serial", serial, "frequency_hz", req.FreqHz, "mode", string(req.Mode),
				"duration", lasted, "audio_blocks_dropped", lateBlocks)
			if lost := sub.Dropped(); lost > 0 {
				p.log.Warn("spectrum: a listen session could not keep up with the SDR and lost IQ, so its audio had gaps; the decoders on this SDR read their own copy and are not affected",
					"serial", serial, "frequency_hz", req.FreqHz, "mode", string(req.Mode),
					"iq_chunks_dropped", lost, "duration", lasted)
			}
		})
	}
	return out, audioRate, cleanup, nil
}
