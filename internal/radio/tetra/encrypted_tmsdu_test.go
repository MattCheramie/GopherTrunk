package tetra

import (
	"io"
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/events"
)

// macResourceEncMode builds a MAC-RESOURCE block like macResourceSDU (SSI
// address, channel-allocation flag clear) but with the given 2-bit encryption
// mode element (EN 300 392-7 §6.5.1, Tables 6.5-6.7) and, when startFragment
// is set, the start-of-fragmentation length indication instead of the PDU's
// own length.
func macResourceEncMode(ssi uint32, encMode uint8, startFragment bool, tmsdu []byte) []byte {
	w := &cmceBitWriter{}
	w.u(uint64(MACPDUResource), 2) // MAC PDU type
	w.u(0, 1)                      // fill bit
	w.u(0, 1)                      // grant position
	w.u(uint64(encMode), 2)        // encryption mode
	w.u(0, 1)                      // random access
	if startFragment {
		w.u(uint64(macLenStartFragment), 6)
	} else {
		w.u(0, 6) // length indication, stamped below
	}
	w.u(uint64(addrSSI), 3) // address type = SSI
	w.u(uint64(ssi), 24)    // SSI
	w.u(0, 1)               // power control absent
	w.u(0, 1)               // slot granting absent
	w.u(0, 1)               // channel allocation absent
	bits := append(w.bits, tmsdu...)
	if startFragment {
		return bits
	}
	return stampMACResourceLength(bits)
}

// TestEncryptedTMSDUIsNotParsedAsL3 is the regression for L3-parsing the
// ciphertext of an air-interface-encrypted cell. On a security class 2/3 cell
// the TM-SDU of a MAC-RESOURCE whose encryption mode element is non-zero is
// encrypted (EN 300 392-7 §6.4.0, §6.5.1, §6.7.1.2); only the MAC header up to
// and including the channel allocation flag is clear. GT has no air-interface
// decryption, so that TM-SDU must never reach the LLC / CMCE / MM / MLE
// parsers: random ciphertext parses as a plausible D-RELEASE often enough to
// end real calls and invent cell identities. The test plays the worst case —
// ciphertext that happens to read as a valid D-RELEASE — and requires the
// encrypted PDU to publish nothing while the identical clear PDU still does.
// Covers the single-block path and the start-fragment + MAC-END path (the
// MAC-END carries no encryption element; the chain inherits the start
// fragment's).
func TestEncryptedTMSDUIsNotParsedAsL3(t *testing.T) {
	const (
		ssi    = 0x0F5670
		callID = 0x1234
	)
	release := cmceReleaseTMSDU(callID, 13)
	split := 16

	type ingest func(cc *ControlChannel, encMode uint8)
	paths := []struct {
		name string
		run  ingest
	}{
		{"single-block", func(cc *ControlChannel, encMode uint8) {
			cc.ingestMAC(macResourceEncMode(ssi, encMode, false, release))
		}},
		{"fragmented", func(cc *ControlChannel, encMode uint8) {
			ingestMACAt(cc, 1020, macResourceEncMode(ssi, encMode, true, release[:split]))
			ingestMACAt(cc, 2040, macEndPDU(release[split:]))
		}},
	}

	for _, p := range paths {
		for encMode := uint8(0); encMode <= 3; encMode++ {
			bus := events.NewBus(16)
			sub := bus.Subscribe()
			cc := New(Options{
				Bus: bus,
				// Debug level turns on the decode-status counters.
				Log:         slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug})),
				SystemName:  "Sys",
				FrequencyHz: 467_913_000,
			})
			p.run(cc, encMode)
			counts := drainKinds(sub)
			st := cc.DrainStats()
			sub.Close()
			bus.Close()

			if encMode == 0 {
				if counts[events.KindCallRelease] != 1 {
					t.Errorf("%s clear: published %d call.release, want 1 (the clear D-RELEASE)", p.name, counts[events.KindCallRelease])
				}
				if st.EncryptedTMSDUs != 0 {
					t.Errorf("%s clear: encrypted_tmsdus = %d, want 0", p.name, st.EncryptedTMSDUs)
				}
				continue
			}
			if len(counts) != 0 {
				t.Errorf("%s encryption mode %d: published %v from a ciphertext TM-SDU, want nothing", p.name, encMode, counts)
			}
			if st.EncryptedTMSDUs != 1 {
				t.Errorf("%s encryption mode %d: encrypted_tmsdus = %d, want 1", p.name, encMode, st.EncryptedTMSDUs)
			}
		}
	}
}
