package espsdr

import (
	"fmt"
	"strings"
)

// Band is a range of frequencies in MHz, both ends included.
type Band struct {
	LoMHz, HiMHz int
}

// expectedReception is where the firmware's authors received a test tone
// with each chip (ESP-SDR docs/rx-controls.md, October 2026: a CW tone at
// least 15 dB over the in-band noise, one board per chip), keyed by the
// family INFO reports. The firmware accepts tuning from 100 to 6000 MHz on
// every chip, but the PLL locks only around these bands and nothing reports
// a failed lock. Other projects measured edges tens of MHz different, in
// both directions, so a board of yours may differ: `espsdr survey` measures
// it.
var expectedReception = map[string][]Band{
	"ESP32": {{1850, 2850}},
	"C2":    {{1850, 2950}},
	"C3":    {{1850, 2750}},
	"C5":    {{2200, 2650}, {5180, 5800}},
	"C6":    {{1950, 2850}},
	"C61":   {{2200, 2850}},
	"H2":    {{2300, 2650}},
	"S2":    {{1850, 2750}},
	"S3":    {{1850, 2750}},
	"S31":   {{2150, 2850}},
}

// ExpectedReception reports where a chip family was measured to receive,
// or nil for a family the table does not know.
func ExpectedReception(family string) []Band {
	b := expectedReception[family]
	if b == nil {
		return nil
	}
	return append([]Band(nil), b...)
}

// InBands reports whether hz is inside one of bands.
func InBands(bands []Band, hz uint64) bool {
	for _, b := range bands {
		if hz >= uint64(b.LoMHz)*1e6 && hz <= uint64(b.HiMHz)*1e6 {
			return true
		}
	}
	return false
}

// FormatBands writes bands as "1850–2750 MHz" or "2200–2650 and 5180–5800 MHz".
func FormatBands(bands []Band) string {
	parts := make([]string, len(bands))
	for i, b := range bands {
		parts[i] = fmt.Sprintf("%d–%d", b.LoMHz, b.HiMHz)
	}
	return strings.Join(parts, " and ") + " MHz"
}
