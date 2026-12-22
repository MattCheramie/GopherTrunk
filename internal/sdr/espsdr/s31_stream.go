package espsdr

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// How an ESP32-S31 stream is received.
const (
	// s31BatchPackets is how many datagrams the reader hands over at a
	// time, and s31Batches how many batches wait for the processor: 8192
	// packets, 0.14 s at 40 MS/s.
	s31BatchPackets = 32
	s31Batches      = 256
	// s31ReadSlice is each read's deadline, so the reader notices a stop
	// and hands over a part batch while the stream is slow.
	s31ReadSlice = 50 * time.Millisecond
	// s31Stall is how long the stream may bring nothing before the driver
	// asks the board what happened.
	s31Stall = 1500 * time.Millisecond
	// s31Unreachable is how long the board may fail to answer, its stream
	// stalled, before the stream ends with an error.
	s31Unreachable = 10 * time.Second
	// s31RestartLimit is how many times in s31RestartWindow the driver
	// starts a stalled stream again before it gives up.
	s31RestartLimit  = 3
	s31RestartWindow = 30 * time.Second
	// s31ChunkSeconds is how much IQ one delivered chunk holds, and
	// s31QueueSeconds how much waits for the consumer before chunks are
	// dropped.
	s31ChunkSeconds = 0.005
	s31QueueSeconds = 0.4
	// s31RecvBuffer is the UDP receive buffer asked for; the system may
	// grant less (Linux caps it at net.core.rmem_max).
	s31RecvBuffer = 32 << 20
	// s31BufferSeconds is the least stream the granted buffer should hold.
	s31BufferSeconds = 0.02
	// s31DCCornerHz is the host's DC removal: a one-pole tracker this slow
	// takes out the converter's residual offset and nothing a channel
	// carries.
	s31DCCornerHz = 10
	// s31InvalidLimit is how many datagrams in a row from the board may
	// fail to parse before the stream ends.
	s31InvalidLimit = 256
	// s31StartRetries is how many times a start the board refuses with
	// "Invalid UDP destination" (its ARP cache did not hold the host yet;
	// the refusal sent an ARP request) is sent again.
	s31StartRetries = 3
	// s31RestartWarnEvery limits the warning for restarts the board makes
	// on its own.
	s31RestartWarnEvery = 30 * time.Second
)

// s31Params is what the processor needs from the device's settings,
// swapped whole when they change.
type s31Params struct {
	epoch     uint32 // the epoch the samples should carry
	ours      bool   // the epoch began with GopherTrunk's own request
	boardRate uint32
	outRate   uint32
	m         int
	cycles    float64
}

type s31Batch struct {
	buf   [s31BatchPackets][ESR2PacketBytes]byte
	n     [s31BatchPackets]int
	count int
}

// s31Session is one stream.
type s31Session struct {
	d      *NetDevice
	ctx    context.Context
	cancel context.CancelFunc
	conn   *net.UDPConn
	port   int
	board  netip.Addr
	out    chan []complex64

	params     atomic.Pointer[s31Params]
	pending    atomic.Int32 // requests in flight that start a new epoch
	lastPacket atomic.Int64 // unix ns of the last packet accepted
	received   atomic.Bool  // a packet ever arrived
	wake       chan struct{}
	full, free chan *s31Batch
	wg         sync.WaitGroup
	done       chan struct{}
}

