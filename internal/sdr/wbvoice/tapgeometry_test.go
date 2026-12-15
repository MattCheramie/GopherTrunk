package wbvoice

import (
	"io"
	"log/slog"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/sdr/iqtap"
)

// TapGeometry is what a per-call voice diagnostic record (#1438) shows for a
// wideband voice tap: the physical SDR it carves, that SDR's centre, the
// granted channel, the DDC offset between them and the rates either side.
func TestTapGeometryReportsTheTunedChannel(t *testing.T) {
	broker := iqtap.New(newFakeDevice(), 0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	v, err := New(Options{
		Serial: "tap-0", Broker: broker,
		WidebandCenterHz: 851_500_000, SDRSampleRateHz: 2_400_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	g := v.TapGeometry()
	if g.PhysicalSerial != "FAKE" || g.PhysicalCenterHz != 851_500_000 || g.InRateHz != 2_400_000 {
		t.Errorf("untuned geometry = %+v", g)
	}
	if g.TargetHz != 0 || g.OffsetHz != 0 {
		t.Errorf("untuned tap reports target %d offset %v, want 0 / 0", g.TargetHz, g.OffsetHz)
	}

	if err := v.SetCenterFreq(851_012_500); err != nil {
		t.Fatal(err)
	}
	g = v.TapGeometry()
	if g.TargetHz != 851_012_500 {
		t.Errorf("target = %d, want 851012500", g.TargetHz)
	}
	if g.OffsetHz != -487_500 {
		t.Errorf("offset = %v, want -487500", g.OffsetHz)
	}
	if g.OutRateHz != v.SampleRateExactHz() || g.OutRateHz <= 0 {
		t.Errorf("out rate = %v, SampleRateExactHz = %v", g.OutRateHz, v.SampleRateExactHz())
	}
}
