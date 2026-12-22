package espsdr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// How a continuous IQ run on the wire is read and stopped.
const (
	// iqsReadSlice is each read's deadline, so the reader notices a stop
	// request while the board is quiet.
	iqsReadSlice = 100 * time.Millisecond
	// iqsIdle is how long a running IQS may send nothing before the reader
	// takes the line as stalled. At 15.6 kS/s and 16 bits a frame comes
	// every 16 ms.
	iqsIdle = 3 * time.Second
	// iqsStopWait bounds the wait for IQSEND after the stop byte.
	iqsStopWait = 2 * time.Second
	// iqsRestartLimit is how many runs the board may end on its own in
	// iqsRestartWindow before the stream gives up.
	iqsRestartLimit  = 3
	iqsRestartWindow = 10 * time.Second
	// iqsChunkSeconds is how much IQ one delivered chunk holds, and
	// iqsDepth how many chunks wait for the consumer (about 0.5 s).
	iqsChunkSeconds = 0.02
	iqsDepth        = 24
)

// StreamStats counts what a continuous stream delivered and lost.
type StreamStats struct {
	// Samples is how many samples were delivered.
	Samples uint64
	// LostSamples is how many output samples never arrived: the board's
	// sample index jumped (a frame it dropped or work it abandoned, or a
	// frame damaged on the line).
	LostSamples uint64
	// Gaps is how many times the index jumped.
	Gaps uint64
	// HostDropped is how many samples the driver dropped because the
	// consumer was not reading.
	HostDropped uint64
	// CRCErrors is how many frames failed their check.
	CRCErrors uint64
	// Restarts is how many runs the board ended on its own and the driver
	// started again.
	Restarts uint64
	// Gain is the gain byte of the last frame (the firmware's gain
	// metadata from the first sample word).
	Gain byte
}

// iqsSession is a continuous stream a consumer holds open. Like the
// spectrum session it survives the commands sent while it runs: each one
// takes IQS off the wire and puts it back with the settings now in force,
// so a retune costs a gap.
type iqsSession struct {
	out    chan []complex64
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed when the session has ended
	wire   *iqsWire      // IQS running; nil while off the wire
	ends   []time.Time
	closed bool
}

// iqsWire is one IQS command's run, read by its own goroutine.
type iqsWire struct {
	stop   chan struct{} // closed to ask the reader to stop
	done   chan struct{} // closed when the reader has let go of the port
	rate   uint32
	dec    int
	bits   int
	shift  int
	cycles float64      // the residual mix, cycles per sample
	end    *SpectrumEnd // set by the reader when IQSEND arrived
	err    error        // set by the reader when it gave up
}

// StreamStats reports the continuous stream's counters (zero in burst
// mode).
func (d *Device) StreamStats() StreamStats {
	return StreamStats{
		Samples:     d.iqsSamples.Load(),
		LostSamples: d.iqsLost.Load(),
		Gaps:        d.iqsGaps.Load(),
		HostDropped: d.iqsHostDropped.Load(),
		CRCErrors:   d.iqsCRC.Load(),
		Restarts:    d.iqsRestarts.Load(),
		Gain:        byte(d.iqsGain.Load()),
	}
}

// streamIQS starts the continuous stream (StreamIQ at a stream rate).
func (d *Device) streamIQS(ctx context.Context) (<-chan []complex64, error) {
	if !d.streaming.CompareAndSwap(false, true) {
		return nil, errors.New("espsdr: stream already active")
	}
	sctx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	defer d.mu.Unlock()
	fail := func(err error) (<-chan []complex64, error) {
		d.streaming.Store(false)
		cancel()
		d.resumeSpectrumLocked()
		return nil, err
	}
	if err := d.usable(); err != nil {
		return fail(err)
	}
	// On-chip spectra pause while IQ streams: the board does one or the
	// other.
	if err := d.haltSpectrumLocked(); err != nil {
		return fail(err)
	}
	s := &iqsSession{out: make(chan []complex64, iqsDepth), ctx: sctx, cancel: cancel, done: make(chan struct{})}
	d.iqsSess = s
	if err := d.startIQSLocked(s); err != nil {
		d.iqsSess = nil
		return fail(err)
	}
	d.streamErr.Store(nil)
	d.stopStream, d.streamDone = cancel, s.done
	go func() {
		<-sctx.Done()
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.iqsSess != s {
			return
		}
		_ = d.haltIQSLocked()
		d.endIQSLocked(s, nil)
	}()
	return s.out, nil
}