// StreamIQ implements sdr.Device: it starts the board streaming to a UDP
// port of this host and delivers the samples until ctx ends or the stream
// fails (see StreamErr).
func (d *NetDevice) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errClosed
	}
	if d.sess != nil {
		return nil, errors.New("espsdr: stream already active")
	}
	st, err := d.c.request(ctx, "status", nil)
	if err != nil {
		return nil, err
	}
	d.linkMbps = st.EthernetMbps
	if d.spec.BoardRate == 0 && d.m > 1 && !s31LinkCarries(d.boardRate, d.linkMbps) {
		// The link slowed since the rate was planned: plan it again.
		if board, m, err := s31RatePlan(d.outRate, 0, d.linkMbps); err == nil {
			d.boardRate, d.m = board, m
			_, d.cycles, _ = s31Tuning(d.centerHz, board, d.outRate, d.ppm)
		}
	}
	if need := S31LinkMbps(d.boardRate); st.EthernetMbps > 0 && need > 0.95*float64(st.EthernetMbps) {
		return nil, fmt.Errorf("espsdr: the board's Ethernet link runs at %d Mbit/s and %s needs about %.0f Mbit/s (a %d Mbit/s link carries about %.1f MS/s): "+
			"connect it at 1 Gbit/s or choose a lower rate", st.EthernetMbps, formatRate(d.boardRate), need, st.EthernetMbps, S31MaxRateOnLink(float64(st.EthernetMbps))/1e6)
	}
	if s31Aliases(d.boardRate, d.m) && !d.warnedAlias {
		d.warnedAlias = true
		d.log.Warn(fmt.Sprintf("espsdr: at %s the ESP32-S31 takes every n-th sample with no filter, so signals its analog filter (13 MHz wide or more) passes beyond ±%g MHz alias into the band; "+
			"on a link that carries 16 MS/s GopherTrunk filters on the host instead", formatRate(d.boardRate), float64(d.boardRate)/2e6), "host", d.addr, "link_mbps", d.linkMbps)
	}
	switch st.Transport {
	case "usb":
		return nil, fmt.Errorf("espsdr: the board at %s is streaming over USB to another program; stop that stream first", d.addr)
	case "ethernet":
		d.log.Warn("espsdr: the board was already streaming over Ethernet (to another host, or to an earlier run); taking the stream over", "host", d.addr)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, fmt.Errorf("espsdr: open a UDP port for the stream: %w", err)
	}
	d.sizeBuffer(conn)
	sctx, cancel := context.WithCancel(ctx)
	s := &s31Session{
		d:      d,
		ctx:    sctx,
		cancel: cancel,
		conn:   conn,
		port:   conn.LocalAddr().(*net.UDPAddr).Port,
		board:  d.c.addr.Addr(),
		out:    make(chan []complex64, max(4, int(s31QueueSeconds/s31ChunkSeconds))),
		wake:   make(chan struct{}, 1),
		full:   make(chan *s31Batch, s31Batches),
		free:   make(chan *s31Batch, s31Batches),
		done:   make(chan struct{}),
	}
	for range s31Batches {
		s.free <- new(s31Batch)
	}
	s.params.Store(&s31Params{boardRate: d.boardRate, outRate: d.outRate, m: d.m, cycles: d.cycles})
	d.sess = s
	st, err = d.startLocked(s)
	if err != nil {
		d.sess = nil
		cancel()
		_ = conn.Close()
		// A start whose answer was lost may still have started the board.
		d.stopBoard()
		return nil, err
	}
	s.params.Store(&s31Params{epoch: st.Epoch, ours: true, boardRate: d.boardRate, outRate: d.outRate, m: d.m, cycles: d.cycles})
	s.lastPacket.Store(time.Now().UnixNano())
	d.streamErr.Store(nil)
	d.check.Store(nil)
	s.wg.Add(3)
	go s.read()
	go s.process()
	go s.supervise()
	go s.teardown()
	return s.out, nil
}

// startLocked asks the board to stream to s's port with every setting of
// ours. mu is held.
func (d *NetDevice) startLocked(s *s31Session) (S31Status, error) {
	fields := d.settingsLocked()
	fields["port"] = uint64(s.port)
	for attempt := 0; ; attempt++ {
		s.pending.Add(1)
		st, err := d.c.request(s.ctx, "start", fields)
		s.pending.Add(-1)
		switch {
		case err == nil:
			return st, nil
		case isS31Error(err, "Invalid UDP destination") && attempt < s31StartRetries:
			// The board did not know this host's hardware address yet;
			// its refusal sent an ARP request.
			select {
			case <-time.After(time.Duration(attempt+1) * 150 * time.Millisecond):
			case <-s.ctx.Done():
				return S31Status{}, s.ctx.Err()
			}
			continue
		case isS31Error(err, "Invalid UDP destination"):
			return S31Status{}, fmt.Errorf("%w (the board could not resolve this host's address; is it on a network the board reaches?)", err)
		case isS31Error(err, "Receiver is owned by the other transport"):
			return S31Status{}, fmt.Errorf("espsdr: the board at %s is streaming over USB to another program; stop that stream first", d.addr)
		}
		return S31Status{}, fmt.Errorf("espsdr: start the stream: %w", err)
	}
}

