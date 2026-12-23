package espsdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

// The streaming firmware takes its control requests as JSON objects in an
// HTTP POST to /api/rx and answers each with a JSON object: the board's
// status on success, {"error": "..."} with HTTP 400 on failure. The body
// must be shorter than 512 bytes.
const (
	s31APIPath      = "/api/rx"
	s31MaxBody      = 511
	s31DialTimeout  = 2 * time.Second
	s31ReplyTimeout = 5 * time.Second
	// s31MaxReply bounds what is read of a reply.
	s31MaxReply = 16 << 10
)

// The settings range the firmware takes (control.c): a whole number of MHz
// from 2150 to 2800, a gain index up to the board's gain_max, a bandwidth
// of 0 (follow the rate, at least 13 MHz) or 13 to 54 MHz in whole MHz.
const (
	S31LoMHz          = 2150
	S31HiMHz          = 2800
	s31MinBandwidthHz = 13_000_000
	s31MaxBandwidthHz = 54_000_000
)

// S31Status is the board's answer to every successful request.
type S31Status struct {
	// Product is "ESP-SDR RX".
	Product string
	// Protocol is the RX protocol, 2.
	Protocol int
	// Transport is who owns the stream: "ethernet", "usb" or "idle".
	Transport string
	// Epoch is the current acquisition's number.
	Epoch uint32
	// FrequencyHz is the tuned frequency (a whole number of MHz).
	FrequencyHz uint64
	// Rate is the sample rate in S/s.
	Rate uint32
	// DCCorrection is whether the analog DC calibration runs when
	// reception starts in manual gain.
	DCCorrection bool
	// DCBefore and DCAfter are the residual DC offsets (I, Q) the last
	// calibration measured before and after correcting, as means of the
	// 8-bit samples; DCSteps is how many correction steps it took (0: no
	// calibration ran: the AGC was on, or the correction is off).
	DCBefore, DCAfter [2]float64
	DCSteps           int
	// Gain is the manual gain index; AGC whether the PHY's AGC runs
	// instead. HasAGC is false for firmware that reports no agc field.
	Gain   int
	AGC    bool
	HasAGC bool
	// GainMax is the highest gain index.
	GainMax int
	// BandwidthHz is the bandwidth asked for (0: follow the rate) and
	// EffectiveBandwidthHz what the analog filter is set to.
	BandwidthHz          uint32
	EffectiveBandwidthHz uint32
	// CaptureOverruns, RingDrops and TransportDrops count samples the
	// board dropped since it started, by reason.
	CaptureOverruns uint64
	RingDrops       uint64
	TransportDrops  uint64
	// TimeUS is the board's clock, microseconds since boot.
	TimeUS uint64
	// IP is the board's address; EthernetMbps its link speed (0: no
	// link).
	IP           string
	EthernetMbps int
	// USBConnected is whether the board's USB port is up at high speed.
	USBConnected bool
}

// s31StatusWire is the reply as JSON. The firmware's JSON library prints
// every number as a double, so they are read as such and checked.
type s31StatusWire struct {
	Error              *string  `json:"error"`
	Product            string   `json:"product"`
	Protocol           *float64 `json:"protocol"`
	Transport          string   `json:"transport"`
	Epoch              float64  `json:"epoch"`
	Frequency          float64  `json:"frequency"`
	Rate               float64  `json:"rate"`
	DCCorrection       float64  `json:"dc_correction"`
	DCBeforeI          float64  `json:"dc_before_i"`
	DCBeforeQ          float64  `json:"dc_before_q"`
	DCAfterI           float64  `json:"dc_after_i"`
	DCAfterQ           float64  `json:"dc_after_q"`
	DCSteps            float64  `json:"dc_steps"`
	Gain               float64  `json:"gain"`
	AGC                *float64 `json:"agc"`
	GainMax            float64  `json:"gain_max"`
	Bandwidth          float64  `json:"bandwidth"`
	EffectiveBandwidth float64  `json:"effective_bandwidth"`
	CaptureOverruns    float64  `json:"capture_overruns"`
	RingDrops          float64  `json:"ring_drops"`
	TransportDrops     float64  `json:"transport_drops"`
	TimeUS             float64  `json:"time_us"`
	IP                 string   `json:"ip"`
	EthernetMbps       float64  `json:"ethernet_mbps"`
	USBConnected       bool     `json:"usb_connected"`
}

