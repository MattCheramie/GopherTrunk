package phase1

import (
	"bufio"
	"os"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/radio/framing"
)

// Real-air TDULC frames from the captures attached to issue #1438 (NAC
// 0xC41). The fixture holds eight back-to-back frames: three RFSS Status
// Broadcasts, then five Call Terminations addressed to FFFFFF.
const tdulcRealAirFixture = "testdata/tdulc_issue1438_run.dibits"

var (
	// LCO 0x23 RFSS Status Broadcast (TIA-102.AABF-D 7.3.16): system C48,
	// RFSS 1, site 1, channel 0x14C0.
	tdulcRealAirRFSS = [lcContentOctets]byte{0x63, 0x00, 0x1c, 0x48, 0x01, 0x01, 0x14, 0xc0, 0x70}
	// LCO 0x0F Call Termination/Cancellation (AABF-D 7.3.8), address FFFFFF.
	tdulcRealAirTerm = [lcContentOctets]byte{0x4f, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff, 0xff, 0xff}
)

func loadTDULCRealAir(t *testing.T) []uint8 {
	t.Helper()
	f, err := os.Open(tdulcRealAirFixture)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var d []uint8
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		for _, c := range line {
			if c < '0' || c > '3' {
				t.Fatalf("bad dibit %q", c)
			}
			d = append(d, uint8(c-'0'))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(d) != 8*tdulcDibitCount {
		t.Fatalf("fixture holds %d dibits, want %d", len(d), 8*tdulcDibitCount)
	}
	return d
}

// TestTDULCRealAirFrames decodes single frames cut from the capture. The
// extractor takes an LDU-length buffer and reads only the first 216 dibits,
// so each frame is padded with zeros.
func TestTDULCRealAirFrames(t *testing.T) {
	d := loadTDULCRealAir(t)
	for _, tc := range []struct {
		frame int
		want  [lcContentOctets]byte
	}{{0, tdulcRealAirRFSS}, {3, tdulcRealAirTerm}} {
		buf := make([]uint8, LDUDibitCount)
		copy(buf, d[tc.frame*tdulcDibitCount:(tc.frame+1)*tdulcDibitCount])
		ldu := framing.DibitsToBits(buf)
		if duid, err := LDUDuid(ldu); err != nil || duid != DUIDTerminatorWithLC {
			t.Fatalf("frame %d: DUID %v, %v", tc.frame, duid, err)
		}
		lcf, got, errs, err := ExtractTDULCLinkControl(ldu)
		if err != nil {
			t.Errorf("frame %d: %v", tc.frame, err)
			continue
		}
		if got != tc.want || lcf != tc.want[0] || errs != 0 {
			t.Errorf("frame %d: lcf %#x content % x, %d corrections; want % x, 0", tc.frame, lcf, got, errs, tc.want)
		}
	}
}

// TestTDULCRealAirThroughLDUAssembler feeds the back-to-back frames through
// the LDU assembler the voice chain uses (tolerance 0, the receiver's
// default) and decodes what its sink receives. The assembler hands a
// terminator over in an LDU-length window, so it emits a frame only once
// 864 dibits from its sync have arrived: here the first five.
func TestTDULCRealAirThroughLDUAssembler(t *testing.T) {
	d := loadTDULCRealAir(t)
	var got [][lcContentOctets]byte
	n := 0
	a := NewLDUAssembler(func(ldu []byte) {
		n++
		duid, err := LDUDuid(ldu)
		if err != nil || duid != DUIDTerminatorWithLC {
			t.Errorf("delivery %d: DUID %v, %v", n, duid, err)
			return
		}
		_, content, errs, err := ExtractTDULCLinkControl(ldu)
		if err != nil {
			t.Errorf("delivery %d: %v", n, err)
			return
		}
		if errs != 0 {
			t.Errorf("delivery %d: %d corrections, want 0", n, errs)
		}
		got = append(got, content)
	}, 0)
	for i := 0; i < len(d); i += 100 {
		a.Process(d[i:min(i+100, len(d))])
	}
	want := [][lcContentOctets]byte{tdulcRealAirRFSS, tdulcRealAirRFSS, tdulcRealAirRFSS, tdulcRealAirTerm, tdulcRealAirTerm}
	if n != len(want) || len(got) != len(want) {
		t.Fatalf("assembler delivered %d frames, %d decoded; want %d", n, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("TDULC %d: % x, want % x", i, got[i], want[i])
		}
	}
}