// endIQSLocked closes a session that is off the wire and lets the on-chip
// spectra back on; mu is held. err, when set, is why the stream ended on
// its own.
func (d *Device) endIQSLocked(s *iqsSession, err error) {
	if d.iqsSess == s {
		d.iqsSess = nil
	}
	if s.closed {
		return
	}
	s.closed = true
	if err != nil {
		d.streamErr.Store(&err)
		d.log.Warn("espsdr: stream ended", "port", d.board.Port, "err", err)
	}
	close(s.out)
	d.streaming.Store(false)
	s.cancel()
	close(s.done)
	d.resumeSpectrumLocked()
}

// startIQSLocked puts s on the wire: IQS with the current rate, then a
// reader. mu is held and nothing else is on the wire.
func (d *Device) startIQSLocked(s *iqsSession) error {
	dec := streamRingHz / int(d.rate)
	bits := streamBits(d.rate)
	shift := streamShift(bits)
	cmd := fmt.Sprintf("IQS 0 %d %d %d %d 2", dec, bits, streamRingCode, shift)
	var line string
	var err error
	for attempt := 0; ; attempt++ {
		line, err = d.c.command(cmd)
		var re *ReplyError
		if err == nil || !errors.As(err, &re) {
			break
		}
		switch {
		case re.Code() == "gain" && attempt == 0:
			// The manual gain did not take: set it again.
			if gerr := d.applyGainLocked(d.gain); gerr != nil {
				return gerr
			}
			continue
		case re.Code() == "transport":
			return fmt.Errorf("espsdr: %s streams continuous IQ only over its native USB port (the firmware answered ERR transport)", d.board.Identity.Chip())
		}
		return fmt.Errorf("espsdr: start continuous IQ: %w", err)
	}
	if err != nil {
		return fmt.Errorf("espsdr: start continuous IQ: %w", err)
	}
	mhz, err := parseIQSStart(line, dec, bits, shift, 2)
	if err != nil {
		// The board may already be streaming frames: find the boundary.
		d.stopUnknownRunLocked()
		return err
	}
	if mhz != d.tunedMHz && d.tunedMHz != 0 {
		d.stopUnknownRunLocked()
		return fmt.Errorf("espsdr: IQS started at %d MHz where the board was tuned to %d", mhz, d.tunedMHz)
	}
	w := &iqsWire{
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
		rate:   d.rate,
		dec:    dec,
		bits:   bits,
		shift:  shift,
		cycles: d.cycles,
	}
	s.wire = w
	go d.readIQS(s, w)
	return nil
}

// stopUnknownRunLocked stops whatever the board may be sending and
// resynchronizes, for a run whose start reply did not make sense.
func (d *Device) stopUnknownRunLocked() {
	_, _ = d.port.Write([]byte("\n"))
	if err := d.c.sync(nonce(), syncTimeout); err != nil {
		d.broken = fmt.Errorf("espsdr: the line to the board was lost after a stream: %w", err)
	}
}

// haltIQSLocked takes the session's IQS off the wire so a command can be
// sent: the stop byte, then the reader runs to IQSEND. When the end is not
// found the line is resynchronized; when that fails the device is broken.
// mu is held.
func (d *Device) haltIQSLocked() error {
	if d.broken != nil {
		return d.broken
	}
	s := d.iqsSess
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
			d.log.Warn("espsdr: continuous IQ ended with an error", "port", d.board.Port, "end", w.end.String())
		}
		return nil
	}
	if werr != nil && errors.Is(werr, serialport.ErrGone) {
		d.broken = werr
		return werr
	}
	if err := d.c.sync(nonce(), syncTimeout); err != nil {
		d.broken = fmt.Errorf("espsdr: no end to the continuous IQ (%v) and resynchronizing failed: %w", w.err, err)
		return d.broken
	}
	return nil
}

// resumeIQSLocked puts the session back on the wire after a command. A
// failure to start ends the stream. mu is held.
func (d *Device) resumeIQSLocked() {
	s := d.iqsSess
	if s == nil || s.wire != nil || s.closed || d.closed {
		return
	}
	if s.ctx.Err() != nil {
		return
	}
	if d.broken != nil {
		d.endIQSLocked(s, d.broken)
		return
	}
	if err := d.startIQSLocked(s); err != nil {
		d.endIQSLocked(s, err)
	}
}

// haltWireLocked takes whatever runs on the wire off it, so a command can
// be sent: the continuous stream or the on-chip spectra. mu is held.
func (d *Device) haltWireLocked() error {
	if err := d.haltIQSLocked(); err != nil {
		return err
	}
	return d.haltSpectrumLocked()
}

