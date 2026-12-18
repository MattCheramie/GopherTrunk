package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"
)

// failingWriter takes `ok` writes, then fails every write with err.
type failingWriter struct {
	buf bytes.Buffer
	ok  int
	err error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.ok <= 0 {
		return 0, w.err
	}
	w.ok--
	return w.buf.Write(p)
}

func fixedClock() time.Time { return time.Date(2026, 12, 17, 12, 42, 3, 0, time.Local) }

// The screen goes away after the first telegram: every later telegram and
// progress line must still reach the log, with one line saying why the
// screen has nothing more. Telegrams go through a bufio.Writer as in
// runWMBus, which keeps the first error it sees: that is what silenced the
// #1256 reporter's log on 17 Dec.
func TestWMBusOutputsKeepTheLogWhenTheScreenFails(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		var log bytes.Buffer
		screenOut := &failingWriter{ok: 1, err: syscall.EIO}
		screenErr := &failingWriter{ok: 0, err: syscall.EIO}
		stdout, stderr := wmbusOutputs(screenOut, screenErr, &log, asJSON, fixedClock)
		out := bufio.NewWriter(stdout)
		for i := 1; i <= 3; i++ {
			fmt.Fprintf(out, "telegram %d\n", i)
			if err := out.Flush(); err != nil {
				t.Fatalf("json=%v: flush after telegram %d: %v", asJSON, i, err)
			}
			fmt.Fprintf(stderr, "wmbus: progress %d\n", i)
		}
		got := log.String()
		for _, want := range []string{"telegram 1", "telegram 2", "telegram 3", "wmbus: progress 1", "wmbus: progress 3",
			"wmbus: the screen stopped taking output at 12:42:03 (input/output error)"} {
			if !strings.Contains(got, want) {
				t.Errorf("json=%v: log lacks %q:\n%s", asJSON, want, got)
			}
		}
		if n := strings.Count(got, "the screen stopped taking output"); n != 1 {
			t.Errorf("json=%v: screen note in the log %d times, want once:\n%s", asJSON, n, got)
		}
		if screenOut.buf.String() != "telegram 1\n" {
			t.Errorf("json=%v: screen got %q, want only the telegram before it failed", asJSON, screenOut.buf.String())
		}
		if asJSON {
			// Every stderr line in a -json log is a {"status": …} object;
			// the telegram lines here are plain test strings, so check
			// only the status lines.
			for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
				if !strings.HasPrefix(line, "{") {
					continue
				}
				var v map[string]any
				if err := json.Unmarshal([]byte(line), &v); err != nil {
					t.Errorf("json log line does not parse: %q", line)
				}
			}
		}
	}
}

// A log that fails (a full SD card) must not silence the screen, and the
// screen is told once.
func TestWMBusOutputsKeepTheScreenWhenTheLogFails(t *testing.T) {
	var screenOut, screenErr bytes.Buffer
	logFile := &failingWriter{ok: 1, err: errors.New("no space left on device")}
	stdout, stderr := wmbusOutputs(&screenOut, &screenErr, logFile, false, fixedClock)
	out := bufio.NewWriter(stdout)
	for i := 1; i <= 3; i++ {
		fmt.Fprintf(out, "telegram %d\n", i)
		if err := out.Flush(); err != nil {
			t.Fatalf("flush after telegram %d: %v", i, err)
		}
		fmt.Fprintf(stderr, "wmbus: progress %d\n", i)
	}
	if got, want := screenOut.String(), "telegram 1\ntelegram 2\ntelegram 3\n"; got != want {
		t.Errorf("screen stdout = %q, want %q", got, want)
	}
	for _, want := range []string{"wmbus: progress 1", "wmbus: progress 3", "wmbus: -log stopped taking output at 12:42:03 (no space left on device)"} {
		if !strings.Contains(screenErr.String(), want) {
			t.Errorf("screen stderr lacks %q:\n%s", want, screenErr.String())
		}
	}
	if n := strings.Count(screenErr.String(), "-log stopped taking output"); n != 1 {
		t.Errorf("log note on the screen %d times, want once", n)
	}
	if logFile.buf.String() != "telegram 1\n" {
		t.Errorf("log got %q, want only the telegram before it failed", logFile.buf.String())
	}
}

func TestWMBusGainLabel(t *testing.T) {
	for _, c := range []struct {
		flag, want string
	}{{"auto", "gain auto"}, {"", "gain auto"}, {"100", "gain 10.0 dB"}, {"0", "gain 0.0 dB"}, {"49.6", "gain 49.6 dB"}} {
		tenths, ok := parseGain(c.flag)
		if !ok {
			t.Fatalf("parseGain(%q) refused", c.flag)
		}
		if got := wmbusGainLabel(tenths); got != c.want {
			t.Errorf("-gain %q: label %q, want %q", c.flag, got, c.want)
		}
	}
}
