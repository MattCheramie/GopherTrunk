package espsdr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// How a spectrum run on the wire is read and stopped.
const (
	// specReadSlice is each read's deadline, so the reader notices a stop
	// request while the board is quiet.
	specReadSlice = 100 * time.Millisecond
	// specIdle is how long a running SPEC may send nothing before the
	// reader takes the line as stalled. A snapshot board at 2048 bins and
	// 4 MS/s still sends several frames a second.
	specIdle = 5 * time.Second
	// specStopWait bounds the wait for SPECEND after the stop byte.
	specStopWait = 2 * time.Second
	// specRestartLimit is how many runs the board may end on its own in
	// specRestartWindow before the stream gives up.
	specRestartLimit  = 3
	specRestartWindow = 10 * time.Second
	// specFrameDepth is how many frames wait for the consumer; a slower
	// consumer loses the oldest-but-one, never blocks the reader.
	specFrameDepth = 8
)

// specSession is a spectrum stream a consumer holds open. It survives the
// commands sent while it runs: each one takes SPEC off the wire (the board
// reads any byte as a stop) and puts it back afterwards with the settings
// now in force. While an IQ stream runs it stays off the wire.
type specSession struct {
	n      int
	out    chan SpectrumFrame
	ctx    context.Context
	wire   *specWire // SPEC running; nil while off the wire
	gen    uint64
	ends   []time.Time // when the board ended runs on its own
	closed bool
}

// specWire is one SPEC command's run, read by its own goroutine.
type specWire struct {
	gen      uint64
	stop     chan struct{} // closed to ask the reader to stop
	done     chan struct{} // closed when the reader has let go of the port
	centerHz uint64
	rate     uint32
	end      *SpectrumEnd // set by the reader when SPECEND arrived
	err      error        // set by the reader when it gave up
}

// SpectrumInfo asks the board which on-chip spectra it computes on this
// connection (SPECINFO?) and caches the answer. A board whose firmware does
// not advertise SPEC, SPECN and SPECCAPS, or a Spec with BurstSpectraOnly,
// offers none.
func (d *Device) SpectrumInfo() (SpectrumInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.spectrumInfoLocked()
}

func (d *Device) spectrumInfoLocked() (SpectrumInfo, error) {
	if d.specInfo != nil {
		return *d.specInfo, nil
	}
	if d.spec.BurstSpectraOnly || !d.board.Caps.Has("SPEC") || !d.board.Caps.Has("SPECN") || !d.board.Caps.Has("SPECCAPS") {
		d.specInfo = &SpectrumInfo{}
		return *d.specInfo, nil
	}
	if err := d.usable(); err != nil {
		return SpectrumInfo{}, err
	}
	if err := d.haltSpectrumLocked(); err != nil {
		return SpectrumInfo{}, err
	}
	defer d.resumeSpectrumLocked()
	line, err := d.c.command("SPECINFO?")
	if err != nil {
		return SpectrumInfo{}, fmt.Errorf("espsdr: SPECINFO?: %w", err)
	}
	info, err := ParseSpectrumInfo(line)
	if err != nil {
		return SpectrumInfo{}, err
	}
	d.specInfo = &info
	return info, nil
}

// SpectrumSizes lists the FFT sizes the board computes on chip at its
// current rate on this connection, smallest first; none when it offers no
// on-chip spectra (or SPECINFO? could not be read).
func (d *Device) SpectrumSizes() []int {
	d.mu.Lock()
	defer d.mu.Unlock()
	info, err := d.spectrumInfoLocked()
	if err != nil {
		return nil
	}
	return info.Sizes(d.rate)
}

// SpectrumContinuous reports whether the board's n-bin spectra at its
// current rate come from continuous capture (no gaps between FFTs).
func (d *Device) SpectrumContinuous(n int) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	info, err := d.spectrumInfoLocked()
	if err != nil {
		return false
	}
	p, ok := info.Profile(d.rate, n)
	return ok && p.Continuous
}

