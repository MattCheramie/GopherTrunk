package espsdr

import (
	"errors"
	"math"
	"testing"
	"time"
)

// The CRC-32 the firmware sends is zlib's: a full CAP20 burst of 16,380
// samples is 40,950 bytes, and of zeros that is ac7cc730 (Python's
// zlib.crc32(bytes(40950)), computed outside this package).
func TestCRCIsZlibs(t *testing.T) {
	if n := PayloadBytes(16380, 10); n != 40950 {
		t.Fatalf("CAP20 payload for 16380 samples = %d bytes, want 40950", n)
	}
	if !CheckCRC(make([]byte, 40950), 0xac7cc730) {
		t.Fatal("CRC of 40950 zero bytes is not ac7cc730")
	}
	if PayloadBytes(8192, 8) != 16384 || PayloadBytes(3, 10) != 8 {
		t.Fatal("payload size is not ceil(samples·bits·2/8)")
	}
}

// Literal payloads built by hand from the protocol's layout, not by the
// encoder in the tests' fake board.
func TestDecodeLiteral(t *testing.T) {
	// CAP20: sample 0 is I = +1, sent Q = −1 (so Q = +1); sample 1 is
	// I = −512, sent Q = +511 (Q = −511). 10-bit words 0x001 | 0x3ff<<10 =
	// 0xffc01 and 0x200 | 0x1ff<<10 = 0x7fe00, packed LSB first:
	// 0x7fe00ffc01 → 01 fc 0f e0 7f.
	got, err := Decode([]byte{0x01, 0xfc, 0x0f, 0xe0, 0x7f}, 2, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []complex64{complex(1.0/512, 1.0/512), complex(-1, -511.0/512)}
	if !equalIQ(got, want) {
		t.Fatalf("CAP20 decode = %v, want %v", got, want)
	}
	// CAP16: I byte then −Q byte, signed.
	got, err = Decode([]byte{0x01, 0xff, 0x80, 0x7f}, 2, 8, nil)
	if err != nil {
		t.Fatal(err)
	}
	want = []complex64{complex(1.0/128, 1.0/128), complex(-1, -127.0/128)}
	if !equalIQ(got, want) {
		t.Fatalf("CAP16 decode = %v, want %v", got, want)
	}
	if _, err := Decode([]byte{1, 2, 3, 4}, 2, 10, nil); err == nil {
		t.Fatal("Decode accepted a short CAP20 payload")
	}
}

func equalIQ(a, b []complex64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Replies as the stock firmware sends them (docs/protocol.md,
// docs/firmware-version.md, the ESP32 target's LIMITS? format).
func TestParseStockReplies(t *testing.T) {
	for _, c := range []struct {
		line   string
		family string
		max    int
	}{
		{"S3SDR 6 burst 16380", "S3", 16380},
		{"C2SDR 6 burst 8190", "C2", 8190},
		{"ESP32SDR 6 burst 16380", "ESP32", 16380},
		{"S2SDR 6 burst 12284", "S2", 12284},
		{"C61SDR 6 burst 16380", "C61", 16380},
	} {
		id, err := ParseInfo(c.line)
		if err != nil || id.Family != c.family || id.MaxSamples != c.max {
			t.Errorf("ParseInfo(%q) = %+v, %v", c.line, id, err)
		}
	}
	if (Identity{Family: "ESP32"}).Chip() != "ESP32" || (Identity{Family: "C5"}).Chip() != "ESP32-C5" {
		t.Error("Chip names")
	}

	l, err := ParseLimits(`LIMITS {"gain":[0,82,1],"bandwidth":[12,67,1,0],"rates":[80000000,40000000,16000000],"bits":[8,10]}`)
	if err != nil {
		t.Fatal(err)
	}
	if l.GainMax != 82 || !l.HasBandwidth || l.BandwidthMin != 12 || l.BandwidthMax != 67 || !l.HasRate(16_000_000) || !l.HasBits(10) {
		t.Fatalf("LIMITS = %+v", l)
	}
	l, err = ParseLimits(`LIMITS {"gain":[2,56,1],"bandwidth":null,"rates":[32000000,16000000,10666667,6400000],"bits":[8,10]}`)
	if err != nil || l.HasBandwidth || l.GainMin != 2 || !l.HasRate(10_666_667) {
		t.Fatalf("H2-style LIMITS = %+v, %v", l, err)
	}

	v, err := ParseVersion(`VERSION {"revision":"10f9b3c4e0b78c91da98c93a1e1317c0581f00d5-dirty","build_date":"2026-10-06","build_timestamp":"2026-10-06T20:06:11Z","profile":"esp32c61"}`)
	if err != nil {
		t.Fatal(err)
	}
	built, ok := v.Built()
	if !ok || !built.Equal(time.Date(2026, 10, 6, 20, 6, 11, 0, time.UTC)) || v.Profile != "esp32c61" {
		t.Fatalf("VERSION = %+v, built %v %v", v, built, ok)
	}

	if tr, err := ParseTransport("TRANSPORT UART 2000000"); err != nil || !tr.UART || tr.Baud != 2_000_000 {
		t.Errorf("TRANSPORT UART = %+v, %v", tr, err)
	}
	if tr, err := ParseTransport("TRANSPORT USB 0"); err != nil || tr.UART {
		t.Errorf("TRANSPORT USB = %+v, %v", tr, err)
	}
	if lo, hi, err := ParseRange("RANGE 100 6000 1"); err != nil || lo != 100 || hi != 6000 {
		t.Errorf("RANGE = %d %d %v", lo, hi, err)
	}
	g, err := ParseGain("GAIN MANUAL 40 0 82 1")
	if err != nil || g.Hardware || g.Index != 40 || g.Max != 82 {
		t.Errorf("GAIN MANUAL = %+v, %v", g, err)
	}
	g, err = ParseGain("GAIN HARDWARE -1 0 82 0")
	if err != nil || !g.Hardware || g.Index != -1 {
		t.Errorf("GAIN HARDWARE = %+v, %v", g, err)
	}
	h, err := ParseDataHeader("DATA 16380 ac7cc730 205")
	if err != nil || h.Samples != 16380 || h.CRC != 0xac7cc730 || h.CaptureUS != 205 {
		t.Errorf("DATA = %+v, %v", h, err)
	}
	c, err := ParseCaps("CAPS VERSION GPIO SPEC SPECN SPECCAPS SPECSTAT DCT UARTBAUD RXLIMITS SERIALLEASE TUNEEXT RX40 RX16 LPFANA GAIN HWAGC IQ8")
	if err != nil || !c.Has("RXLIMITS") || !c.Has("HWAGC") || c.Has("RING") {
		t.Errorf("CAPS = %v, %v", c, err)
	}
}

// Look-alike firmwares, older protocols and other modes are refused.
func TestParseInfoRefusesOtherFirmware(t *testing.T) {
	for _, line := range []string{
		"widscan58|1.2|C3",
		"S3SDR 5 burst 16380",
		"S3SDR 6 stream 16380",
		"S3SDR 6 burst 99999",
		"S3SDR 6 burst 100",
		"",
		"\xb4\xb5\x06\x53\x51\x49",
	} {
		if _, err := ParseInfo(line); !errors.Is(err, ErrNotStock) {
			t.Errorf("ParseInfo(%q) = %v, want ErrNotStock", line, err)
		}
	}
}

func TestParseLimitsRefusesNonsense(t *testing.T) {
	for _, line := range []string{
		`LIMITS {"gain":[0,82,1],"bandwidth":null,"rates":[2400000],"bits":[8,10]}`,      // no rate code
		`LIMITS {"gain":[0,82,1],"bandwidth":null,"rates":[80000000],"bits":[12]}`,       // no such precision
		`LIMITS {"gain":[0,82,0],"bandwidth":null,"rates":[80000000],"bits":[8]}`,        // zero step
		`LIMITS {"gain":[0,200,1],"bandwidth":null,"rates":[80000000],"bits":[8]}`,       // past 127
		`LIMITS {"gain":[0,82,1],"bandwidth":[0,67,1,0],"rates":[80000000],"bits":[8]}`,  // zero minimum
		`LIMITS {"gain":[0,82,1],"bandwidth":[12,67,1,5],"rates":[80000000],"bits":[8]}`, // default below minimum
		`LIMITS {"gain":[0,82,1],"bandwidth":null,"rates":[],"bits":[8]}`,
		`LIMITS not json`,
	} {
		if _, err := ParseLimits(line); err == nil {
			t.Errorf("ParseLimits accepted %s", line)
		}
	}
}

// The firmware's rate-code table, from docs/protocol.md.
func TestRateCodes(t *testing.T) {
	want := map[uint32]int{80e6: 0, 40e6: 1, 20e6: 2, 10e6: 3, 8e6: 4, 4e6: 5, 16e6: 6, 32e6: 7, 10_666_667: 8, 6_400_000: 9}
	for rate, code := range want {
		if got, ok := RateCode(rate); !ok || got != code {
			t.Errorf("RateCode(%d) = %d, %v; want %d", rate, got, ok, code)
		}
	}
	if _, ok := RateCode(2_400_000); ok {
		t.Error("RateCode(2.4 MS/s) found a code")
	}
}

func TestDefaultRateAndBandwidth(t *testing.T) {
	if r := DefaultRate([]uint32{80e6, 40e6, 16e6}); r != 16e6 {
		t.Errorf("S3 default rate %d", r)
	}
	if r := DefaultRate([]uint32{80e6, 40e6, 20e6, 10e6, 8e6, 4e6}); r != 20e6 {
		t.Errorf("C5 default rate %d", r)
	}
	if r := DefaultRate([]uint32{32e6, 16e6, 10_666_667, 6_400_000}); r != 16e6 {
		t.Errorf("H2 default rate %d", r)
	}
	s3 := Limits{HasBandwidth: true, BandwidthMin: 13, BandwidthMax: 69, BandwidthStep: 1}
	for rate, want := range map[uint32]int{16e6: 16, 40e6: 40, 80e6: 0, 8e6: 13, 10_666_667: 13} {
		if got := bandwidthFor(s3, rate); got != want {
			t.Errorf("S3 bandwidth at %d S/s = %d, want %d", rate, got, want)
		}
	}
	coarse := Limits{HasBandwidth: true, BandwidthMin: 12, BandwidthMax: 20, BandwidthStep: 4}
	if got := bandwidthFor(coarse, 13_000_000); got != 16 {
		t.Errorf("bandwidth on a 4 MHz grid for 13 MS/s = %d, want 16", got)
	}
	if got := bandwidthFor(coarse, 40_000_000); got != 0 {
		t.Errorf("bandwidth above the range = %d, want 0 (widest)", got)
	}
}

// The board tunes in whole MHz; the rest of the way, and the crystal error,
// is the host's mix.
func TestTuning(t *testing.T) {
	mhz, cyc, err := tuning(2_440_300_000, 16_000_000, 0, 100, 6000)
	if err != nil || mhz != 2440 || math.Abs(cyc*16e6-300_000) > 1e-6 {
		t.Fatalf("2440.3 MHz → FREQ %d, mix %.3f Hz, %v", mhz, cyc*16e6, err)
	}
	// A crystal 10 ppm fast puts FREQ 2440 at 2440.0244 MHz; to receive
	// 2440 MHz the host mixes −24.4 kHz (at the board's own sample clock).
	mhz, cyc, err = tuning(2_440_000_000, 16_000_000, 10, 100, 6000)
	if err != nil || mhz != 2440 {
		t.Fatalf("ppm tuning: FREQ %d, %v", mhz, err)
	}
	wantHz := -24_400.0 / (1 + 10e-6)
	if got := cyc * 16e6; math.Abs(got-wantHz) > 0.01 {
		t.Fatalf("ppm tuning mixes %.3f Hz, want %.3f", got, wantHz)
	}
	if _, _, err := tuning(50_000_000, 16_000_000, 0, 100, 6000); err == nil {
		t.Fatal("tuning accepted 50 MHz, 50 MHz below what FREQ takes")
	}
	// Just past the end of a range: its last MHz and a mix inside the band.
	if mhz, _, err := tuning(2_600_400_000, 16_000_000, 0, 100, 2600); err != nil || mhz != 2600 {
		t.Fatalf("2600.4 MHz with FREQ up to 2600 → %d, %v", mhz, err)
	}
}

// mix moves a tone at +f to DC.
func TestMixShiftsTone(t *testing.T) {
	const n, f = 4096, 0.0371
	iq := make([]complex64, n)
	for j := range iq {
		ph := 2 * math.Pi * f * float64(j)
		iq[j] = complex(float32(math.Cos(ph)), float32(math.Sin(ph)))
	}
	mix(iq, f)
	for j, s := range iq {
		if math.Abs(float64(real(s))-1) > 1e-4 || math.Abs(float64(imag(s))) > 1e-4 {
			t.Fatalf("sample %d after the mix = %v, want 1", j, s)
		}
	}
}

func TestRemoveDC(t *testing.T) {
	iq := []complex64{complex(1.5, -0.5), complex(0.5, 0.5), complex(1, 0)}
	removeDC(iq)
	var sum complex64
	for _, s := range iq {
		sum += s
	}
	if math.Abs(float64(real(sum))) > 1e-6 || math.Abs(float64(imag(sum))) > 1e-6 {
		t.Fatalf("mean after removeDC = %v", sum)
	}
}
