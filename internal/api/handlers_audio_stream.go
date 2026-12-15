package api

import (
	"encoding/binary"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// WAV streaming envelope sizes. The header bakes in a near-2 GiB data
// chunk so streaming consumers keep reading until the connection
// closes; the bounded Range responses below advertise a matching total.
const (
	wavHeaderSize  = 44
	wavMaxDataSize = uint32(0x7FFFFFFF) // declared data chunk size
	wavTotalSize   = int64(wavHeaderSize) + int64(wavMaxDataSize)
)

// handleAudioStream emits a continuous WAV body assembled from PCM
// frames published by the live-audio composer. Designed for browser
// playback: any `<audio src="/api/v1/audio/stream">` element can
// stream this URL directly because the response is a single,
// open-ended WAV file with a fixed RIFF/WAVE header followed by
// concatenated 16-bit little-endian mono samples.
//
// Query parameters mirror the gRPC StreamAudio filter:
//
//	?device=<serial>     restrict to one SDR (repeatable)
//	?talkgroup=<id>      restrict to one talkgroup (repeatable)
//	?keepalive=1         fill the gaps between calls with an inaudible
//	                     sub-bass waveform so a phone's media session
//	                     stays alive (#1417, see audio_keepalive.go)
//
// Empty filters match everything. When the publisher hasn't been
// wired (audio off, no composer), the endpoint returns 503.
//
// The handler disables the server-level WriteTimeout per-request via
// http.ResponseController so the long-lived connection doesn't get
// torn down mid-call.
//
// Range handling (#1405). The body is live and has no length, so a byte
// range means nothing on it:
//
//   - An open-ended range (`bytes=N-`) is IGNORED: 200 + chunked, the
//     same bytes a request with no Range header gets. Media players open
//     with `bytes=0-` (VLC, mpv, ffmpeg and Chromium's <audio> all do).
//     Answering it 206 with `Content-Range: bytes
//     0-2147483690/2147483691` told them the stream is a 2 GiB file: all
//     four reported a seekable file 37 hours long, and ffmpeg, having
//     read 64 kB to identify the format, reconnected with `bytes=44-`
//     and threw away the four seconds of audio it had.
//   - A bounded range is still answered 206: the size probe inside the
//     44-byte header (`bytes=0-1`), and an explicit bounded range
//     reaching past the header, which is what a client sends once the
//     probe has told it the 2 GiB total.
//
// The bounded paths came in with #598 on the theory that Safari's media
// element opens with that probe and will not play without them. That
// report turned out to be a different defect and this endpoint has not
// been run in Safari's <audio>, so they are kept as they were rather
// than verified.
func (s *Server) handleAudioStream(w http.ResponseWriter, r *http.Request) {
	if s.audioPub == nil {
		s.writeError(w, http.StatusServiceUnavailable, "audio stream not wired")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		s.writeError(w, http.StatusInternalServerError, "streaming not supported")
		return
	}

	// The stream's rate is the live rate (audio.sample_rate, else
	// recordings.sample_rate, else 8000), read back from the player. The
	// daemon resamples every feed into it — decoded digital voice is 8 kHz
	// and analog FM runs at recordings.sample_rate — so the header always
	// matches the samples (#1242).
	rate := uint32(8000)
	if s.audio != nil && s.audio.SampleRate() > 0 {
		rate = s.audio.SampleRate()
	}

	start, end, hasRange := parseRange(r.Header.Get("Range"))

	// The size probe: a bounded range fully inside the deterministic
	// WAV header. Serve the exact header bytes and close — no live
	// subscription required.
	if hasRange && end >= 0 && end < wavHeaderSize {
		header := streamingWAVHeader(rate)
		body := header[start : end+1]
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, wavTotalSize))
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(body)
		return
	}

	// Long-lived response from here on: clear the write deadline so
	// the connection isn't torn down mid-call.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})

	filter := parseAudioStreamFilter(r)
	sub := s.audioPub.Subscribe(filter)
	defer s.audioPub.Unsubscribe(sub)

	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("X-Accel-Buffering", "no")

	if hasRange && end >= 0 {
		// A bounded range reaching past the header. A live stream has
		// no real seek target, so we advertise a matching
		// Content-Range and stream live; the only meaningful offset is
		// whether the caller still needs the leading header bytes.
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, wavTotalSize-1, wavTotalSize))
		w.WriteHeader(http.StatusPartialContent)
		if start < wavHeaderSize {
			if _, err := w.Write(streamingWAVHeader(rate)[start:]); err != nil {
				return
			}
		}
	} else {
		// No Range, or an open-ended one, which is ignored (see the
		// doc comment): the plain open-ended stream, with no
		// Accept-Ranges or Content-Range to suggest a file. Players
		// read a streaming WAV whose data chunk claims a near-2 GiB
		// length for as long as the chunked response keeps coming.
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write(streamingWAVHeader(rate)); err != nil {
			return
		}
	}
	flusher.Flush()

	// Keepalive (#1417): only for a client that asks for it. A nil
	// channel never fires, so without it the loop is unchanged.
	var (
		kaTick  <-chan time.Time
		kaClock *keepaliveClock
		kaGen   *keepaliveGen
		kaBuf   []byte
	)
	if wantKeepalive(r) {
		t := time.NewTicker(keepaliveTick)
		defer t.Stop()
		kaTick = t.C
		kaClock = &keepaliveClock{rate: float64(rate), start: time.Now()}
		kaGen = newKeepaliveGen(rate, uint64(time.Now().UnixNano()))
		kaBuf = make([]byte, 2*int(keepaliveMaxFill.Seconds()*float64(rate)))
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-kaTick:
			n := kaClock.due(now)
			if n == 0 {
				continue
			}
			if _, err := w.Write(kaGen.fill(kaBuf, n)); err != nil {
				return
			}
			kaClock.written += int64(n)
			flusher.Flush()
		case <-s.closing():
			// See handleSSE: Shutdown waits on this request without
			// cancelling it, so the server's stop signal is what ends it.
			return
		case frame, ok := <-sub.ch:
			if !ok {
				return
			}
			pcm := frame.GetPcm()
			if pcm == nil || len(pcm.GetSamples()) == 0 {
				continue
			}
			// Frames are already 16-bit little-endian mono per
			// buildPCMFrame; write them straight through.
			if _, err := w.Write(pcm.GetSamples()); err != nil {
				return
			}
			if kaClock != nil {
				kaClock.written += int64(len(pcm.GetSamples()) / 2)
			}
			flusher.Flush()
		}
	}
}

