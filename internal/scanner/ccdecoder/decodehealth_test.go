package ccdecoder

import "testing"

// TestBucketErrorRate pins the shared clean/fair/marginal/poor thresholds the
// live signal-quality indicator uses for both P25 (TSBK) and TETRA (BSCH) error
// rates, at #1603's literal boundaries (not the constants, so a test cannot
// follow a constant that moves).
func TestBucketErrorRate(t *testing.T) {
	for _, c := range decodeQualityBoundaries {
		if got := bucketErrorRate(c.rate); got != c.want {
			t.Errorf("bucketErrorRate(%.2f) = %q, want %q", c.rate, got, c.want)
		}
	}
}

// decodeQualityBoundaries is #1603's table: clean ≤ 1 %, fair ≤ 10 %,
// marginal ≤ 25 %, poor above. internal/api and widebandt2 hold their copies
// of the thresholds to the same table.
var decodeQualityBoundaries = []struct {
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