// S31Error is an error the board answered with.
type S31Error struct {
	// Op is the request's operation.
	Op string
	// Message is the board's text, e.g. "Unsupported receiver setting".
	Message string
}

func (e *S31Error) Error() string {
	return fmt.Sprintf("espsdr: the board refused %s: %s", e.Op, e.Message)
}

// s31Client talks to one board's control interface.
type s31Client struct {
	addr  netip.AddrPort // the board, IPv4
	url   string
	http  *http.Client
	reply time.Duration
}

// S31Address splits what names a board on the network (an address with an
// optional HTTP port, "http://" and a host name, or an IPv4 address) into
// the host and the HTTP port. ok is false for something that is not a
// network address: a serial port such as /dev/ttyACM0 or COM5. A host name
// needs the "http://" prefix.
func S31Address(s string) (host string, port int, ok bool) {
	s = strings.TrimSpace(s)
	explicit := false
	if rest, found := strings.CutPrefix(strings.ToLower(s), "http://"); found {
		s, explicit = s[len(s)-len(rest):], true
	}
	s = strings.TrimRight(s, "/")
	if s == "" {
		return "", 0, false
	}
	host, port = s, 80
	if h, p, err := net.SplitHostPort(s); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return "", 0, false
		}
		host, port = h, n
	}
	if explicit {
		return host, port, host != ""
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return "", 0, false
	}
	return a.String(), port, true
}

// dialS31 resolves a board's address and builds its control client.
func dialS31(ctx context.Context, address string) (*s31Client, error) {
	host, port, ok := S31Address(address)
	if !ok {
		return nil, fmt.Errorf("espsdr: %q is not a board's network address (an IPv4 address, or http:// and a host name)", address)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		ctx, cancel := context.WithTimeout(ctx, s31DialTimeout)
		defer cancel()
		ips, lerr := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
		if lerr != nil || len(ips) == 0 {
			return nil, fmt.Errorf("espsdr: resolve %s: %w", host, lerr)
		}
		ip = ips[0]
	}
	ip = ip.Unmap()
	if !ip.Is4() {
		return nil, fmt.Errorf("espsdr: %s is not an IPv4 address: the streaming firmware sends its samples over IPv4 only", ip)
	}
	ap := netip.AddrPortFrom(ip, uint16(port))
	// The board streams to the address its control request came from, so
	// the request must go over IPv4.
	dialer := &net.Dialer{Timeout: s31DialTimeout}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", addr)
		},
		MaxIdleConns:        1,
		MaxIdleConnsPerHost: 1,
		IdleConnTimeout:     30 * time.Second,
		DisableCompression:  true,
		Proxy:               nil,
	}
	return &s31Client{
		addr:  ap,
		url:   "http://" + ap.String() + s31APIPath,
		http:  &http.Client{Transport: tr},
		reply: s31ReplyTimeout,
	}, nil
}

// close drops the client's idle connection.
func (c *s31Client) close() {
	if t, ok := c.http.Transport.(*http.Transport); ok {
		t.CloseIdleConnections()
	}
}

