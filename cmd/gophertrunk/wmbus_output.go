package main

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// wmbusEnd is one end of what a wmbus run prints: the screen, or the -log
// file. Its first failed write drops it for the rest of the run, and onDrop
// is called once with the error. It never returns an error itself, so the
// other end, and the bufio.Writer in front of both, carry on.
//
// The #1256 reporter's 17 Dec run (Termux, started through su) showed why
// it has to be so. Termux froze and was restarted; the run carried on with
// its terminal gone, so every write to the screen failed. The run kept
// decoding and saved 35 more snippets over 97 s, and not one of their
// telegrams, nor a progress line, nor the stop line at the pkill, reached
// the -log file. Telegrams went through a bufio.Writer over
// io.MultiWriter(log, screen): the screen's error came back from the
// MultiWriter, and a bufio.Writer keeps the first error and writes nothing
// after it. Progress lines went through io.MultiWriter(screen, log), which
// stops at the first failed write, before the log.
type wmbusEnd struct {
	mu     sync.Mutex
	w      io.Writer
	err    error
	onDrop func(error)
}

// Write implements io.Writer; it always reports len(p), nil.
func (e *wmbusEnd) Write(p []byte) (int, error) {
	e.mu.Lock()
	if e.err != nil {
		e.mu.Unlock()
		return len(p), nil
	}
	_, err := e.w.Write(p)
	var drop func(error)
	if err != nil {
		e.err = err
		drop = e.onDrop
	}
	e.mu.Unlock()
	// Outside the lock: onDrop writes to the other end.
	if drop != nil {
		drop(err)
	}
	return len(p), nil
}

// wmbusOutputs builds the two writers a run with -log prints through:
// stdout (the telegrams) and stderr (progress lines, warnings, the reason
// the run stopped), each going to its screen stream and to the log file.
// stderr lines reach the log through wmbusLogEcho, so a -json log stays
// one JSON object a line.
//
// The log is written first, so a line is in the log before the screen can
// fail on it. When the screen fails the log gets one line saying so and
// carries on alone; when the log fails (a full SD card) the screen gets one
// line saying so and carries on alone.
func wmbusOutputs(screenOut, screenErr, logFile io.Writer, asJSON bool, now func() time.Time) (stdout, stderr io.Writer) {
	logEnd := &wmbusEnd{w: logFile}
	// Notes get an echo of their own: the stderr echo may be holding the
	// first part of a line, and a note must not be appended to it.
	notes := newWMBusLogEcho(logEnd, asJSON)
	var screenOnce sync.Once
	screenGone := func(err error) {
		screenOnce.Do(func() {
			fmt.Fprintf(notes, "wmbus: the screen stopped taking output at %s (%v); the run carries on, into this log only\n",
				now().Format("15:04:05"), err)
		})
	}
	outEnd := &wmbusEnd{w: screenOut, onDrop: screenGone}
	errEnd := &wmbusEnd{w: screenErr, onDrop: screenGone}
	logEnd.onDrop = func(err error) {
		fmt.Fprintf(errEnd, "wmbus: -log stopped taking output at %s (%v); the run carries on, on the screen only\n",
			now().Format("15:04:05"), err)
	}
	return io.MultiWriter(logEnd, outEnd), io.MultiWriter(newWMBusLogEcho(logEnd, asJSON), errEnd)
}

// wmbusGainLabel is the tuner gain as the start line names it, so a log
// says which gain its run used. The #1256 reporter's 17 Dec runs did not,
// and their gain could only be inferred from how many ADC codes the noise
// spread over (about twice the spread of their -gain 100 runs).
func wmbusGainLabel(tenthDB int) string {
	if tenthDB < 0 {
		return "gain auto"
	}
	return fmt.Sprintf("gain %.1f dB", float64(tenthDB)/10)
}
