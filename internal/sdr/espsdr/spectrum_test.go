package espsdr

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"slices"
	"strings"
	"testing"
)

// TestParseSpectrumInfo: six-field profiles, five-field ones that take the
// top-level continuous flag, a boolean sixth field, and the replies that
// are refused.
func TestParseSpectrumInfo(t *testing.T) {
	// The upstream document's own example.
	info, err := ParseSpectrumInfo(`SPECINFO {"continuous":false,"transports":["USB","UART"],"profiles":[[80000000,0,256,1,1,1],[80000000,0,512,1,1,0]]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []SpectrumProfile{
		{RateHz: 80_000_000, RateCode: 0, Bins: 256, Stride: 1, UnitsPerFrame: 1, Continuous: true},
		{RateHz: 80_000_000, RateCode: 0, Bins: 512, Stride: 1, UnitsPerFrame: 1, Continuous: false},
	}
	if !slices.Equal(info.Profiles, want) || !slices.Equal(info.Transports, []string{"USB", "UART"}) {
		t.Fatalf("parsed %+v", info)
	}
	if got := info.Sizes(80_000_000); !slices.Equal(got, []int{256, 512}) {
		t.Errorf("Sizes = %v", got)
	}
	if got := info.Sizes(40_000_000); got != nil {
		t.Errorf("Sizes at a rate with no profile = %v", got)
	}

	// Five fields: continuous from the top level. The H2's 32 MHz / 3.
	info, err = ParseSpectrumInfo(`SPECINFO {"continuous":true,"transports":["USB"],"profiles":[[10666667,8,1024,1,1]]}`)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := info.Profile(10_666_667, 1024); !ok || !p.Continuous || p.RateCode != 8 {
		t.Errorf("five-field profile = %+v, %v", p, ok)
	}

	// A sixth field written as a boolean.
	info, err = ParseSpectrumInfo(`SPECINFO {"continuous":false,"profiles":[[16000000,6,256,1,1,true]]}`)
	if err != nil || !info.Profiles[0].Continuous {
		t.Errorf("boolean sixth field: %+v, %v", info, err)
	}

	for _, bad := range []string{
		`SPECINFOX {}`,
		`SPECINFO {"profiles":[[80000000,0,300,1,1]]}`,   // not a power of two
		`SPECINFO {"profiles":[[80000000,0,256,1]]}`,     // four fields
		`SPECINFO {"profiles":[[0,0,256,1,1]]}`,          // no rate
		`SPECINFO {"profiles":[[80000000,0,256,1,1.5]]}`, // not a count
		`SPECINFO {"profiles":[["fast",0,256,1,1]]}`,
		`SPECINFO not json`,
	} {
		if _, err := ParseSpectrumInfo(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

// spc1 builds an SPC1 frame the way the firmware's pack_spectrum lays it
// out (docs/spectrum.md upstream): an encoder of its own, sharing nothing
// with the decoder.
func spc1(seq uint32, codes []byte, ffts uint16, flags byte) []byte {
	n := len(codes)
	f := make([]byte, 28, 28+n+4)
	copy(f, "SPC1")
	binary.LittleEndian.PutUint32(f[4:], seq)
	binary.LittleEndian.PutUint64(f[8:], uint64(seq)*uint64(n)*uint64(ffts))
	binary.LittleEndian.PutUint32(f[16:], uint32(n)*uint32(ffts))
	binary.LittleEndian.PutUint16(f[20:], ffts)
	f[22] = flags
	f[23] = 0x2a
	binary.LittleEndian.PutUint16(f[24:], 3)
	f[26] = byte(math.Log2(float64(n)))
	f[27] = 2
	f = append(f, codes...)
	return binary.LittleEndian.AppendUint32(f, crc32.ChecksumIEEE(f))
}

func sps1() []byte {
	b := make([]byte, 36)
	copy(b, "SPS1")
	binary.LittleEndian.PutUint16(b[4:], 812)
	binary.LittleEndian.PutUint16(b[6:], 455)
	binary.LittleEndian.PutUint16(b[8:], 1000)
	binary.LittleEndian.PutUint16(b[10:], 3)
	binary.LittleEndian.PutUint32(b[32:], 61000)
	return binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
}

func ramp(n int) []byte {
	c := make([]byte, n)
	for i := range c {
		c[i] = byte(i)
	}
	return c
}

// TestSpectrumDecoder: frames, statistics and the end report come out of
// a stream fed in any pieces; damaged records and noise between them are
// skipped; a frame cut short by the end report counts as an error and does
// not swallow the report.
func TestSpectrumDecoder(t *testing.T) {
	const n = 256
	end := []byte("SPECEND 0 0 12 3072 50000 0 0 3 0 0 12 1\n")
	bad := spc1(9, ramp(n), 1, 0)
	bad[40] ^= 0xff // the CRC no longer matches
	stream := slices.Concat(
		[]byte("\x00junk"),
		spc1(0, ramp(n), 4, SpectrumGaps),
		sps1(),
		bad,
		spc1(1, ramp(n), 4, 0),
		[]byte("SPECIAL\n"), // starts like an end report, is not one
		spc1(2, ramp(n), 4, SpectrumMaxHold),
		end,
		[]byte("after the end"),
	)
	for _, piece := range []int{1, 7, 300, len(stream)} {
		t.Run(fmt.Sprintf("pieces of %d", piece), func(t *testing.T) {
			d := newSpectrumDecoder(n)
			var frames []SpectrumFrame
			var stats []SpectrumStats
			var ends []SpectrumEnd
			for i := 0; i < len(stream); i += piece {
				for _, ev := range d.feed(stream[i:min(i+piece, len(stream))]) {
					switch {
					case ev.frame != nil:
						frames = append(frames, *ev.frame)
					case ev.stats != nil:
						stats = append(stats, *ev.stats)
					case ev.end != nil:
						ends = append(ends, *ev.end)
					}
				}
				if len(ends) > 0 {
					break
				}
			}
			if len(frames) != 3 || frames[0].Seq != 0 || frames[1].Seq != 1 || frames[2].Seq != 2 {
				t.Fatalf("frames %+v", frames)
			}
			f := frames[0]
			if f.FFTs != 4 || f.Flags != SpectrumGaps || f.Gain != 0x2a || f.Drops != 3 || f.Samples != 4*n || !bytes.Equal(f.Codes, ramp(n)) {
				t.Errorf("frame 0 = %+v", f)
			}
			if frames[2].Flags != SpectrumMaxHold || frames[1].FirstSample != 4*n {
				t.Errorf("frames 1, 2 = %+v %+v", frames[1], frames[2])
			}
			if len(stats) != 1 || stats[0].Core0Load != 81.2 || stats[0].Core1Load != 45.5 || stats[0].Coverage != 100 || stats[0].FFTsPerSecond != 61000 {
				t.Errorf("stats %+v", stats)
			}
			if len(ends) != 1 || ends[0].Status != 0 || !ends[0].StoppedByHost() || ends[0].Fields[7] != 3 || ends[0].Fields[10] != 12 {
				t.Errorf("end %+v", ends)
			}
			if d.crcErrors != 1 {
				t.Errorf("crcErrors = %d, want 1 (the damaged frame)", d.crcErrors)
			}
		})
	}

	// A frame cut short by the end report.
	d := newSpectrumDecoder(n)
	cut := spc1(5, ramp(n), 1, 0)[:100]
	evs := d.feed(slices.Concat(cut, []byte("SPECEND 7 0 1 256 9 0 0 1 0 0 1 0\n")))
	if len(evs) != 1 || evs[0].end == nil || evs[0].end.Status != 7 || evs[0].end.StoppedByHost() {
		t.Fatalf("events %+v", evs)
	}
	if d.crcErrors != 1 {
		t.Errorf("crcErrors = %d, want 1 (the cut frame)", d.crcErrors)
	}

	// A frame for another size is not one of this run's.
	d = newSpectrumDecoder(512)
	if evs := d.feed(slices.Concat(spc1(0, ramp(256), 1, 0), []byte("SPECEND 0 0 0 0 0 0 0 0 0 0 0 1\n"))); len(evs) != 1 || evs[0].end == nil {
		t.Errorf("a 256-bin frame decoded in a 512-bin run: %+v", evs)
	}
}

// TestSpectrumFramePowerDB: the mapping from the board's bins to the
// Spectrum view's: the board's Q is the host's -Q, so host bin k is board
// bin -k, and DC goes to the middle; a full-scale tone's code (the
// firmware's 20·log10 of |X|², |X| = 16384) reads as spectrum.PowerDB reads
// a unit tone, about -1.76 dB.
func TestSpectrumFramePowerDB(t *testing.T) {
	const n = 8
	codes := []byte{10, 11, 12, 13, 14, 15, 16, 17} // board bin k = 10+k
	f := SpectrumFrame{Codes: codes}
	dst := make([]float32, n)
	f.PowerDB(dst)
	// dst[j] holds host bin j-n/2 = board bin n/2-j.
	for j := range n {
		want := float64(codes[(n/2-j+n)%n])/2 + spectrumDBOffset
		if math.Abs(float64(dst[j])-want) > 1e-4 {
			t.Errorf("dst[%d] = %v, want %v", j, dst[j], want)
		}
	}
	if dst[n/2] != float32(10.0/2+spectrumDBOffset) {
		t.Errorf("DC is not in the middle: %v", dst)
	}
	// Board bin 1 (just above DC as the board sees it) is the host's bin -1.
	if dst[n/2-1] != float32(11.0/2+spectrumDBOffset) {
		t.Errorf("board bin 1 at host index %d: %v", n/2-1, dst)
	}
	fullScale := 20 * math.Log10(16384*16384)
	if got := fullScale/2 + spectrumDBOffset; math.Abs(got-10*math.Log10(2.0/3)) > 0.01 {
		t.Errorf("a full-scale tone reads %.3f dB, want %.3f", got, 10*math.Log10(2.0/3))
	}
}

// TestSpectrumStartReply: the reply to SPEC must name the size and rate
// asked for.
func TestSpectrumStartReply(t *testing.T) {
	if mhz, err := parseSpectrumStart("SPEC 1024 16000000 1024 2440", 1024, 16_000_000); err != nil || mhz != 2440 {
		t.Errorf("good reply: %d, %v", mhz, err)
	}
	for _, line := range []string{
		"SPEC 512 16000000 512 2440",   // another size
		"SPEC 1024 40000000 1024 2440", // another rate
		"SPEC 1024 16000000 2440",      // four fields
		"ERR spec_args",
	} {
		if _, err := parseSpectrumStart(line, 1024, 16_000_000); err == nil || !strings.Contains(err.Error(), "SPEC") {
			t.Errorf("%q accepted (%v)", line, err)
		}
	}
}

// TestSpectrumAverager: frames average in power, weighted by their FFTs,
// and come out laid out as PowerDB lays out one frame; a retune starts the
// average again.
func TestSpectrumAverager(t *testing.T) {
	const n = 4
	f1 := SpectrumFrame{Codes: []byte{100, 0, 60, 40}, FFTs: 1, CenterHz: 2440e6, SampleRateHz: 16e6}
	f3 := SpectrumFrame{Codes: []byte{80, 0, 60, 40}, FFTs: 3, CenterHz: 2440e6, SampleRateHz: 16e6}
	var a SpectrumAverager
	a.Add(f1)
	a.Add(f3)
	if a.FFTs() != 4 {
		t.Fatalf("FFTs = %d", a.FFTs())
	}
	got := make([]float32, n)
	if c, r, _ := a.Emit(got); c != 2440e6 || r != 16e6 {
		t.Errorf("Emit stamped %d Hz, %d S/s", c, r)
	}
	// Board bin 0 (DC, host index 2): (10^5 + 3·10^4) / 4 in |X|².
	dc := 10*math.Log10((1e5+3e4)/4) + spectrumDBOffset
	if math.Abs(float64(got[2])-dc) > 1e-3 {
		t.Errorf("DC = %v, want %v", got[2], dc)
	}
	// Frames that agree average to what one of them reads.
	one := make([]float32, n)
	SpectrumFrame{Codes: []byte{0, 0, 60, 40}}.PowerDB(one)
	for _, j := range []int{0, 3} {
		if math.Abs(float64(got[j]-one[j])) > 1e-3 {
			t.Errorf("bin %d: %v, one frame reads %v", j, got[j], one[j])
		}
	}
	if a.FFTs() != 0 {
		t.Error("Emit did not start a new average")
	}
	// A frame at another LO replaces the average.
	a.Add(f1)
	a.Add(SpectrumFrame{Codes: []byte{20, 20, 20, 20}, FFTs: 1, CenterHz: 2450e6, SampleRateHz: 16e6})
	if c, _, _ := a.Emit(got); c != 2450e6 || a.FFTs() != 0 || math.Abs(float64(got[2])-(10+spectrumDBOffset)) > 1e-3 {
		t.Errorf("after a retune: %d Hz, DC %v", c, got[2])
	}
}