// request sends one operation with its fields and returns the status the
// board answered with.
func (c *s31Client) request(ctx context.Context, op string, fields map[string]uint64) (S31Status, error) {
	body := map[string]any{"op": op}
	for k, v := range fields {
		body[k] = v
	}
	data, err := json.Marshal(body)
	if err != nil {
		return S31Status{}, err
	}
	if len(data) > s31MaxBody {
		return S31Status{}, fmt.Errorf("espsdr: %s request of %d bytes is longer than the board takes", op, len(data))
	}
	ctx, cancel := context.WithTimeout(ctx, c.reply)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(data))
	if err != nil {
		return S31Status{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return S31Status{}, fmt.Errorf("espsdr: %s to the board at %s: %w", op, c.addr, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, s31MaxReply))
	if err != nil {
		return S31Status{}, fmt.Errorf("espsdr: read the board's answer to %s: %w", op, err)
	}
	var w s31StatusWire
	if jerr := json.Unmarshal(raw, &w); jerr != nil {
		if resp.StatusCode != http.StatusOK {
			// "Invalid request size" comes back as plain text.
			return S31Status{}, &S31Error{Op: op, Message: fmt.Sprintf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))}
		}
		return S31Status{}, fmt.Errorf("espsdr: the board at %s answered %s with something that is not JSON: is it running the esp32s31-stream firmware? (%v)", c.addr, op, jerr)
	}
	if w.Error != nil {
		return S31Status{}, &S31Error{Op: op, Message: *w.Error}
	}
	if resp.StatusCode != http.StatusOK {
		return S31Status{}, &S31Error{Op: op, Message: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	}
	return w.status(c.addr)
}

func (w *s31StatusWire) status(addr netip.AddrPort) (S31Status, error) {
	if w.Protocol == nil || w.Product == "" {
		return S31Status{}, fmt.Errorf("espsdr: the board at %s did not answer like the ESP32-S31 streaming firmware (no product or protocol)", addr)
	}
	if *w.Protocol != 2 {
		return S31Status{}, fmt.Errorf("espsdr: the board at %s speaks RX protocol %g; GopherTrunk speaks protocol 2 (the esp32s31-stream firmware)", addr, *w.Protocol)
	}
	whole := func(v float64) bool { return v >= 0 && v == math.Trunc(v) && v < 1<<53 }
	for _, v := range []float64{w.Epoch, w.Frequency, w.Rate, w.Gain, w.GainMax, w.Bandwidth, w.EffectiveBandwidth} {
		if !whole(v) {
			return S31Status{}, fmt.Errorf("espsdr: the board at %s answered with a setting that is not a whole number (%g)", addr, v)
		}
	}
	s := S31Status{
		Product:              w.Product,
		Protocol:             int(*w.Protocol),
		Transport:            w.Transport,
		Epoch:                uint32(w.Epoch),
		FrequencyHz:          uint64(w.Frequency),
		Rate:                 uint32(w.Rate),
		DCCorrection:         w.DCCorrection != 0,
		DCBefore:             [2]float64{w.DCBeforeI, w.DCBeforeQ},
		DCAfter:              [2]float64{w.DCAfterI, w.DCAfterQ},
		DCSteps:              int(max(0, w.DCSteps)),
		Gain:                 int(w.Gain),
		GainMax:              int(w.GainMax),
		BandwidthHz:          uint32(w.Bandwidth),
		EffectiveBandwidthHz: uint32(w.EffectiveBandwidth),
		CaptureOverruns:      uint64(max(0, w.CaptureOverruns)),
		RingDrops:            uint64(max(0, w.RingDrops)),
		TransportDrops:       uint64(max(0, w.TransportDrops)),
		TimeUS:               uint64(max(0, w.TimeUS)),
		IP:                   w.IP,
		EthernetMbps:         int(max(0, w.EthernetMbps)),
		USBConnected:         w.USBConnected,
	}
	if w.AGC != nil {
		s.AGC, s.HasAGC = *w.AGC != 0, true
	}
	return s, nil
}

// isS31Error reports whether err is the board refusing with message.
func isS31Error(err error, message string) bool {
	var e *S31Error
	return errors.As(err, &e) && e.Message == message
}
