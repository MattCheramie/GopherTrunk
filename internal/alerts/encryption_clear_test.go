package alerts

import (
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// TestEncryptedOnlyRuleIgnoresClearNotification: call.encryption also
// carries a call going clear again (ALGID 0x80, e.g. a clear over after an
// encrypted one). A rule on encrypted calls must not fire on it.
func TestEncryptedOnlyRuleIgnoresClearNotification(t *testing.T) {
	r, err := NewRule(config.AlertRuleConfig{Name: "r", Channels: []string{"x"}, On: []string{"call.encryption"}, Encrypted: "only"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		alg  uint8
		want bool
	}{{0xAA, true}, {0x80, false}, {0x84, true}} {
		e, ok := Normalize(events.Event{Kind: events.KindCallEncryption, Payload: trunking.CallEncryption{
			System: "S", GroupID: 1, DeviceSerial: "V", AlgorithmID: tc.alg, KeyID: 3,
		}})
		if !ok {
			t.Fatal("call.encryption not normalized")
		}
		if got := r.Matches(e); got != tc.want {
			t.Errorf("alg %#x: encrypted-only rule matched = %v, want %v", tc.alg, got, tc.want)
		}
	}
}
