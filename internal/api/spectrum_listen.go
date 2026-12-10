package api

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/listen"
)

// maxListenSessions caps the listen streams open at once across the daemon.
// Each one runs a demodulator on an SDR's full-rate IQ, so the cap bounds
// what a row of open browser tabs can cost the decoders.
const maxListenSessions = 4

// ListenRequest is what one listen session demodulates.
type ListenRequest struct {
	// FreqHz is the frequency to listen to. It has to lie inside the span
	// the device is receiving: a listen session never retunes an SDR.
	FreqHz uint32
	// Mode is the demodulator.
	Mode listen.Mode
	// DeemphasisUs is broadcast FM's de-emphasis time constant in
	// microseconds, 50 or 75; 0 leaves the default (50). Other modes ignore
	// it.
	DeemphasisUs int
}

// ListenRefusedError is what a SpectrumListenProvider returns when the
// device exists but cannot serve the request as asked, e.g. broadcast FM on
// a stream too narrow to hold a broadcast channel. The handler answers 400
// with Reason, which is written for the person at the console.
type ListenRefusedError struct{ Reason string }

func (e *ListenRefusedError) Error() string { return e.Reason }

// SpectrumListenProvider is optionally implemented by a SpectrumProvider
// that can demodulate audio out of a device's IQ. Without it the listen
// route answers 503.
type SpectrumListenProvider interface {
	// OpenListen starts a listen session on the named device and returns
	// 16-bit mono PCM in blocks, the rate of that PCM, and a cleanup func
	// the caller MUST invoke when it stops reading. Each block is the
	// receiver's to keep. The channel closes when ctx is cancelled or the
	// device's stream ends. A provider drops audio rather than block when
	// the reader falls behind.
	//
	// Errors: ErrUnknownDevice (wrapped) for a serial this daemon does not
	// have, *ListenRefusedError for a request the device cannot serve.
	OpenListen(ctx context.Context, serial string, req ListenRequest) (pcm <-chan []int16, sampleRateHz uint32, cleanup func(), err error)
}

