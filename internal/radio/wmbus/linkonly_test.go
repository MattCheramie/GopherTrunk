package wmbus

import (
	"errors"
	"testing"
)

// Two CRC-valid frames from the issue #1256 reporter's 15 Dec run, 4 s
// apart: ista heat cost allocators 61086486 and 61086473 (version 0x31,
// device type 0x08), a third of whose neighbours (61086476) sent a full
// telegram 0.2 s later. Each frame is the data link header alone, L = 9:
// no CI field and no application data. The parser used to require the CI
// byte, so both came out as "telegram shorter than the data link header"
// with no sender.
func TestParseTelegramLinkHeaderOnlyRealAir(t *testing.T) {
	for _, tc := range []struct{ data, id string }{
		{"09447426866408613108", "61086486"},
		{"09447426736408613108", "61086473"},
	} {
		tg, err := ParseTelegram(Frame{Mode: ModeT1, Format: FormatA, Data: mustHex(t, tc.data), CRCOK: true})
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		if !tg.LinkOnly || tg.C != 0x44 || tg.Manufacturer != "IST" || tg.ID != tc.id ||
			tg.Version != 0x31 || tg.DeviceType != 0x08 || tg.CI != 0 || tg.AppCI != 0 ||
			tg.HasTPL || tg.Encrypted || len(tg.Records) != 0 || len(tg.Payload) != 0 {
			t.Errorf("%s: %+v", tc.id, tg)
		}
		if tg.DeviceTypeName() != "heat cost allocator" {
			t.Errorf("%s: device type name %q", tc.id, tg.DeviceTypeName())
		}
	}
}

// A frame shorter than the link header still has no sender to report, and
// a full telegram is not mistaken for a link-only one.
func TestParseTelegramShorterThanLinkHeader(t *testing.T) {
	if _, err := ParseTelegram(Frame{Data: mustHex(t, "084474268664086131")}); !errors.Is(err, ErrTooShort) {
		t.Errorf("9-byte frame: err %v, want ErrTooShort", err)
	}
	tg, err := ParseTelegram(Frame{Mode: ModeT1, Format: FormatA, Data: mustHex(t, realAirFrames[0].data), CRCOK: true})
	if err != nil || tg.LinkOnly {
		t.Errorf("full telegram: LinkOnly %v, err %v", tg.LinkOnly, err)
	}
}
