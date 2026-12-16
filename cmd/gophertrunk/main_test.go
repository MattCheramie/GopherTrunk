package main

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/voice/player"
)

// hostAudioOpens counts the players this package's tests asked to open
// the host's audio output. TestMain answers each with discardAudio: no
// test here plays through, or even opens, the computer's audio device.
// A daemon built from a config with audio.enabled used to open it, and
// on macOS that started oto's CoreAudio context, whose start-up `-race`
// reported as a data race in TestDaemonReloadTogglesClockCorrection
// (#1518).
var hostAudioOpens atomic.Int64

// discardAudio is the audio output the tests get: it takes every sample
// and plays nothing.
type discardAudio struct{}

func (discardAudio) Write([]int16) error { return nil }
func (discardAudio) Close() error        { return nil }

func TestMain(m *testing.M) {
	player.SetBackendFactory(func(player.Config) (player.Backend, error) {
		hostAudioOpens.Add(1)
		return discardAudio{}, nil
	})
	os.Exit(m.Run())
}

// A daemon built from a config with audio.enabled asks for an audio
// output, and in this package's tests it gets discardAudio, not the
// host's device. Without TestMain's guard the count stays at zero
// because the real backend (ALSA on Linux, oto elsewhere) was opened.
func TestDaemonTestsDoNotOpenHostAudio(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(reloadInitialYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Audio.Enabled {
		t.Fatal("the reload tests' config no longer enables audio; this test needs a config that does")
	}
	before := hostAudioOpens.Load()
	if _, err := NewDaemonWithPath(cfg, path, "test", slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
		t.Fatalf("new daemon: %v", err)
	}
	if got := hostAudioOpens.Load() - before; got != 1 {
		t.Fatalf("the daemon opened %d test audio outputs, want 1: it reached the host's audio device instead", got)
	}
}