// stopBoard asks the board to stop streaming, best effort.
func (d *NetDevice) stopBoard() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := d.c.request(ctx, "stop", nil); err != nil {
		d.log.Debug("espsdr: stop the board's stream", "host", d.addr, "err", err)
	}
}

// sizeBuffer asks for a large receive buffer and warns when the system
// granted less than the stream needs.
func (d *NetDevice) sizeBuffer(conn *net.UDPConn) {
	_ = conn.SetReadBuffer(s31RecvBuffer)
	got := recvBufferBytes(conn)
	if got <= 0 {
		return
	}
	// The kernel charges each datagram more than its payload; count half
	// of what it reports as room for packets.
	pps := float64(d.boardRate) / ESR2PacketSamples
	held := float64(got) / 2 / ESR2PacketBytes / pps
	if held >= s31BufferSeconds {
		return
	}
	d.log.Warn("espsdr: the UDP receive buffer holds only a few milliseconds of the stream; a pause in GopherTrunk longer than that loses packets. "+
		"Raise the system's limit (Linux: sudo sysctl -w net.core.rmem_max=33554432)",
		"host", d.addr, "buffer_kib", got/1024, "holds_ms", math.Round(1000*held), "rate", formatRate(d.boardRate))
}

// teardown ends the session once its context ends: the socket closes,
// the goroutines finish, and the board is asked to stop.
func (s *s31Session) teardown() {
	<-s.ctx.Done()
	_ = s.conn.Close()
	s.wg.Wait()
	d := s.d
	d.mu.Lock()
	if d.sess == s {
		d.sess = nil
		d.stopBoard()
	}
	d.mu.Unlock()
	close(s.done)
}

// fail ends the stream with err.
func (s *s31Session) fail(err error) {
	if s.ctx.Err() != nil {
		return
	}
	s.d.streamErr.Store(&err)
	s.d.log.Warn("espsdr: stream ended", "host", s.d.addr, "err", err)
	s.cancel()
}

// read takes datagrams off the socket in batches.
func (s *s31Session) read() {
	defer s.wg.Done()
	defer close(s.full)
	var scratch s31Batch
	for s.ctx.Err() == nil {
		var b *s31Batch
		select {
		case b = <-s.free:
		default:
			// The processor is behind: read into a batch that is dropped.
			b = &scratch
		}
		b.count = 0
		_ = s.conn.SetReadDeadline(time.Now().Add(s31ReadSlice))
		for b.count < s31BatchPackets {
			n, from, err := s.conn.ReadFromUDPAddrPort(b.buf[b.count][:])
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					break
				}
				if s.ctx.Err() == nil {
					s.fail(fmt.Errorf("espsdr: read the stream: %w", err))
				}
				return
			}
			if from.Addr().Unmap() != s.board {
				continue
			}
			b.n[b.count] = n
			b.count++
		}
		switch {
		case b == &scratch:
			if b.count > 0 {
				s.d.stats.hostDropped.Add(uint64(b.count) * ESR2PacketSamples)
				sdr.NotifyIQDrop(s.d.info)
			}
		case b.count == 0:
			s.free <- b
		default:
			s.full <- b
		}
	}
}

// s31Proc is the processor's state.
type s31Proc struct {
	started   bool
	epoch     uint32
	next      uint64
	lastEndUS float64
	haveTime  bool

	dcRate       uint32
	dcA          float64
	dcI, dcQ     float64
	dcInit       bool
	m            int
	hbs          []*halfband   // a cascade when m is a power of two
	hbOut        [][]complex64 // each stage's output
	rs           *dsp.Resampler
	dec          []complex64
	pk           []complex64
	acc          []complex64
	check        *holdCheck
	invalidRun   int
	lastWarn     time.Time
	warnedChecks bool
}

// process turns batches into samples.
func (s *s31Session) process() {
	defer s.wg.Done()
	defer close(s.out)
	ps := &s31Proc{pk: make([]complex64, ESR2PacketSamples)}
	for b := range s.full {
		if s.ctx.Err() == nil {
			accepted := false
			for i := 0; i < b.count; i++ {
				if s.packet(ps, b.buf[i][:b.n[i]]) {
					accepted = true
				}
			}
			if accepted {
				s.lastPacket.Store(time.Now().UnixNano())
				s.received.Store(true)
			}
		}
		s.free <- b
	}
}