// StreamSpectrum runs the board's on-chip FFT at n bins until ctx ends,
// delivering one frame per batch of FFTs the board completes (mean
// detector). A retune, gain or rate change stops the run and starts it
// again with the new settings; a rate that does not offer n bins ends the
// stream. While StreamIQ runs, the spectra pause. Only one spectrum stream
// runs at a time. Not tested on hardware yet.
func (d *Device) StreamSpectrum(ctx context.Context, n int) (<-chan SpectrumFrame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return nil, err
	}
	if d.specSess != nil {
		return nil, errors.New("espsdr: a spectrum stream is already running on this board")
	}
	info, err := d.spectrumInfoLocked()
	if err != nil {
		return nil, err
	}
	if _, ok := info.Profile(d.rate, n); !ok {
		return nil, fmt.Errorf("espsdr: %s computes no %d-bin spectrum at %s on chip (it offers %v)",
			d.board.Identity.Chip(), n, formatRate(d.rate), info.Sizes(d.rate))
	}
	s := &specSession{n: n, out: make(chan SpectrumFrame, specFrameDepth), ctx: ctx}
	d.specSess = s
	if !d.streaming.Load() {
		if err := d.startSpectrumLocked(s); err != nil {
			d.specSess = nil
			return nil, err
		}
	}
	go func() {
		<-ctx.Done()
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.specSess != s {
			return
		}
		_ = d.haltSpectrumLocked()
		d.endSpectrumLocked(s)
	}()
	return s.out, nil
}

// endSpectrumLocked closes a session that is off the wire; mu is held.
func (d *Device) endSpectrumLocked(s *specSession) {
	if d.specSess == s {
		d.specSess = nil
	}
	if !s.closed {
		s.closed = true
		close(s.out)
	}
}

// startSpectrumLocked puts s on the wire: SPEC with the current rate's
// profile for its size, then a reader. mu is held and nothing else is on
// the wire.
func (d *Device) startSpectrumLocked(s *specSession) error {
	info, err := d.spectrumInfoLocked()
	if err != nil {
		return err
	}
	p, ok := info.Profile(d.rate, s.n)
	if !ok {
		return fmt.Errorf("espsdr: %s computes no %d-bin spectrum at %s on chip", d.board.Identity.Chip(), s.n, formatRate(d.rate))
	}
	cmd := fmt.Sprintf("SPEC 0 %d %d 0 %d %d", p.Stride, p.UnitsPerFrame, p.RateCode, s.n)
	line, err := d.c.command(cmd)
	if err != nil {
		return fmt.Errorf("espsdr: start on-chip spectra: %w", err)
	}
	mhz, err := parseSpectrumStart(line, s.n, d.rate)
	if err != nil {
		// The board may already be streaming frames: find the boundary.
		d.stopUnknownSpectrumLocked()
		return err
	}
	s.gen++
	scale := 1 + float64(d.ppm)*1e-6
	w := &specWire{
		gen:      s.gen,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		centerHz: uint64(math.Round(float64(mhz) * 1e6 * scale)),
		rate:     d.rate,
	}
	s.wire = w
	go d.readSpectrum(s, w)
	return nil
}

// stopUnknownSpectrumLocked stops whatever the board may be sending and
// resynchronizes, for a SPEC whose reply did not make sense.
func (d *Device) stopUnknownSpectrumLocked() {
	_, _ = d.port.Write([]byte("\n"))
	if err := d.c.sync(nonce(), syncTimeout); err != nil {
		d.broken = fmt.Errorf("espsdr: the line to the board was lost after a spectrum run: %w", err)
	}
}

// haltSpectrumLocked takes the session's SPEC off the wire so a command can
// be sent: the stop byte, then the reader runs to SPECEND. When the end is
// not found the line is resynchronized; when that fails the device is
// broken (the board must be reopened). mu is held.
func (d *Device) haltSpectrumLocked() error {
	if d.broken != nil {
		return d.broken
	}
	s := d.specSess
	if s == nil || s.wire == nil {
		return nil
	}
	w := s.wire
	_ = d.port.SetWriteDeadline(time.Now().Add(d.c.reply))
	_, werr := d.port.Write([]byte("\n"))
	close(w.stop)
	<-w.done
	s.wire = nil
	if w.end != nil {
		if w.end.Status != 0 {
			d.log.Warn("espsdr: on-chip spectra ended with an error", "port", d.board.Port, "end", w.end.String())
		}
		return nil
	}
	if werr != nil && errors.Is(werr, serialport.ErrGone) {
		d.broken = werr
		return werr
	}
	if err := d.c.sync(nonce(), syncTimeout); err != nil {
		d.broken = fmt.Errorf("espsdr: no end to the on-chip spectra (%v) and resynchronizing failed: %w", w.err, err)
		return d.broken
	}
	return nil
}