// handleSpectrumListen answers
//
//	GET /api/v1/spectrum/listen?device=<serial>&freq_hz=<hz>&mode=nfm|wfm|am|usb|lsb&deemph_us=50|75
//
// with an open-ended WAV body (16-bit mono PCM at the rate in its header:
// 16000, or 32000 for wfm) of that frequency demodulated out of the IQ the
// device is already receiving. It is the "listen" half of the web Spectrum
// panel: a quick check of what a signal on the waterfall is.
//
// The frequency has to be inside the device's current span; the SDR is
// never retuned, so a decoder using it is not disturbed. Every check runs
// before the first byte, so a request that cannot be served is an HTTP
// status with a reason and not a stream that opens and says nothing:
//
//	400  missing or malformed device / freq_hz / mode / deemph_us, an SDR
//	     group (open one of its members), a frequency outside the span, or
//	     a mode the device's sample rate cannot carry
//	404  a serial this daemon does not have
//	429  maxListenSessions streams are already open
//	503  no spectrum provider, or one that cannot listen
//
// The body is live and has no length; a Range header is ignored. Like the
// live audio stream, the handler clears the server's write deadline for its
// own response and ends on the client leaving or the server stopping.
func (s *Server) handleSpectrumListen(w http.ResponseWriter, r *http.Request) {
	if s.spectrum == nil {
		s.writeError(w, http.StatusServiceUnavailable, "spectrum subsystem not enabled")
		return
	}
	lp, ok := s.spectrum.(SpectrumListenProvider)
	if !ok {
		s.writeError(w, http.StatusServiceUnavailable, "listening is not available on this daemon")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	q := r.URL.Query()
	serial := q.Get("device")
	if serial == "" {
		s.writeError(w, http.StatusBadRequest, "device query parameter is required")
		return
	}
	freq, err := strconv.ParseUint(strings.TrimSpace(q.Get("freq_hz")), 10, 32)
	if err != nil || freq == 0 {
		s.writeError(w, http.StatusBadRequest, "freq_hz query parameter is required: the frequency to listen to, a whole number of hertz")
		return
	}
	mode, err := listen.ParseMode(q.Get("mode"))
	if err != nil {
		s.writeError(w, http.StatusBadRequest, "mode query parameter is required: nfm, wfm, am, usb or lsb")
		return
	}
	req := ListenRequest{FreqHz: uint32(freq), Mode: mode}
	switch v := strings.TrimSpace(q.Get("deemph_us")); v {
	case "":
	case "50":
		req.DeemphasisUs = 50
	case "75":
		req.DeemphasisUs = 75
	default:
		s.writeError(w, http.StatusBadRequest, "deemph_us must be 50 or 75")
		return
	}

	for _, g := range s.spectrumGroups() {
		if g.Serial == serial {
			s.writeError(w, http.StatusBadRequest, serial+" is an SDR group: listening needs one SDR's stream, so open one of its members ("+
				strings.Join(g.Members, ", ")+")")
			return
		}
	}
	if s.rejectUnknownDevice(w, serial) {
		return
	}
	for _, d := range s.spectrum.Devices() {
		if d.Serial != serial {
			continue
		}
		if reason := listenSpanProblem(d, req.FreqHz); reason != "" {
			s.writeError(w, http.StatusBadRequest, reason)
			return
		}
	}

	if r.Method == http.MethodHead {
		// Headers only: a session opened for a HEAD would have nobody to
		// read it.
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.WriteHeader(http.StatusOK)
		return
	}

	if !s.acquireListenSession() {
		s.writeError(w, http.StatusTooManyRequests,
			fmt.Sprintf("%d listen streams are already open, which is the limit; stop one first", maxListenSessions))
		return
	}
	defer s.listenSessions.Add(-1)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	pcm, rate, cleanup, err := lp.OpenListen(ctx, serial, req)
	if err != nil {
		var refused *ListenRefusedError
		switch {
		case errors.Is(err, ErrUnknownDevice):
			s.writeError(w, http.StatusNotFound, "unknown SDR serial "+serial)
		case errors.As(err, &refused):
			s.writeError(w, http.StatusBadRequest, refused.Reason)
		default:
			s.log.Debug("api: spectrum OpenListen failed", "serial", serial, "err", err)
			s.writeError(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	defer cleanup()

	// Long-lived response from here on: clear the write deadline so the
	// connection is not torn down mid-listen.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(streamingWAVHeader(rate)); err != nil {
		return
	}
	flusher.Flush()

	var buf []byte
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closing():
			// See handleSSE: Shutdown waits on this request without
			// cancelling it, so the server's stop signal is what ends it.
			return
		case block, ok := <-pcm:
			if !ok {
				return
			}
			if len(block) == 0 {
				continue
			}
			buf = buf[:0]
			for _, v := range block {
				buf = binary.LittleEndian.AppendUint16(buf, uint16(v))
			}
			if _, err := w.Write(buf); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// acquireListenSession takes one of the maxListenSessions slots, or reports
// false when they are all taken. The holder gives it back with
// listenSessions.Add(-1).
func (s *Server) acquireListenSession() bool {
	for {
		n := s.listenSessions.Load()
		if n >= maxListenSessions {
			return false
		}
		if s.listenSessions.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// listenSpanProblem says why freqHz cannot be listened to on device d as it
// is tuned now, or returns "" when it can. The span is listen.SpanFraction
// of the sample rate either side of the centre: the edges of what the device
// delivers are in its anti-alias filter's roll-off.
func listenSpanProblem(d SpectrumDevice, freqHz uint32) string {
	if d.CenterHz == 0 || d.SampleRateHz == 0 {
		return d.Serial + " is not tuned yet: tune it first, then listen inside its span"
	}
	rate := float64(d.SampleRateHz)
	if listen.InSpan(float64(freqHz)-float64(d.CenterHz), rate) {
		return ""
	}
	half := listen.SpanFraction * rate
	return fmt.Sprintf("%.4f MHz is outside what %s is receiving (%.4f to %.4f MHz); listening does not retune an SDR, so tune it closer first",
		float64(freqHz)/1e6, d.Serial, (float64(d.CenterHz)-half)/1e6, (float64(d.CenterHz)+half)/1e6)
}