// packet handles one datagram and reports whether it was accepted.
func (s *s31Session) packet(ps *s31Proc, raw []byte) bool {
	d := s.d
	h, err := ParseESR2(raw)
	if err != nil {
		d.stats.invalid.Add(1)
		if ps.invalidRun++; ps.invalidRun == s31InvalidLimit {
			s.fail(fmt.Errorf("espsdr: the board at %s sends datagrams that are not ESR2 packets (%v): is it running the esp32s31-stream firmware?", d.addr, err))
		}
		return false
	}
	ps.invalidRun = 0
	p := s.params.Load()
	if h.Epoch != p.epoch {
		if s.pending.Load() > 0 {
			// A request of ours is changing the epoch: what the board
			// sends meanwhile belongs to neither setting.
			return false
		}
		if int32(h.Epoch-p.epoch) < 0 {
			d.stats.stale.Add(1)
			return false
		}
		// A new epoch nobody here asked for: the board recalibrated, or
		// another client changed it.
		s.poke()
		if h.Rate != p.boardRate {
			d.stats.stale.Add(1)
			return false
		}
		np := *p
		np.epoch, np.ours = h.Epoch, false
		if !s.params.CompareAndSwap(p, &np) {
			return false
		}
		p = &np
		d.stats.restarts.Add(1)
	}
	if h.Rate != p.boardRate {
		d.stats.stale.Add(1)
		return false
	}
	if !ps.started || ps.epoch != h.Epoch {
		s.beginEpoch(ps, p, h)
	}
	switch {
	case h.Position < ps.next:
		d.stats.duplicates.Add(1)
		return false
	case h.Position > ps.next:
		s.lose(h.Position - ps.next)
		if ps.check != nil {
			ps.check.gap()
		}
	}
	ps.next = h.Position + ESR2PacketSamples
	ps.lastEndUS = float64(h.TimeUS) + ESR2PacketSamples*1e6/float64(h.Rate)
	ps.haveTime = true
	s.convert(ps, p, h, raw[esr2HeaderBytes:])
	return true
}

// beginEpoch starts accounting for a new epoch. An epoch of ours (the
// start, a retune) loses nothing: the samples before its first packet
// were never wanted. One the board began on its own cost the time between
// the last packet and this one, which its clock tells.
func (s *s31Session) beginEpoch(ps *s31Proc, p *s31Params, h ESR2Header) {
	d := s.d
	if ps.started && !p.ours {
		lost := uint64(0)
		if ps.haveTime {
			if gap := float64(h.TimeUS) - ps.lastEndUS; gap > 0 {
				lost = uint64(math.Round(gap * float64(h.Rate) / 1e6))
			}
		}
		if lost > 0 {
			s.lose(lost)
		} else {
			d.stats.gaps.Add(1)
			sdr.NotifyIQDrop(d.info)
		}
		if now := time.Now(); now.Sub(ps.lastWarn) >= s31RestartWarnEvery {
			ps.lastWarn = now
			d.log.Warn("espsdr: the board restarted its stream on its own (a recalibration, or another client's request)",
				"host", d.addr, "epoch", h.Epoch, "lost_ms", math.Round(1000*float64(lost)/float64(h.Rate)))
		}
	}
	// The time counted above runs to this packet's first sample.
	ps.started, ps.epoch, ps.next = true, h.Epoch, h.Position
	// The DC calibration runs again with each epoch.
	ps.dcInit = false
	if ps.check != nil {
		ps.check.gap()
	}
}

// lose counts n board samples that never arrived.
func (s *s31Session) lose(n uint64) {
	s.d.stats.lost.Add(n)
	s.d.stats.gaps.Add(1)
	sdr.NotifyIQDrop(s.d.info)
}

