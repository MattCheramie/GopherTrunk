//go:build linux

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// hungUpTerminal returns the slave side of a pseudo-terminal whose master
// is already closed: what a run's stdout and stderr point at after the
// terminal app that started it was restarted. Every write to it fails with
// EIO.
func hungUpTerminal(t *testing.T) *os.File {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("no pseudo-terminals here: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		master.Close()
		t.Skipf("unlockpt: %v", err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		master.Close()
		t.Skipf("ptsname: %v", err)
	}
	slave, err := os.OpenFile(filepath.Join("/dev/pts", strconv.Itoa(n)), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		t.Skipf("open the terminal: %v", err)
	}
	master.Close()
	if _, err := slave.Write([]byte("x")); err == nil {
		slave.Close()
		t.Skip("a write to a terminal with no master succeeded here; cannot model a hung-up terminal")
	}
	t.Cleanup(func() { slave.Close() })
	return slave
}

// TestWMBusLogOutlivesTheTerminal is the #1256 17 Dec regression. The
// reporter's Termux froze and was restarted under a run started through
// su; the run went on decoding with its terminal gone, saved 35 more
// snippets, and the -log file stopped at the telegram the terminal died
// on: no later telegram, no progress line, no stop line at the pkill.
// Here a run starts with its stdout and stderr on a hung-up terminal, reads
// a little IQ from an rtl_tcp server that then hangs up, and stops: the
// log must still hold the start line, the stop reason, the summary, and a
// line saying the screen went away.
func TestWMBusLogOutlivesTheTerminal(t *testing.T) {
	term := hungUpTerminal(t)
	addr := hangUpRTLTCP(t, 64_000)
	logPath := filepath.Join(t.TempDir(), "wm.log")
	args := "-rtltcp " + addr + " -rate 1600000 -status 0 -reconnect=false -log " + logPath
	// The child is this test binary running TestWMBusLogKeepsTheStopReason,
	// whose helper branch runs runWMBus with GT_WMBUS_LOG_ARGS.
	cmd := exec.Command(os.Args[0], "-test.run=^TestWMBusLogKeepsTheStopReason$")
	cmd.Env = append(os.Environ(), "GT_WMBUS_LOG_HELPER=1", "GT_WMBUS_LOG_ARGS="+args)
	cmd.Stdin = nil
	cmd.Stdout, cmd.Stderr = term, term
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("wmbus did not exit after its source hung up")
	}
	b, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(b)
	t.Logf("-log:\n%s", log)
	for _, want := range []string{
		"wmbus: listening on rtl_tcp",
		"wmbus: the screen stopped taking output",
		"wmbus: stopped after",
		"wmbus: IQ stream ended",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("-log lacks %q", want)
		}
	}
	if n := strings.Count(log, "the screen stopped taking output"); n != 1 {
		t.Errorf("the screen note is in the log %d times, want once", n)
	}
	if bytes.Contains(b, []byte("\x00")) {
		t.Error("-log holds a NUL byte")
	}
}
