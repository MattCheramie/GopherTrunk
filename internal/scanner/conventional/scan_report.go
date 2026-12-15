package conventional

import (
	"math"
	"slices"
)

// What the scanner says when nothing happens (#1329).
//
// A scan list that opens nothing used to log nothing at all: not that it
// was scanning, not what the empty channels read against their squelch, and
// not that every channel was locked out (Run then idles for good). The
// #1329 reporter's 2 Dec run on the noise-squelch build opened no call in a
// minute, which is the fix working, and the log could not show that the
// scanner had run, nor where the noise sat against squelch_dbfs at their
// gain. These three lines answer that from a quiet run, with no traffic
// needed:
//
//   - "conv: scanning" when Run starts: the SDR, the channel count, the
//     locked-out channels (persisted lockouts are applied before the first
//     pick, so a channel locked out weeks ago is silently skipped otherwise).
//   - "conv: first scan pass" once every unlocked channel has had a window:
//     the quietest and loudest level the channels read against squelch_dbfs.
//     With nothing transmitting those levels ARE the noise floor at this
//     gain, which is what squelch_dbfs must sit above to screen anything.
//   - a WARN when every channel is locked out, once each time it happens.

// lapReading is one channel's first scan window.
type lapReading struct {
	ch       Channel
	levelDb  float64 // the window's highest chunk level, dBFS
	quieting float64 // the noise squelch's reading, dB; NaN without one
	opened   bool
}

// lapMaxNamed caps how many above-squelch channels the pass line names.
const lapMaxNamed = 5

// logScanStart is Run's first line. Scan goroutine only.
func (s *Scanner) logScanStart() {
	s.mu.Lock()
	n := len(s.channels)
	var locked []uint32
	for i, ch := range s.channels {
		if s.lockedOut[i] {
			locked = append(locked, ch.FrequencyHz)
		}
	}
	s.mu.Unlock()
	args := []any{"serial", s.opts.DeviceSerial, "channels", n,
		"scan_window_ms", s.opts.MinDwellPerChannel.Milliseconds()}
	if len(locked) > 0 {
		args = append(args, "locked_out", len(locked), "locked_out_hz", locked)
	}
	s.log.Info("conv: scanning", args...)
}

// noteAllLockedOut is called each time Run finds nothing to pick. It warns
// once on entering the state where the list has channels and every one is
// locked out, and re-arms when a pick succeeds again. Scan goroutine only.
func (s *Scanner) noteAllLockedOut() {
	s.mu.Lock()
	n, locked := len(s.channels), len(s.lockedOut)
	s.mu.Unlock()
	if n == 0 || locked < n || s.allLockedWarned {
		return
	}
	s.allLockedWarned = true
	s.log.Warn("conv: every channel on the scan list is locked out; nothing is being scanned. Unlock a channel on the Scanner page (lockouts are kept across restarts when storage is on)",
		"serial", s.opts.DeviceSerial, "channels", n)
}

// noteLapWindow records channel idx's scan window toward the first-pass
// report, and logs the report once every unlocked channel has one.
// levelDb is -Inf when the window measured nothing (no stream); such a
// window does not count. AM channels squelch on carrier-to-noise, not
// dBFS, so they are left out of the dBFS figures. Scan goroutine only.
func (s *Scanner) noteLapWindow(idx int, ch Channel, levelDb float64, nsq *fmNoiseMeter, opened bool) {
	if s.lapDone || math.IsInf(levelDb, -1) || math.IsNaN(levelDb) || s.amMeterFor(idx) != nil {
		return
	}
	if s.lap == nil {
		s.lap = make(map[uint32]lapReading)
	}
	r := lapReading{ch: ch, levelDb: levelDb, quieting: math.NaN(), opened: opened}
	if nsq != nil {
		if q, ok := nsq.quietingDb(); ok {
			r.quieting = q
		}
	}
	if _, seen := s.lap[ch.FrequencyHz]; !seen {
		s.lap[ch.FrequencyHz] = r
	}
	// Every unlocked dBFS channel must have had its window.
	s.mu.Lock()
	for i, c := range s.channels {
		if s.lockedOut[i] || (i < len(s.amMeters) && s.amMeters[i] != nil) {
			continue
		}
		if _, ok := s.lap[c.FrequencyHz]; !ok {
			s.mu.Unlock()
			return
		}
	}
	s.mu.Unlock()
	s.lapDone = true
	s.logLap()
}

// logLap writes the first-pass report from s.lap.
func (s *Scanner) logLap() {
	if len(s.lap) == 0 {
		return
	}
	var lo, hi lapReading
	var above []uint32
	opened, first := 0, true
	for f, r := range s.lap {
		if first || r.levelDb < lo.levelDb {
			lo = r
		}
		if first || r.levelDb > hi.levelDb {
			hi = r
		}
		first = false
		if r.opened {
			opened++
		}
		if r.levelDb >= r.ch.SquelchDbFS {
			above = append(above, f)
		}
	}
	slices.Sort(above)
	args := []any{"serial", s.opts.DeviceSerial, "channels", len(s.lap),
		"opened", opened,
		"quietest_hz", lo.ch.FrequencyHz, "quietest_level_dbfs", roundTenth(lo.levelDb),
		"loudest_hz", hi.ch.FrequencyHz, "loudest_level_dbfs", roundTenth(hi.levelDb),
		"loudest_squelch_dbfs", hi.ch.SquelchDbFS,
		"above_squelch", len(above)}
	if !math.IsNaN(hi.quieting) {
		args = append(args, "loudest_quieting_db", roundTenth(hi.quieting))
	}
	if len(above) > 0 {
		if len(above) > lapMaxNamed {
			above = above[:lapMaxNamed]
		}
		args = append(args, "above_squelch_hz", above)
	}
	msg := "conv: first scan pass: each channel's level against its squelch_dbfs. With nothing transmitting these levels are the noise floor at this gain; a channel above squelch_dbfs is screened only by its noise squelch (FM) or call gate (digital). quieting_db in GET /api/v1/scanner shows each channel's reading"
	s.log.Info(msg, args...)
}