// poke asks the supervisor to look at the board's settings.
func (s *s31Session) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// convert turns one packet's samples into the delivered stream: the
// residual DC removed, the remainder of the tuning mixed out, and at a
// decimation, filtered and decimated.
func (s *s31Session) convert(ps *s31Proc, p *s31Params, h ESR2Header, iq []byte) {
	d := s.d
	if ps.check == nil || ps.check.rate != p.boardRate {
		ps.check = newHoldCheck(p.boardRate)
	}
	if !ps.check.done() {
		ps.check.feed(iq)
		if ps.check.done() {
			r := ps.check.result
			d.check.Store(&r)
			switch r.Verdict {
			case StreamCheckOldFirmware:
				if !d.warnedOld.Swap(true) {
					d.log.Warn("espsdr: " + r.OldFirmwareWarning(d.addr))
				}
			default:
				d.log.Debug("espsdr: stream check", "host", d.addr, "verdict", r.Verdict.String(), "why", r.Why)
			}
		}
	}
	if ps.dcRate != p.boardRate {
		ps.dcRate, ps.dcA, ps.dcInit = p.boardRate, -math.Expm1(-2*math.Pi*s31DCCornerHz/float64(p.boardRate)), false
	}
	if !ps.dcInit {
		var si, sq int
		for j := 0; j < ESR2PacketSamples; j++ {
			si += int(int8(iq[2*j]))
			sq += int(int8(iq[2*j+1]))
		}
		ps.dcI, ps.dcQ, ps.dcInit = float64(si)/ESR2PacketSamples, float64(sq)/ESR2PacketSamples, true
	}
	a, mi, mq := ps.dcA, ps.dcI, ps.dcQ
	pk := ps.pk
	rail := 0
	for j := range pk {
		vi, vq := int8(iq[2*j]), int8(iq[2*j+1])
		if vi == 127 || vi == -128 || vq == 127 || vq == -128 {
			rail++
		}
		di := float64(vi) - mi
		dq := float64(vq) - mq
		mi += a * di
		mq += a * dq
		pk[j] = complex(float32(di/128), float32(dq/128))
	}
	ps.dcI, ps.dcQ = mi, mq
	if rail > 0 {
		d.stats.rail.Add(uint64(rail))
	}
	d.stats.raw.Add(ESR2PacketSamples)
	mixAt(pk, p.cycles, h.Position)
	out := pk
	switch {
	case p.m >= 2 && p.m&(p.m-1) == 0:
		// 40 to 20, 16 to 8, 4 or 2: half-band stages, each a quarter of
		// the general filter's cost (16 to 4 took half a core as one).
		if ps.hbs == nil || ps.m != p.m {
			ps.hbs, ps.rs, ps.m = nil, nil, p.m
			for k := p.m; k > 1; k /= 2 {
				ps.hbs = append(ps.hbs, newHalfband())
			}
			ps.hbOut = make([][]complex64, len(ps.hbs))
		}
		for i, f := range ps.hbs {
			ps.hbOut[i] = f.process(ps.hbOut[i][:0], out)
			out = ps.hbOut[i]
		}
	case p.m > 2:
		if ps.rs == nil || ps.m != p.m {
			ps.rs, ps.hbs, ps.m = dsp.NewResampler(1, p.m, s31FilterTaps(p.m), s31FilterBeta), nil, p.m
		}
		ps.dec = ps.rs.Process(ps.dec[:0], pk)
		out = ps.dec
	}
	s.emit(ps, p, out)
}

// The host's anti-alias filter, as sdr.input_sample_rate's: a Kaiser
// window β 8 (about 70 dB of stopband) over 16 taps per unit of
// decimation, at least 63.
const s31FilterBeta = 8.0

func s31FilterTaps(m int) int { return max(63, 16*m+1) }

// emit appends samples to the chunk being built and delivers it when full.
func (s *s31Session) emit(ps *s31Proc, p *s31Params, iq []complex64) {
	chunk := max(ESR2PacketSamples, int(s31ChunkSeconds*float64(p.outRate)))
	for len(iq) > 0 {
		if ps.acc == nil {
			ps.acc = make([]complex64, 0, chunk)
		}
		n := min(len(iq), chunk-len(ps.acc))
		ps.acc = append(ps.acc, iq[:n]...)
		iq = iq[n:]
		if len(ps.acc) < chunk {
			continue
		}
		select {
		case s.out <- ps.acc:
			s.d.stats.samples.Add(uint64(len(ps.acc)))
			ps.acc = nil
		default:
			s.d.stats.hostDropped.Add(uint64(len(ps.acc) * p.m))
			sdr.NotifyIQDrop(s.d.info)
			ps.acc = ps.acc[:0]
		}
	}
}

