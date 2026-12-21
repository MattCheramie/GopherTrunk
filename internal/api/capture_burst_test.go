package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// burstCaptureServer is a capture test server whose one device is a board
// that sends IQ in bursts of 8192 samples (an ESP-SDR board).
func burstCaptureServer(t *testing.T) (string, *fakeCaptureProvider) {
	t.Helper()
	iq := make([]complex64, 4*8192)
	for i := range iq {
		iq[i] = complex(float32(i%7)/7, float32(i%3)/3)
	}
	prov := &fakeCaptureProvider{
		devices: []SpectrumDevice{{Serial: "espsdr:ttyACM0", Driver: "espsdr", BurstSamples: 8192}},
		iq:      iq,
		rate:    16_000_000,
		center:  2_440_000_000,
	}
	return newCaptureTestServer(t, prov).URL, prov
}

func postBurstJSON(t *testing.T, url, body string) (int, []byte) {
	t.Helper()
	resp, err := http.Post(url, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// TestSiglabCaptureOfBursts: a burst board records the full band only, the
// sidecar and the staged capture say how long each burst is, and the
// decoding routes refuse the capture (time is missing at every join).
func TestSiglabCaptureOfBursts(t *testing.T) {
	url, _ := burstCaptureServer(t)

	code, body := postBurstJSON(t, url+"/api/v1/siglab/capture",
		`{"serial":"espsdr:ttyACM0","seconds":2,"format":"cs16","center_hz":2440500000,"bandwidth_hz":200000}`)
	if code != http.StatusBadRequest || !strings.Contains(string(body), "bursts of 8192") {
		t.Fatalf("a slice of a burst board: %d %s", code, body)
	}

	// 600 s at 16 MS/s cs16 would be 36 GiB at the rate; the link bounds it.
	code, body = postBurstJSON(t, url+"/api/v1/siglab/capture", `{"serial":"espsdr:ttyACM0","seconds":600,"format":"cs16"}`)
	if code != http.StatusOK {
		t.Fatalf("a long full-band capture of a burst board: %d %s", code, body)
	}
	var cr captureResponse
	if err := json.Unmarshal(body, &cr); err != nil {
		t.Fatal(err)
	}
	if cr.Metadata == nil || cr.Metadata.BurstSamples != 8192 || cr.Capture.BurstSamples != 8192 {
		t.Fatalf("metadata %+v, capture %+v: want burst_samples 8192 on both", cr.Metadata, cr.Capture)
	}

	for _, route := range []string{"run", "identify", "wideband"} {
		code, body := postBurstJSON(t, url+"/api/v1/siglab/"+route,
			`{"capture_id":"`+cr.Capture.ID+`","sample_rate_hz":16000000,"protocol":"p25"}`)
		if code != http.StatusBadRequest || !strings.Contains(string(body), "bursts of 8192") {
			t.Errorf("%s on a burst capture: %d %s", route, code, body)
		}
	}
}
