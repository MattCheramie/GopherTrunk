package api

import "testing"

// TestDecodeQualityBoundaries pins /api/v1/sites' control_channel_decode_quality
// to #1603's literal boundaries: clean ≤ 1 %, fair ≤ 10 %, marginal ≤ 25 %, poor
// above. ccdecoder (bucketErrorRate) and widebandt2 (bucketFrameErrors) hold
// their copies to the same table, so a site reads the same in /api/v1/sites
// and /api/v1/scanner.
func TestDecodeQualityBoundaries(t *testing.T) {
	cases := []struct {
		rate float64
		want string
	}{
		{0, "clean"},
		{1.0, "clean"},
		{1.01, "fair"},
		{6, "fair"},
		{10.0, "fair"},
		{10.01, "marginal"},
		{20, "marginal"},
		{25.0, "marginal"},
		{25.01, "poor"},
		{44, "poor"},
		{100, "poor"},
	}
	for _, c := range cases {
		if got := decodeQuality(c.rate); got != c.want {
			t.Errorf("decodeQuality(%.2f) = %q, want %q", c.rate, got, c.want)
		}
	}
}
