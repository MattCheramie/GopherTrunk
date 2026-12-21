package main

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/api"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/espsdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// onChipSpectra is a board that computes spectra itself (an ESP-SDR board).
type onChipSpectra interface {
	SpectrumSizes() []int
	StreamSpectrum(ctx context.Context, n int) (<-chan espsdr.SpectrumFrame, error)
}

// onChipHub shares each board's one on-chip spectrum run among the views
// open on it. The zero value is ready.
type onChipHub struct {
	mu   sync.Mutex
	runs map[string]*onChipRun
}

type onChipRun struct {
	n      int
	subs   map[chan espsdr.SpectrumFrame]struct{}
	cancel context.CancelFunc
}

// subscribe joins the board's run at n bins, starting it when none runs. A
// run at another size refuses: the board computes one size at a time. The
// channel closes when the run ends (the board stopped, or a rate without n
// bins); release leaves it, and the last to leave stops the run.
func (h *onChipHub) subscribe(serial string, dev onChipSpectra, n int) (<-chan espsdr.SpectrumFrame, func(), error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs == nil {
		h.runs = make(map[string]*onChipRun)
	}
	run := h.runs[serial]
	if run != nil && run.n != n {
		return nil, nil, fmt.Errorf("spectrum: %s is computing %d-bin spectra for another view; it computes one size at a time", serial, run.n)
	}
	if run == nil {
		ctx, cancel := context.WithCancel(context.Background())
		frames, err := dev.StreamSpectrum(ctx, n)
		if err != nil {
			cancel()
			return nil, nil, fmt.Errorf("spectrum: %w", err)
		}
		run = &onChipRun{n: n, subs: make(map[chan espsdr.SpectrumFrame]struct{}), cancel: cancel}
		h.runs[serial] = run
		go h.fanOut(serial, run, frames)
	}
	ch := make(chan espsdr.SpectrumFrame, 8)
	run.subs[ch] = struct{}{}
	release := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := run.subs[ch]; !ok {
			return
		}
		delete(run.subs, ch)
		if len(run.subs) == 0 {
			run.cancel()
			if h.runs[serial] == run {
				delete(h.runs, serial)
			}
		}
	}
	return ch, release, nil
}

func (h *onChipHub) fanOut(serial string, run *onChipRun, frames <-chan espsdr.SpectrumFrame) {
	for f := range frames {
		h.mu.Lock()
		for ch := range run.subs {
			select {
			case ch <- f:
			default: // that view is behind; it averages what it gets
			}
		}
		h.mu.Unlock()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range run.subs {
		close(ch)
	}
	run.subs = nil
	run.cancel()
	if h.runs[serial] == run {
		delete(h.runs, serial)
	}
}

// openOnChipStream serves a Spectrum view from the board's on-chip FFT:
// the frames that arrive between two display frames are averaged in power
// and sent at fps (10 when 0), stamped with the board's LO.
func (p *spectrumProvider) openOnChipStream(ctx context.Context, serial string, dev onChipSpectra, fftSize int, fps float64) (<-chan api.SpectrumFrame, func(), error) {
	frames, release, err := p.onChip.subscribe(serial, dev, fftSize)
	if err != nil {
		return nil, nil, err
	}
	if fps <= 0 {
		fps = 10
	}
	every := time.Duration(float64(time.Second) / fps)
	streamCtx, cancel := context.WithCancel(ctx)
	wireOut := make(chan api.SpectrumFrame, 8)
	go func() {
		defer close(wireOut)
		var avg espsdr.SpectrumAverager
		var sent time.Time
		for {
			select {
			case <-streamCtx.Done():
				return
			case f, ok := <-frames:
				if !ok {
					return
				}
				avg.Add(f)
				if time.Since(sent) < every {
					continue
				}
				bins := make([]float32, fftSize)
				center, rate, at := avg.Emit(bins)
				sent = time.Now()
				select {
				case wireOut <- api.SpectrumFrame{TimestampNs: at.UnixNano(), CenterHz: center, SampleRateHz: rate, Bins: bins}:
				case <-streamCtx.Done():
					return
				}
			}
		}
	}()
	return wireOut, func() { cancel(); release() }, nil
}

// spectrumSourceFor picks how a Spectrum view of br's device is computed:
// on chip when the board offers fftSize at its current rate and no IQ
// stream holds it (the board does one or the other); otherwise from IQ, and
// then a burst board refuses an FFT longer than its bursts, which would
// span the gap between two of them.
func spectrumSourceFor(serial string, br *iqtap.Broker, fftSize int) (onChipSpectra, error) {
	inner := br.Inner()
	if dev, ok := inner.(onChipSpectra); ok && !br.Stats().Streaming {
		if slices.Contains(dev.SpectrumSizes(), fftSize) {
			return dev, nil
		}
	}
	if n, burst := sdr.IsBurstDevice(inner); burst && fftSize > n {
		return nil, fmt.Errorf("spectrum: %s delivers IQ in bursts of %d samples; a %d-point FFT would span the gap between two of them: ask for %d bins or fewer", serial, n, fftSize, n)
	}
	return nil, nil
}

// burstSamplesOf is the device's burst length, 0 for a continuous stream.
func burstSamplesOf(br *iqtap.Broker) int {
	n, _ := sdr.IsBurstDevice(br.Inner())
	return n
}

// onChipSizesOf lists the FFT sizes the device computes itself.
func onChipSizesOf(br *iqtap.Broker) []int {
	if dev, ok := br.Inner().(onChipSpectra); ok {
		return dev.SpectrumSizes()
	}
	return nil
}