// supervise watches for a stalled stream and for settings another client
// changed.
func (s *s31Session) supervise() {
	defer s.wg.Done()
	t := time.NewTicker(250 * time.Millisecond)
	defer t.Stop()
	var restarts []time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
			s.d.restoreSettings(s)
		case <-t.C:
			last := time.Unix(0, s.lastPacket.Load())
			if time.Since(last) < s31Stall {
				continue
			}
			if err := s.d.recoverStall(s, last, &restarts); err != nil {
				s.fail(err)
				return
			}
		}
	}
}

// restoreSettings puts GopherTrunk's settings back when the board's
// differ: another client (the board's own web page, another host) changed
// them.
func (d *NetDevice) restoreSettings(s *s31Session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sess != s {
		return
	}
	st, err := d.c.request(s.ctx, "status", nil)
	if err != nil {
		return
	}
	changed := st.FrequencyHz != uint64(d.loMHz)*1_000_000 || st.Rate != d.boardRate ||
		(d.gainSet && d.gain >= 0 && (st.Gain != d.gain || st.AGC)) || (d.gainSet && d.gain < 0 && st.HasAGC && !st.AGC) ||
		(d.bwSet && st.BandwidthHz != d.bwHz) || (d.dcSet && st.DCCorrection != d.dcOn)
	if !changed {
		return
	}
	d.log.Warn("espsdr: another client changed the board's settings; putting GopherTrunk's back",
		"host", d.addr, "frequency_mhz", st.FrequencyHz/1_000_000, "rate", formatRate(st.Rate), "gain", st.Gain, "agc", st.AGC)
	if err := d.applyLocked(d.settingsLocked()); err != nil {
		d.log.Warn("espsdr: could not restore the board's settings", "host", d.addr, "err", err)
	}
}

// recoverStall handles a stream that brought nothing for s31Stall. It
// returns an error when the stream cannot go on.
func (d *NetDevice) recoverStall(s *s31Session, last time.Time, restarts *[]time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sess != s {
		return nil
	}
	st, err := d.c.request(s.ctx, "status", nil)
	if err != nil {
		if s.ctx.Err() != nil {
			return nil
		}
		if time.Since(last) >= s31Unreachable {
			return fmt.Errorf("espsdr: the board at %s stopped streaming and does not answer: %w", d.addr, err)
		}
		return nil
	}
	if st.Transport == "usb" {
		return fmt.Errorf("espsdr: the board at %s was taken over by a program streaming over USB", d.addr)
	}
	now := time.Now()
	kept := (*restarts)[:0]
	for _, t := range *restarts {
		if now.Sub(t) < s31RestartWindow {
			kept = append(kept, t)
		}
	}
	*restarts = kept
	if len(kept) >= s31RestartLimit {
		if !s.received.Load() && st.Transport == "ethernet" {
			return fmt.Errorf("espsdr: the board at %s says it streams to this host, but no packet reached UDP port %d: a firewall may be dropping them (allow UDP from %s)",
				d.addr, s.port, d.addr)
		}
		return fmt.Errorf("espsdr: the stream from %s stopped %d times in %s; giving up", d.addr, len(kept), s31RestartWindow)
	}
	*restarts = append(*restarts, now)
	why := "the board stopped streaming (restarted, or another client stopped it)"
	if st.Transport == "ethernet" {
		why = "the board streams, but not to this host (another host took the stream, or packets are lost on the way)"
	}
	d.log.Warn("espsdr: no packets for "+s31Stall.String()+": "+why+"; starting the stream again", "host", d.addr, "transport", st.Transport)
	if s.received.Load() {
		p := s.params.Load()
		s.lose(uint64(time.Since(last).Seconds() * float64(p.boardRate)))
	}
	nst, err := d.startLocked(s)
	if err != nil {
		if s.ctx.Err() != nil {
			return nil
		}
		return err
	}
	d.stats.restarts.Add(1)
	d.publishLocked(&nst)
	s.lastPacket.Store(time.Now().UnixNano())
	return nil
}
