package main

import (
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/powersweep"
)

// TestPowerShortSourceNoteOverIIO is the #1230 reporter's 3 Dec run: a
// PlutoSky over iiod at 4.8 MS/s integrated 48 % of real time with no IQ
// dropped. The old note blamed "a USB link or driver" for a board on the
// network and did not say what rate fits.
func TestPowerShortSourceNoteOverIIO(t *testing.T) {
	r, _ := powersweep.ParseRange("88M:108M:10k")
	plan, err := powersweep.NewPlan(r, 4_800_000, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	note := powerShortSourceNote(1, 48, plan, powerLinkFor("", "192.168.1.179"))
	for _, want := range []string{
		"delivered about 2.30 MS/s",
		"74 Mbit/s of IQ", "4.80 MS/s needs 154 Mbit/s",
		"levels are not affected",
		"up to about 2.3 MS/s fits",
		"-rate 1200000 keeps the same 9375.0 Hz bins (128-point FFT) over 4× as many hops",
	} {
		if !strings.Contains(note, want) {
			t.Errorf("note lacks %q:\n%s", want, note)
		}
	}
	if strings.Contains(note, "USB") && !strings.Contains(note, "USB network link") {
		t.Errorf("note blames USB for a network SDR:\n%s", note)
	}
}

func TestPowerShortSourceNoteLocalUSB(t *testing.T) {
	r, _ := powersweep.ParseRange("88M:108M:10k")
	plan, err := powersweep.NewPlan(r, 2_400_000, 0.25)
	if err != nil {
		t.Fatal(err)
	}
	note := powerShortSourceNote(1, 60, plan, powerLinkFor("", ""))
	if !strings.Contains(note, "USB link or driver") || strings.Contains(note, "Mbit/s") {
		t.Errorf("local SDR note:\n%s", note)
	}
	if !strings.Contains(note, "-rate 1200000 keeps the same 9375.0 Hz bins (128-point FFT) over 2× as many hops") {
		t.Errorf("no fitting rate:\n%s", note)
	}
}

func TestPowerLinkForRTLTCPIsEightBit(t *testing.T) {
	if l := powerLinkFor("127.0.0.1:1234", ""); !l.network || l.wireBits != 16 {
		t.Errorf("rtl_tcp link = %+v", l)
	}
}
