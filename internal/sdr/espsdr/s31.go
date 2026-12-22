package espsdr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// NetDevice is an ESP32-S31 running the esp32s31-stream firmware, reached
// over Ethernet: JSON control over HTTP and continuous 8-bit IQ in ESR2
// packets over UDP, at 4, 8, 16, 20 or 40 MS/s. It implements sdr.Device,
// sdr.WideTuner, sdr.WideFreqRanger, sdr.FreqRanger and sdr.StreamEnder.
//
// The firmware tunes in whole MHz from 2150 to 2800 MHz; the driver mixes
// the rest on the host, with the crystal's ppm applied (the sample clock
// comes from the same crystal). A 40 MS/s stream is filtered and decimated
// on the host, to 20 MS/s unless the rate asked for is lower: GopherTrunk's
// consumers run at 20 MS/s at most. Not tested on hardware yet.
type NetDevice struct {
	spec Spec
	log  *slog.Logger
	info sdr.Info
	c    *s31Client
	addr string // for messages: the board's address

	mu     sync.Mutex
	closed bool

	gainMax int
	hasAGC  bool

	boardRate uint32 // what the board streams at
	outRate   uint32 // what StreamIQ delivers
	m         int    // boardRate / outRate
	linkMbps  int    // the board's Ethernet link at the last status (0: unknown)
	centerHz  uint64
	loMHz     int
	cycles    float64 // residual mix, cycles per board sample
	ppm       float64
	gain      int // -1: the PHY's AGC
	gainSet   bool
	bwHz      uint32
	bwSet     bool
	dcOn      bool // the analog DC calibration, when dcSet
	dcSet     bool

	sess      *s31Session
	streamErr atomic.Pointer[error]
	stats     s31Counters
	check     atomic.Pointer[StreamCheckResult]
	warnedOld atomic.Bool
	// warnedAlias: the aliasing of an unfiltered 4 or 8 MS/s was logged.
	warnedAlias bool
}

// s31Counters is what streams delivered and lost, since open.
type s31Counters struct {
	samples, lost, gaps, hostDropped, stale, duplicates, invalid, restarts atomic.Uint64
	raw, rail                                                              atomic.Uint64
}

// S31StreamStats counts what an ESP32-S31's streams delivered and lost
// since the board was opened.
type S31StreamStats struct {
	// Samples is how many samples were delivered, at the delivered rate.
	Samples uint64
	// LostSamples is how many board samples never arrived: a position
	// jump within an epoch (dropped on the board or on the network), or the
	// time a restart the board made on its own cost.
	LostSamples uint64
	// Gaps is how many times samples went missing.
	Gaps uint64
	// HostDropped is how many samples the driver dropped because nothing
	// was reading them (packets it could not keep up with, chunks the
	// consumer did not take).
	HostDropped uint64
	// Stale is how many packets of an earlier epoch were dropped,
	// Duplicates how many repeated a position already delivered, and
	// Invalid how many were not ESR2 packets.
	Stale, Duplicates, Invalid uint64
	// Restarts is how many times the board started a new epoch on its own
	// (a recalibration, another client's request) or the driver had to
	// start the stream again.
	Restarts uint64
	// BoardSamples is how many samples arrived from the board, and
	// RailSamples how many of them had I or Q at the converter's limit.
	BoardSamples, RailSamples uint64
}

