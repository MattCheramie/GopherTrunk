package main

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
)

// threePagingChannels is an odd number of evenly spaced channels: their
// midpoint is the middle channel, which the automatic centre used to put
// exactly on the tuner's DC spike.
func threePagingChannels(serial string) config.PagingWidebandConfig {
	return config.PagingWidebandConfig{
		Serial: serial,
		Channels: []config.PagingWidebandChannel{
			{Protocol: "flex", FrequencyHz: pagingTestTxHz - 50_000},
			{Protocol: "flex", FrequencyHz: pagingTestTxHz},
			{Protocol: "flex", FrequencyHz: pagingTestTxHz + 50_000},
		},
	}
}

// TestPagingAutoCenterKeepsChannelsOffDC: the automatic centre of a
// paging.wideband group was the channels' midpoint, so three evenly spaced
// channels put the middle one on the tuner's DC spike. It is now the centre
// nearest the midpoint that keeps every channel at least pagingDCGuardHz from
// it, inside the SDR's window, with every channel kept.
func TestPagingAutoCenterKeepsChannelsOffDC(t *testing.T) {
	d := newPagingTestDaemon()
	g := d.buildWidebandPagingGroup(threePagingChannels("pager-sdr"), 480_000, slog.Default())
	if g == nil {
		t.Fatalf("group not built: %v", d.StartupWarnings())
	}
	if len(g.channels) != 3 {
		t.Fatalf("kept %d channels, want 3: %v", len(g.channels), d.StartupWarnings())
	}
	for _, ch := range g.channels {
		if math.Abs(ch.offsetHz) < pagingDCGuardHz {
			t.Errorf("channel %d Hz is %.0f Hz from the centre %d Hz, want at least %d (the DC spike)",
				ch.freq, ch.offsetHz, g.centerFreq, pagingDCGuardHz)
		}
	}
	if w := d.StartupWarnings(); len(w) != 0 {
		t.Errorf("warnings %v, want none", w)
	}
	// The nearest such centre: 80 kHz above the midpoint puts the channels
	// at -130, -80 and -30 kHz, inside the ±216 kHz window at 480 kS/s.
	if want := uint32(pagingTestTxHz + 80_000); g.centerFreq != want {
		t.Errorf("centre %d Hz, want %d", g.centerFreq, want)
	}

	// Channels already clear of the midpoint keep it: two 100 kHz apart are
	// 50 kHz from it.
	d = newPagingTestDaemon()
	two := config.PagingWidebandConfig{Serial: "pager-sdr", Channels: []config.PagingWidebandChannel{
		{Protocol: "flex", FrequencyHz: 929_612_500},
		{Protocol: "flex", FrequencyHz: 929_712_500},
	}}
	if g := d.buildWidebandPagingGroup(two, 480_000, slog.Default()); g == nil || g.centerFreq != 929_662_500 {
		t.Errorf("two channels 100 kHz apart: group %+v, want their midpoint 929662500", g)
	}

	// A window too narrow to clear them all keeps the midpoint and says so.
	d = newPagingTestDaemon()
	if g := d.buildWidebandPagingGroup(threePagingChannels("pager-sdr"), pagingTestRateHz, slog.Default()); g == nil || g.centerFreq != pagingTestTxHz {
		t.Fatalf("narrow window: group %+v, want the midpoint", g)
	}
	if w := d.StartupWarnings(); len(w) != 1 || !strings.Contains(w[0], "DC spike") {
		t.Errorf("narrow window: warnings %v, want one about the DC spike", w)
	}

	// A centre the operator put on a channel is kept, with a warning.
	d = newPagingTestDaemon()
	explicit := threePagingChannels("pager-sdr")
	explicit.CenterFreqHz = pagingTestTxHz
	if g := d.buildWidebandPagingGroup(explicit, 480_000, slog.Default()); g == nil || g.centerFreq != pagingTestTxHz {
		t.Fatalf("explicit centre: group %+v, want centre %d", g, pagingTestTxHz)
	}
	if w := d.StartupWarnings(); len(w) != 1 || !strings.Contains(w[0], "DC") {
		t.Errorf("explicit centre on a channel: warnings %v, want one about the DC spike", w)
	}
}

// TestPagingGroupDecodesTheMiddleChannelPastTheDCSpike runs the group end to
// end on an SDR whose DC spike is stronger than the pager on the middle
// channel, as a weak pager on an RTL-SDR can be. With that channel on the
// spike nothing decodes there.
func TestPagingGroupDecodesTheMiddleChannelPastTheDCSpike(t *testing.T) {
	const rate = 480_000
	dev := &pagingAirFake{serial: pagingTestSerial, rateHz: rate, txHz: pagingTestTxHz,
		syms: pagingTestFrame(t), dc: complex(0.6, 0.2)}
	d, _ := newPagingRunDaemon(t, dev, rate, rate)
	group := d.buildWidebandPagingGroup(threePagingChannels(pagingTestSerial), rate, d.log)
	if group == nil {
		t.Fatalf("group not built: %v", d.StartupWarnings())
	}
	pages := d.bus.Subscribe()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = d.runWidebandPagingGroup(ctx, *group)
	}()
	defer func() {
		cancel()
		wg.Wait()
		pages.Close()
	}()
	awaitTestPage(t, pages, 15*time.Second, "the middle channel sits on the tuner's DC spike")
}