// resumeSpectrumLocked puts the session back on the wire after a command,
// unless an IQ stream holds the board or it is broken. A rate without the
// session's size ends the session. mu is held.
func (d *Device) resumeSpectrumLocked() {
	s := d.specSess
	if s == nil || s.wire != nil || s.ctx.Err() != nil || d.closed || d.broken != nil || d.streaming.Load() {
		return
	}
	if err := d.startSpectrumLocked(s); err != nil {
		d.log.Warn("espsdr: on-chip spectra stopped", "port", d.board.Port, "err", err)
		d.endSpectrumLocked(s)
	}
}

// readSpectrum reads one SPEC run until SPECEND, a stop that found no end,
// a stall or a dead line. It alone uses the port while the run lasts.
func (d *Device) readSpectrum(s *specSession, w *specWire) {
	d.readSpectrumWire(s, w)
	close(w.done)
	select {
	case <-w.stop:
		return // halted: the halting side carries on
	default:
	}
	// The board ended the run on its own, or the line failed.
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.specSess != s || s.wire != w {
		return
	}
	s.wire = nil
	if w.end == nil {
		if errors.Is(w.err, serialport.ErrGone) {
			d.broken = w.err
		} else if err := d.c.sync(nonce(), syncTimeout); err != nil {
			d.broken = fmt.Errorf("espsdr: on-chip spectra failed (%v) and resynchronizing failed: %w", w.err, err)
		}
		if d.broken != nil {
			d.log.Warn("espsdr: on-chip spectra ended", "port", d.board.Port, "err", d.broken)
			d.endSpectrumLocked(s)
			return
		}
	}
	now := time.Now()
	recent := s.ends[:0]
	for _, t := range s.ends {
		if now.Sub(t) < specRestartWindow {
			recent = append(recent, t)
		}
	}
	s.ends = append(recent, now)
	why := fmt.Sprint(w.err)
	if w.end != nil {
		why = w.end.String()
	}
	if len(s.ends) > specRestartLimit {
		d.log.Warn("espsdr: on-chip spectra keep stopping; giving up", "port", d.board.Port, "last", why)
		d.endSpectrumLocked(s)
		return
	}
	d.log.Warn("espsdr: on-chip spectra stopped on the board; starting them again", "port", d.board.Port, "why", why)
	d.resumeSpectrumLocked()
}

func (d *Device) readSpectrumWire(s *specSession, w *specWire) {
	dec := newSpectrumDecoder(s.n)
	buf := make([]byte, 16<<10)
	last := time.Now()
	var stopAt time.Time
	for {
		if stopAt.IsZero() {
			select {
			case <-w.stop:
				stopAt = time.Now()
			default:
			}
		}
		if !stopAt.IsZero() && time.Since(stopAt) > specStopWait {
			w.err = errors.New("no SPECEND after the stop")
			return
		}
		_ = d.port.SetReadDeadline(time.Now().Add(specReadSlice))
		n, err := d.c.r.Read(buf)
		if n > 0 {
			last = time.Now()
			for _, ev := range dec.feed(buf[:n]) {
				switch {
				case ev.end != nil:
					w.end = ev.end
					return
				case ev.frame != nil:
					f := *ev.frame
					f.CenterHz, f.SampleRateHz, f.Time = w.centerHz, w.rate, last
					d.frameGain.Store(uint32(f.Gain) + 1)
					select {
					case s.out <- f:
					default:
						// The consumer is behind: drop the oldest waiting
						// frame so the newest gets in.
						select {
						case <-s.out:
						default:
						}
						select {
						case s.out <- f:
						default:
						}
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				if stopAt.IsZero() && time.Since(last) > specIdle {
					w.err = fmt.Errorf("the board sent nothing for %v", specIdle)
					return
				}
				continue
			}
			if errors.Is(err, io.EOF) {
				err = fmt.Errorf("%w: %w", serialport.ErrGone, err)
			}
			w.err = err
			return
		}
	}
}