// OpenNet opens the board at spec.Host. It reads the board's status and
// changes nothing until a stream starts.
func OpenNet(spec Spec, log *slog.Logger) (*NetDevice, error) {
	if log == nil {
		log = slog.Default()
	}
	c, err := dialS31(context.Background(), spec.Host)
	if err != nil {
		return nil, err
	}
	st, err := c.request(context.Background(), "status", nil)
	if err != nil {
		c.close()
		return nil, err
	}
	d := &NetDevice{
		spec:    spec,
		log:     log,
		c:       c,
		addr:    c.addr.Addr().String(),
		gainMax: st.GainMax,
		hasAGC:  st.HasAGC,
		ppm:     spec.PPM,
		gain:    st.Gain,
	}
	d.info = sdr.Info{Driver: DriverName, Serial: serialFor(spec), Product: "ESP32-S31 (Ethernet)"}
	if st.Product != "ESP-SDR RX" {
		log.Warn("espsdr: the board names itself unexpectedly; carrying on", "host", d.addr, "product", st.Product)
	}
	if spec.BandwidthMHz != 0 {
		bw := uint32(spec.BandwidthMHz) * 1_000_000
		if bw < s31MinBandwidthHz || bw > s31MaxBandwidthHz {
			c.close()
			return nil, fmt.Errorf("espsdr: bandwidth %d MHz: the ESP32-S31 takes 13 to 54 MHz (or 0 to follow the rate)", spec.BandwidthMHz)
		}
		d.bwHz, d.bwSet = bw, true
	}
	if spec.DCCorrection != nil {
		d.dcOn, d.dcSet = *spec.DCCorrection, true
	}
	if len(spec.GPIO) > 0 {
		c.close()
		return nil, errors.New("espsdr: the ESP32-S31's streaming firmware has no GPIO outputs (only the burst firmware does): leave gpio unset")
	}
	// The rate the board is at, unless the spec pins one. A board found
	// at 40 MS/s is filtered down to 20 on the host; one at 4 or 8 MS/s
	// streams 16 MS/s, filtered down to its rate, when the link carries
	// it (the firmware's own 4 and 8 MS/s alias).
	d.linkMbps = st.EthernetMbps
	board := st.Rate
	if !slices.Contains(S31Rates, board) {
		board = 16_000_000
	}
	switch {
	case spec.BoardRate != 0:
		if !slices.Contains(S31Rates, spec.BoardRate) {
			c.close()
			return nil, fmt.Errorf("espsdr: board rate %d: the ESP32-S31 streams at %s", spec.BoardRate, formatRates(S31Rates))
		}
		d.boardRate, d.outRate = spec.BoardRate, min(spec.BoardRate, s31MaxOutRate)
		d.m = int(d.boardRate / d.outRate)
	case board > s31MaxOutRate:
		d.boardRate, d.outRate, d.m = board, s31MaxOutRate, int(board/s31MaxOutRate)
	default:
		d.outRate = board
		d.boardRate, d.m, _ = s31RatePlan(board, 0, d.linkMbps)
	}
	// The board's frequency is a whole MHz; with the crystal's error the
	// samples center on that times (1 + ppm).
	d.loMHz = int(min(max(st.FrequencyHz/1_000_000, S31LoMHz), S31HiMHz))
	d.centerHz = uint64(math.Round(float64(d.loMHz) * 1e6 * (1 + d.ppm*1e-6)))
	if st.Transport == "usb" {
		log.Warn("espsdr: the board is streaming over USB to another program; GopherTrunk cannot take the stream until that stops", "host", d.addr)
	}
	return d, nil
}

// s31MaxOutRate is the fastest StreamIQ delivers: GopherTrunk's limit.
const s31MaxOutRate = 20_000_000

// s31MinOutRate is the slowest: below it the residual the host mixes (up
// to half a MHz) leaves the band.
const s31MinOutRate = 1_250_000

// Address is the board's IPv4 address and HTTP port.
func (d *NetDevice) Address() string { return d.c.addr.String() }

// Status asks the board for its status.
func (d *NetDevice) Status(ctx context.Context) (S31Status, error) {
	return d.c.request(ctx, "status", nil)
}

// Info implements sdr.Device.
func (d *NetDevice) Info() sdr.Info { return d.info }

// BoardRate is the rate the board streams at; the delivered rate is lower
// by Decimation.
func (d *NetDevice) BoardRate() uint32 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.boardRate
}

// Decimation is how much the host decimates the board's stream.
func (d *NetDevice) Decimation() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.m
}

// BurstSamples is 0: the board streams continuously. It lets the one-shot
// tools ask an ESP-SDR device whether it delivers bursts.
func (d *NetDevice) BurstSamples() int { return 0 }

// ActualSampleRate is the rate StreamIQ delivers.
func (d *NetDevice) ActualSampleRate() (uint32, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.outRate, nil
}

// FreqRange implements sdr.FreqRanger.
func (d *NetDevice) FreqRange() (minHz, maxHz uint32) {
	lo, hi := d.FreqRangeHz()
	return uint32(lo), uint32(hi)
}