// parseRange parses a single "bytes=start-end" Range header. It
// returns start, end (end == -1 for an open-ended "bytes=N-"), and ok.
// ok is false for an empty header, a non-"bytes=" unit, suffix ranges
// ("bytes=-N"), multi-range requests, or any malformed input — callers
// then fall back to the plain 200 stream.
func parseRange(h string) (start int64, end int64, ok bool) {
	h = strings.TrimSpace(h)
	const prefix = "bytes="
	if !strings.HasPrefix(h, prefix) {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(h, prefix)
	if strings.Contains(spec, ",") { // multi-range unsupported
		return 0, 0, false
	}
	dash := strings.IndexByte(spec, '-')
	if dash <= 0 { // missing start (suffix range) or no dash
		return 0, 0, false
	}
	startStr := strings.TrimSpace(spec[:dash])
	endStr := strings.TrimSpace(spec[dash+1:])
	start, err := strconv.ParseInt(startStr, 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if endStr == "" {
		return start, -1, true
	}
	end, err = strconv.ParseInt(endStr, 10, 64)
	if err != nil || end < start {
		return 0, 0, false
	}
	return start, end, true
}

// wantKeepalive reports whether the request asked for the between-call
// keepalive (`?keepalive=1` or `=true`).
func wantKeepalive(r *http.Request) bool {
	v, err := strconv.ParseBool(r.URL.Query().Get("keepalive"))
	return err == nil && v
}

// parseAudioStreamFilter pulls the device + talkgroup filters off
// the URL query, mirroring the gRPC StreamAudioRequest fields.
func parseAudioStreamFilter(r *http.Request) AudioSubFilter {
	q := r.URL.Query()
	devices := q["device"]
	tgs := q["talkgroup"]
	out := AudioSubFilter{
		DeviceSerials: nil,
		TalkgroupIDs:  nil,
	}
	for _, d := range devices {
		d = strings.TrimSpace(d)
		if d != "" {
			out.DeviceSerials = append(out.DeviceSerials, d)
		}
	}
	for _, t := range tgs {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		if n, err := strconv.ParseUint(t, 10, 32); err == nil {
			out.TalkgroupIDs = append(out.TalkgroupIDs, uint32(n))
		}
	}
	for _, sys := range q["system"] {
		if sys = strings.TrimSpace(sys); sys != "" {
			out.Systems = append(out.Systems, sys)
		}
	}
	return out
}

// streamingWAVHeader builds a 44-byte canonical RIFF/WAVE header for
// 16-bit little-endian mono PCM at the given sample rate. The two
// size fields are set to (2^31 - 36) and (2^31), the largest values
// a WAV reader will accept, so a streaming consumer keeps reading
// until the underlying connection closes. Browsers tolerate the
// oversized header for continuous playback.
func streamingWAVHeader(sampleRate uint32) []byte {
	const (
		numChannels   uint16 = 1
		bitsPerSample uint16 = 16
		audioFormat   uint16 = 1 // PCM
	)
	byteRate := sampleRate * uint32(numChannels) * uint32(bitsPerSample) / 8
	blockAlign := numChannels * bitsPerSample / 8

	chunkSize := wavMaxDataSize - 36 // best-effort: data chunk + header overhead

	buf := make([]byte, 44)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], chunkSize)
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16) // PCM fmt chunk size
	binary.LittleEndian.PutUint16(buf[20:22], audioFormat)
	binary.LittleEndian.PutUint16(buf[22:24], numChannels)
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], byteRate)
	binary.LittleEndian.PutUint16(buf[32:34], blockAlign)
	binary.LittleEndian.PutUint16(buf[34:36], bitsPerSample)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], wavMaxDataSize)
	return buf
}
