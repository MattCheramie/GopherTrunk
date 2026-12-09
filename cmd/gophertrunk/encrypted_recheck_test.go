package main

import (
	"reflect"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
)

// TestEncryptedRechecksBySystem pins how encrypted_calls.recheck_ms
// reaches the engine: unset is left out (the engine's default applies), a
// value is passed in milliseconds, and -1 stays negative, which is what
// the engine reads as "off" (issue #1475).
func TestEncryptedRechecksBySystem(t *testing.T) {
	sys := func(name string, ms int) config.SystemConfig {
		return config.SystemConfig{Name: name, EncryptedCalls: config.EncryptedCallsConfig{Mode: "ignore", RecheckMs: ms}}
	}
	if got := encryptedRechecksBySystem([]config.SystemConfig{sys("a", 0), sys("b", 0)}); got != nil {
		t.Errorf("no system sets recheck_ms: got %v, want nil", got)
	}
	got := encryptedRechecksBySystem([]config.SystemConfig{sys("a", 0), sys("b", 10000), sys("c", -1)})
	want := map[string]time.Duration{"b": 10 * time.Second, "c": -time.Millisecond}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestEncryptedRecheckLogList(t *testing.T) {
	systems := []config.SystemConfig{
		{Name: "follow", EncryptedCalls: config.EncryptedCallsConfig{}},
		{Name: "ign", EncryptedCalls: config.EncryptedCallsConfig{Mode: "ignore"}},
		{Name: "meta", EncryptedCalls: config.EncryptedCallsConfig{Mode: "metadata", RecheckMs: 2500}},
		{Name: "old", EncryptedCalls: config.EncryptedCallsConfig{Mode: "ignore", RecheckMs: -1}},
	}
	got := encryptedRecheckLogList(systems)
	want := []string{"ign=ignore recheck 4s (default)", "meta=metadata recheck 2.5s", "old=ignore recheck off"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