// FreqRangeHz implements sdr.WideFreqRanger: the firmware's whole-MHz
// range, plus what the host mix reaches beyond its ends.
func (d *NetDevice) FreqRangeHz() (minHz, maxHz uint64) {
	d.mu.Lock()
	reach := uint64(0.45 * float64(d.outRate))
	d.mu.Unlock()
	return S31LoMHz*1_000_000 - reach, S31HiMHz*1_000_000 + reach
}

// s31Tuning splits hz into the whole MHz the board tunes to and the
// residual the host mixes, in cycles per board sample, with the crystal's
// error applied to both. The residual must stay within the delivered band.
func s31Tuning(hz uint64, board, out uint32, ppm float64) (mhz int, cycles float64, err error) {
	scale := 1 + ppm*1e-6
	mhz = int(math.Round(float64(hz) / (1e6 * scale)))
	mhz = max(S31LoMHz, min(S31HiMHz, mhz))
	resid := float64(hz) - float64(mhz)*1e6*scale
	if math.Abs(resid) > 0.45*float64(out) {
		return 0, 0, fmt.Errorf("espsdr: %.6f MHz is outside what the ESP32-S31 reaches at %s (the firmware tunes %d–%d MHz)",
			float64(hz)/1e6, formatRate(out), S31LoMHz, S31HiMHz)
	}
	return mhz, resid / (float64(board) * scale), nil
}

// SetCenterFreq implements sdr.Device.
func (d *NetDevice) SetCenterFreq(hz uint32) error { return d.SetCenterFreqHz(uint64(hz)) }

// SetCenterFreqHz implements sdr.WideTuner. While a stream runs a change
// of whole MHz retunes the board, which starts a new epoch: the samples in
// between are discarded, not counted as lost.
func (d *NetDevice) SetCenterFreqHz(hz uint64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errClosed
	}
	return d.tuneLocked(hz, d.ppm)
}

func (d *NetDevice) tuneLocked(hz uint64, ppm float64) error {
	mhz, cycles, err := s31Tuning(hz, d.boardRate, d.outRate, ppm)
	if err != nil {
		return err
	}
	if mhz != d.loMHz {
		if err := d.applyLocked(map[string]uint64{"frequency": uint64(mhz) * 1_000_000}); err != nil {
			return fmt.Errorf("espsdr: tune %d MHz: %w", mhz, err)
		}
	}
	d.centerHz, d.loMHz, d.cycles, d.ppm = hz, mhz, cycles, ppm
	d.publishLocked(nil)
	return nil
}

// SetPPM implements sdr.Device.
func (d *NetDevice) SetPPM(ppm int) error { return d.SetPPMFloat(float64(ppm)) }

// SetPPMFloat sets the crystal's error, a fraction allowed, and retunes.
func (d *NetDevice) SetPPMFloat(ppm float64) error {
	if math.IsNaN(ppm) || math.Abs(ppm) > 200 {
		return fmt.Errorf("espsdr: ppm %g is out of range (±200)", ppm)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errClosed
	}
	return d.tuneLocked(d.centerHz, ppm)
}

// SetSampleRate implements sdr.Device: one of the board's rates (4, 8, 16,
// 20 or 40 MS/s), delivered as it comes, or with a board rate pinned in
// the spec any whole fraction of it, filtered and decimated on the host.
// 40 MS/s without a pinned board rate is delivered as it comes too; the
// daemon never asks for it.
func (d *NetDevice) SetSampleRate(hz uint32) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errClosed
	}
	if hz == d.outRate {
		// The rate it delivers already: a board found at 40 MS/s keeps
		// being filtered down to 20.
		return nil
	}
	board, m, err := s31RatePlan(hz, d.spec.BoardRate, d.linkMbps)
	if err != nil {
		return err
	}
	if _, _, err := s31Tuning(d.centerHz, board, hz, d.ppm); err != nil {
		return fmt.Errorf("espsdr: at %s: %w", formatRate(hz), err)
	}
	if board != d.boardRate {
		if err := d.applyLocked(map[string]uint64{"rate": uint64(board)}); err != nil {
			return fmt.Errorf("espsdr: set the board to %s: %w", formatRate(board), err)
		}
	}
	d.boardRate, d.outRate, d.m = board, hz, m
	_, d.cycles, _ = s31Tuning(d.centerHz, board, hz, d.ppm)
	d.publishLocked(nil)
	return nil
}