// resumeWireLocked puts back what haltWireLocked took off. mu is held.
func (d *Device) resumeWireLocked() {
	d.resumeIQSLocked()
	d.resumeSpectrumLocked()
}

// readIQS reads one IQS run until IQSEND, a stop that found no end, a stall
// or a dead line, then restarts a run the board ended on its own.
func (d *Device) readIQS(s *iqsSession, w *iqsWire) {
	d.readIQSWire(s, w)
	close(w.done)
	select {
	case <-w.stop:
		return // halted: the halting side carries on
	default:
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.iqsSess != s || s.wire != w {
		return
	}
	s.wire = nil
	if w.end == nil {
		if errors.Is(w.err, serialport.ErrGone) {
			d.broken = w.err
		} else if err := d.c.sync(nonce(), syncTimeout); err != nil {
			d.broken = fmt.Errorf("espsdr: continuous IQ failed (%v) and resynchronizing failed: %w", w.err, err)
		}
		if d.broken != nil {
			d.endIQSLocked(s, d.broken)
			return
		}
	}
	now := time.Now()
	recent := s.ends[:0]
	for _, t := range s.ends {
		if now.Sub(t) < iqsRestartWindow {
			recent = append(recent, t)
		}
	}
	s.ends = append(recent, now)
	why := fmt.Sprint(w.err)
	if w.end != nil {
		why = w.end.String()
	}
	if len(s.ends) > iqsRestartLimit {
		d.endIQSLocked(s, fmt.Errorf("espsdr: the board keeps ending its continuous IQ (last: %s)", why))
		return
	}
	d.log.Warn("espsdr: continuous IQ stopped on the board; starting it again", "port", d.board.Port, "why", why)
	d.iqsRestarts.Add(1)
	// The samples between the two runs were never captured.
	sdr.NotifyIQDrop(d.info)
	d.resumeIQSLocked()
}

// readIQSWire reads frames, checks their sample indices, decodes, mixes and
// delivers them in chunks of iqsChunkSeconds.
func (d *Device) readIQSWire(s *iqsSession, w *iqsWire) {
	dec := newIQSDecoder(w.bits, w.dec)
	chunkN := max(256, int(float64(w.rate)*iqsChunkSeconds))
	chunk := make([]complex64, 0, chunkN)
	deliver := func() {
		if len(chunk) == 0 {
			return
		}
		select {
		case s.out <- chunk:
			d.iqsSamples.Add(uint64(len(chunk)))
		default:
			// The consumer is behind: drop this chunk, as a USB SDR
			// driver drops the newest buffer into a full queue.
			d.iqsHostDropped.Add(uint64(len(chunk)))
			sdr.NotifyIQDrop(d.info)
		}
		chunk = make([]complex64, 0, chunkN)
	}
	defer deliver()
	crcSeen := 0
	var next uint64
	started := false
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
		if !stopAt.IsZero() && time.Since(stopAt) > iqsStopWait {
			w.err = errors.New("no IQSEND after the stop")
			return
		}
		_ = d.port.SetReadDeadline(time.Now().Add(iqsReadSlice))
		n, err := d.c.r.Read(buf)
		if n > 0 {
			last = time.Now()
			evs := dec.feed(buf[:n])
			if dec.crcErrors != crcSeen {
				d.iqsCRC.Add(uint64(dec.crcErrors - crcSeen))
				crcSeen = dec.crcErrors
			}
			for _, ev := range evs {
				if ev.end != nil {
					w.end = ev.end
					return
				}
				f := ev.frame
				d.iqsGain.Store(uint32(f.Gain))
				d.frameGain.Store(uint32(f.Gain) + 1)
				if started && f.Index != next {
					// The index jumped: samples the board never sent (or a
					// frame lost on the line). Deliver what came before
					// the gap on its own, so no chunk spans one.
					deliver()
					if f.Index > next {
						d.iqsLost.Add(f.Index - next)
					}
					d.iqsGaps.Add(1)
					sdr.NotifyIQDrop(d.info)
				}
				started = true
				at := len(chunk)
				chunk = decodeIQS(f, chunk)
				mixAt(chunk[at:], w.cycles, f.Index)
				next = f.Index + uint64(f.Samples)
				if len(chunk) >= chunkN {
					deliver()
				}
			}
		}
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				if stopAt.IsZero() && time.Since(last) > iqsIdle {
					w.err = fmt.Errorf("the board sent nothing for %v", iqsIdle)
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
