package hunt

import (
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/siglab"
)

// TestAccumulateKeepsNeighboursWithoutRFSSOrSite covers the protocols whose
// adjacent sites carry no RFSS or site number. A DMR Tier III neighbour is
// named by its 14-bit System Identity Code, a Motorola one only by its
// control channel. The hunt merged neighbours by (RFSS, site), which is
// (0, 0) for every one of them, so the first neighbour stood for the whole
// list and the rest were dropped.
func TestAccumulateKeepsNeighboursWithoutRFSSOrSite(t *testing.T) {
	cases := []struct {
		name      string
		protocol  string
		neighbors []siglab.NeighborRef
		want      int
	}{
		{name: "dmr tier iii", protocol: "dmr-tier3", neighbors: []siglab.NeighborRef{
			{SystemID: 0x1005, ChannelNumber: 12, FrequencyHz: 452_100_000},
			{SystemID: 0x1006, ChannelNumber: 14, FrequencyHz: 452_150_000},
			{SystemID: 0x1007, ChannelNumber: 16},
		}, want: 3},
		{name: "motorola", protocol: "motorola", neighbors: []siglab.NeighborRef{
			{ChannelNumber: 0x2A1, FrequencyHz: 856_237_500},
			{ChannelNumber: 0x2B3, FrequencyHz: 857_687_500},
		}, want: 2},
		// The same neighbour advertised again is still one neighbour, and a
		// frequency learned later fills the first sighting in.
		{name: "same tier iii neighbour twice", protocol: "dmr-tier3", neighbors: []siglab.NeighborRef{
			{SystemID: 0x1005, ChannelNumber: 12},
			{SystemID: 0x1005, ChannelNumber: 12, FrequencyHz: 452_100_000},
		}, want: 1},
		{name: "same motorola neighbour twice", protocol: "motorola", neighbors: []siglab.NeighborRef{
			{ChannelNumber: 0x2A1},
			{ChannelNumber: 0x2A1, FrequencyHz: 856_237_500},
		}, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sys := &DiscoveredSystem{}
			r := fakeResult(452_000_000, nil, 1000)
			r.Topology = &siglab.TopologySnapshot{SystemID: 0x1004, Neighbors: tc.neighbors}
			Accumulate(sys, Observation{Protocol: tc.protocol, Confidence: 0.9, Result: r})
			sys.sortAll()
			if len(sys.Sites) != 1 {
				t.Fatalf("len(Sites) = %d, want 1", len(sys.Sites))
			}
			nb := sys.Sites[0].Neighbors
			if len(nb) != tc.want {
				t.Fatalf("neighbors = %+v, want %d", nb, tc.want)
			}
			if tc.want == 1 && nb[0].FrequencyHz == 0 {
				t.Errorf("the later sighting's frequency was not filled in: %+v", nb[0])
			}
		})
	}
}

// TestAccumulateP25NeighbourStillKeyedBySite pins the old rule where it is
// right: a P25 neighbour is named by its RFSS and site, so a second
// broadcast of the same site with another channel does not add a row.
func TestAccumulateP25NeighbourStillKeyedBySite(t *testing.T) {
	sys := &DiscoveredSystem{}
	r := fakeResult(851_012_500, map[string]any{"NAC": uint16(0x293)}, 1000)
	r.Topology = &siglab.TopologySnapshot{RFSS: 1, Site: 2, Neighbors: []siglab.NeighborRef{
		{RFSS: 1, Site: 3, ChannelID: 1, ChannelNumber: 10},
		{RFSS: 1, Site: 3, ChannelID: 1, ChannelNumber: 20},
	}}
	Accumulate(sys, Observation{Protocol: "p25", Confidence: 0.9, Result: r})
	if nb := sys.Sites[0].Neighbors; len(nb) != 1 || nb[0].ChannelNumber != 10 {
		t.Fatalf("neighbors = %+v, want the one site with its first channel", nb)
	}
}

// TestExportNamesNeighboursWithoutRFSSOrSite: the RadioReference-style
// export wrote "RFSS 0/Site 0" for a neighbour that has neither. It now
// names a Tier III neighbour by its identity and a Motorola one by its
// channel.
func TestExportNamesNeighboursWithoutRFSSOrSite(t *testing.T) {
	cases := []struct {
		n    NeighborRef
		want string
	}{
		{NeighborRef{RFSS: 1, Site: 3, FrequencyHz: 851_500_000}, "RFSS 1/Site 3 @ 851.5"},
		{NeighborRef{SystemID: 0x1005, ChannelNumber: 12, FrequencyHz: 452_100_000}, "System ID 0x1005 @ 452.1"},
		{NeighborRef{ChannelNumber: 0x2A1, FrequencyHz: 856_237_500}, "Channel 673 @ 856.2375"},
		{NeighborRef{ChannelNumber: 0x2A1}, "Channel 673"},
	}
	for _, tc := range cases {
		got := neighbourLabel(tc.n)
		if !strings.HasPrefix(got, tc.want) {
			t.Errorf("neighbourLabel(%+v) = %q, want prefix %q", tc.n, got, tc.want)
		}
	}
}