// s31FilteredBoardRates are the board rates a lower delivered rate is
// filtered down from on the host, in order of preference. Their analog
// filter (at least the rate wide) keeps the band free of aliases, and 40
// MS/s is left out: it needs 687 Mbit/s and most of a CPU core.
var s31FilteredBoardRates = []uint32{16_000_000, 20_000_000}

// s31RatePlan picks the board rate and the host decimation for a
// delivered rate, on a link of linkMbps (0: unknown). Without a pinned
// board rate, 16 and 20 MS/s stream as they are, and a lower rate is
// filtered on the host from the first of s31FilteredBoardRates it is a
// whole fraction of and the link carries: the firmware's own 4 and 8 MS/s
// take every n-th sample with no filter, so whatever the analog filter (at
// least 13 MHz wide) passes beyond half the rate aliases in. 4 and 8 MS/s
// stream as they are only when the link carries nothing faster.
func s31RatePlan(out, pinned uint32, linkMbps int) (board uint32, m int, err error) {
	if pinned != 0 {
		if out == 0 || out > pinned || pinned%out != 0 || out > s31MaxOutRate {
			return 0, 0, fmt.Errorf("espsdr: %s is not a whole fraction of the board rate %s up to %s", formatRate(out), formatRate(pinned), formatRate(s31MaxOutRate))
		}
		if out < s31MinOutRate {
			return 0, 0, fmt.Errorf("espsdr: %s is below %s, the lowest rate the ESP32-S31's tuning reaches every frequency at", formatRate(out), formatRate(s31MinOutRate))
		}
		return pinned, int(pinned / out), nil
	}
	if out > s31MaxOutRate {
		return 0, 0, fmt.Errorf("espsdr: %s is more than GopherTrunk takes (%s); a board at 40 MS/s (board_rate in sdr.esp_sdr) is filtered down to 20 MS/s on the host",
			formatRate(out), formatRate(s31MaxOutRate))
	}
	if out == 16_000_000 || out == 20_000_000 {
		return out, 1, nil
	}
	slowLink := false
	if out >= s31MinOutRate {
		for _, b := range s31FilteredBoardRates {
			if b%out != 0 {
				continue
			}
			if !s31LinkCarries(b, linkMbps) {
				slowLink = true
				continue
			}
			return b, int(b / out), nil
		}
	}
	if slices.Contains(S31Rates, out) {
		return out, 1, nil
	}
	if slowLink {
		return 0, 0, fmt.Errorf("espsdr: %s is filtered on the host from %s, which the board's %d Mbit/s link does not carry (about %.1f MS/s): the board streams 4 or 8 MS/s itself on that link",
			formatRate(out), formatRate(s31FilteredBoardRates[0]), linkMbps, S31MaxRateOnLink(float64(linkMbps))/1e6)
	}
	return 0, 0, fmt.Errorf("espsdr: the ESP32-S31 streams at %s (%s asked); a lower rate is a whole fraction of 16 or 20 MS/s down to %s, filtered on the host",
		formatRates(S31Rates[:4]), formatRate(out), formatRate(s31MinOutRate))
}

// s31LinkCarries reports whether a link of mbps Mbit/s (0: unknown) carries
// the board's stream at rate.
func s31LinkCarries(rate uint32, mbps int) bool {
	return mbps <= 0 || S31LinkMbps(rate) <= 0.95*float64(mbps)
}

// s31Aliases reports whether a board rate and decimation deliver the
// firmware's unfiltered 4 or 8 MS/s.
func s31Aliases(board uint32, m int) bool {
	return m == 1 && board < s31FilteredBoardRates[0]
}

// SetGain implements sdr.Device. -1 hands the gain to the PHY's AGC. Any
// other value selects a manual gain index of value/10 (400 is index 40):
// an entry in the chip's gain table, not decibels.
func (d *NetDevice) SetGain(tenthDB int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return errClosed
	}
	idx := -1
	fields := map[string]uint64{"agc": 1}
	if tenthDB >= 0 {
		idx = int(math.Round(float64(tenthDB) / 10))
		if idx > d.gainMax {
			return fmt.Errorf("espsdr: gain index %d (%d): the ESP32-S31 takes indices 0 to %d (write them ×10: 0 to %d)", idx, tenthDB, d.gainMax, d.gainMax*10)
		}
		fields = map[string]uint64{"agc": 0, "gain": uint64(idx)}
	} else if !d.hasAGC {
		return errors.New("espsdr: this streaming firmware has no AGC setting; give a manual gain index")
	}
	if !d.hasAGC {
		delete(fields, "agc")
	}
	if err := d.applyLocked(fields); err != nil {
		return fmt.Errorf("espsdr: set gain: %w", err)
	}
	d.gain, d.gainSet = idx, true
	return nil
}

// SetBiasTee implements sdr.Device. The board has no bias tee.
func (d *NetDevice) SetBiasTee(enable bool) error {
	if enable {
		return errors.New("espsdr: the board has no bias tee")
	}
	return nil
}

// StreamErr implements sdr.StreamEnder: why the last stream ended on its
// own.
func (d *NetDevice) StreamErr() error {
	if p := d.streamErr.Load(); p != nil {
		return *p
	}
	return nil
}

// StreamStats reports what the streams delivered and lost since open.
func (d *NetDevice) StreamStats() S31StreamStats {
	s := &d.stats
	return S31StreamStats{
		Samples:      s.samples.Load(),
		LostSamples:  s.lost.Load(),
		Gaps:         s.gaps.Load(),
		HostDropped:  s.hostDropped.Load(),
		Stale:        s.stale.Load(),
		Duplicates:   s.duplicates.Load(),
		Invalid:      s.invalid.Load(),
		Restarts:     s.restarts.Load(),
		BoardSamples: s.raw.Load(),
		RailSamples:  s.rail.Load(),
	}
}

// StreamCheck is the verdict of the check on the last stream's first
// second (see StreamCheckResult); Pending until a stream has run that
// long.
func (d *NetDevice) StreamCheck() StreamCheckResult {
	if p := d.check.Load(); p != nil {
		return *p
	}
	return StreamCheckResult{}
}

// settingsLocked is every setting a start request carries, so the board
// streams with ours whatever another client set meanwhile.
func (d *NetDevice) settingsLocked() map[string]uint64 {
	f := map[string]uint64{
		"frequency": uint64(d.loMHz) * 1_000_000,
		"rate":      uint64(d.boardRate),
	}
	if d.gainSet {
		if d.gain < 0 {
			f["agc"] = 1
		} else {
			f["gain"] = uint64(d.gain)
			if d.hasAGC {
				f["agc"] = 0
			}
		}
	}
	if d.bwSet {
		f["bandwidth"] = uint64(d.bwHz)
	}
	if d.dcSet {
		f["dc_correction"] = boolField(d.dcOn)
	}
	return f
}

func boolField(on bool) uint64 {
	if on {
		return 1
	}
	return 0
}

// applyLocked sends a configure request while a stream runs; without one
// the setting waits for the start request. mu is held.
func (d *NetDevice) applyLocked(fields map[string]uint64) error {
	s := d.sess
	if s == nil {
		return nil
	}
	s.pending.Add(1)
	defer s.pending.Add(-1)
	st, err := d.c.request(s.ctx, "configure", fields)
	if err != nil {
		return err
	}
	d.publishLocked(&st)
	return nil
}

// publishLocked hands the stream the settings now in force; st, when
// set, is the board's answer to the request that began a new epoch.
func (d *NetDevice) publishLocked(st *S31Status) {
	s := d.sess
	if s == nil {
		return
	}
	p := *s.params.Load()
	p.boardRate, p.outRate, p.m, p.cycles = d.boardRate, d.outRate, d.m, d.cycles
	if st != nil {
		p.epoch, p.ours = st.Epoch, true
	}
	s.params.Store(&p)
}

// Close implements sdr.Device: it stops a running stream and asks the
// board to stop streaming.
func (d *NetDevice) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	s := d.sess
	d.mu.Unlock()
	if s != nil {
		s.cancel()
		<-s.done
	}
	d.c.close()
	return nil
}

var errClosed = errors.New("espsdr: device closed")

// s31Serial is the pool serial of a board on the network: "espsdr:" and
// its address, every character but letters, digits, '.', '-' and '_'
// turned into '-'.
func s31Serial(host string) string {
	h, port, ok := S31Address(host)
	if !ok {
		h, port = strings.TrimSpace(host), 80
	}
	if port != 80 {
		h = fmt.Sprintf("%s:%d", h, port)
	}
	b := []byte(h)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
		default:
			b[i] = '-'
		}
	}
	return "espsdr:" + string(b)
}
