package api

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	apiv1 "github.com/MattCheramie/GopherTrunk/internal/api/pb/v1"
	"github.com/MattCheramie/GopherTrunk/internal/events"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// AudioPublisher is the runtime fan-out point between the per-call
// composer (which produces PCM) and any number of gRPC StreamAudio
// subscribers (which consume frames over the wire). It satisfies the
// same WritePCM contract the recorder + player + tone-out detector
// implement, so the daemon drops it straight into the existing
// composer.PCMSink fan-out.
//
// The publisher subscribes to the events bus at construction time to
// keep a per-device-serial Grant map alive — that's how the published
// AudioFrame can carry talkgroup / system context the subscriber
// filters against. Slow subscribers don't block fast ones (or the
// composer): each subscriber has a bounded channel and we drop on
// full, counting the loss for visibility.
//
// Lifecycle: NewAudioPublisher → Run (subscribes + drains bus until
// ctx cancels) → Close (releases bus subscription). The daemon
// spawns Run on a goroutine like every other long-lived component.
type AudioPublisher struct {
	log *slog.Logger

	bus    *events.Bus
	busSub *events.Subscription

	mu     sync.RWMutex
	subs   map[*audioSubscriber]struct{}
	grants map[string]trunking.Grant // by device serial

	dropped atomic.Uint64

	// received counts every PCM sample handed to WritePCM /
	// WritePCMForCall, and lastPCM (unix nanoseconds) is when the last
	// one arrived. Both are stamped BEFORE the subscriber and stale-call
	// checks, so they answer "has decoded audio ever reached the live
	// path?" even while nothing is listening — the question an operator
	// with a silent web player and an empty recordings folder needs
	// answered first (#1351: no call was being decoded at all, and
	// nothing said so).
	received atomic.Uint64
	lastPCM  atomic.Int64

	// sampleRate labels every PCM frame (0 = 8000). The daemon sets it to
	// the live stream's rate and converts every feed into it (#1242).
	sampleRate atomic.Uint32

	runDone   chan struct{}
	closeOnce sync.Once
}

// audioSubChanCap bounds each subscriber's frame channel. The HTTP/gRPC
// stream handler drains it to the wire; when a network write stalls
// (slow client, proxy buffer flush) the publisher's WritePCM drops on
// full rather than blocking the composer. 256 frames (a few seconds of
// slack at typical chunk sizes) rides out transient stalls without
// permanently losing audio, while drop-on-full still protects the
// daemon from a genuinely dead consumer pinning memory. The frames are
// pointers to small structs, so the memory cost is trivial.
const audioSubChanCap = 256

// AudioSubFilter is what callers pass to Subscribe to scope the
// frames they receive. Empty fields match everything.
type AudioSubFilter struct {
	DeviceSerials []string
	TalkgroupIDs  []uint32
	// Systems limits the stream to calls of these trunking systems (the
	// grant's System). Talkgroup numbers are per system (issue #1510): a
	// subscriber who wants talkgroup 100 of one system names the system
	// too, or it hears talkgroup 100 of every system.
	Systems []string
	// IncludeRaw mirrors the proto flag and is purely additive: false
	// (the default, and what the WebUI sends) means PCM only; true means
	// PCM *and* the verbatim un-decoded vocoder frames (IMBE / AMBE+2)
	// the recorder's raw tap forwards via WriteRawFrame. Existing PCM-only
	// callers are unaffected — raw frames are fanned solely to subscribers
	// that opted in here.
	IncludeRaw bool
}

// audioSubscriber is one wire-side stream. The publisher writes
// frames into the bounded channel; StreamAudio reads them out and
// writes to the gRPC stream. cancel signals the publisher's hot
// loop to drop this subscriber if the gRPC stream closes mid-flight.
type audioSubscriber struct {
	filter AudioSubFilter
	ch     chan *apiv1.AudioFrame
	// dropped counts samples lost on this subscriber alone (per-
	// channel insight that lets clients tell whether they fell
	// behind vs. the publisher being slow).
	dropped atomic.Uint64
	// loggedFan / loggedFull gate one-shot diagnostics so a hot
	// WritePCM loop logs at most once per subscriber for "first
	// frame delivered" and "channel full, dropping" — enough to
	// confirm from the logs whether live audio is flowing without
	// spamming every chunk.
	loggedFan  atomic.Bool
	loggedFull atomic.Bool
}

// NewAudioPublisher constructs a publisher backed by the supplied
// bus. The bus subscription happens at construction time so callers
// can publish CallStart events before Run begins without losing them.
func NewAudioPublisher(bus *events.Bus, log *slog.Logger) (*AudioPublisher, error) {
	if bus == nil {
		return nil, errors.New("audio: events.Bus is required")
	}
	if log == nil {
		log = slog.Default()
	}
	return &AudioPublisher{
		log:     log,
		bus:     bus,
		busSub:  bus.Subscribe(),
		subs:    make(map[*audioSubscriber]struct{}),
		grants:  make(map[string]trunking.Grant),
		runDone: make(chan struct{}),
	}, nil
}

// SetSampleRate sets the rate PCM frames are labelled with. Every writer
// must already deliver PCM at this rate; the daemon resamples the analog and
// decoded-digital feeds into it.
func (p *AudioPublisher) SetSampleRate(hz uint32) { p.sampleRate.Store(hz) }

// SampleRate is the rate PCM frames are labelled with (default 8000).
func (p *AudioPublisher) SampleRate() uint32 {
	if hz := p.sampleRate.Load(); hz > 0 {
		return hz
	}
	return 8000
}

// Run drains bus events until ctx cancels, maintaining the per-
// device-serial Grant map that WritePCM consults. Returns ctx.Err()
// on shutdown.
func (p *AudioPublisher) Run(ctx context.Context) error {
	defer close(p.runDone)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-p.busSub.C:
			if !ok {
				return nil
			}
			switch ev.Kind {
			case events.KindCallStart:
				cs, ok := ev.Payload.(trunking.CallStart)
				if !ok {
					continue
				}
				p.mu.Lock()
				p.grants[cs.DeviceSerial] = cs.Grant
				p.mu.Unlock()
			case events.KindCallEnd:
				ce, ok := ev.Payload.(trunking.CallEnd)
				if !ok {
					continue
				}
				p.mu.Lock()
				delete(p.grants, ce.DeviceSerial)
				p.mu.Unlock()
			}
		}
	}
}

// Close releases the bus subscription. Safe to call multiple times.
func (p *AudioPublisher) Close() error {
	p.closeOnce.Do(func() {
		if p.busSub != nil {
			p.busSub.Close()
		}
	})
	return nil
}

// Stats reports cumulative publisher counters. Useful for the
// /metrics surface and for diagnosing slow consumers.
type AudioPublisherStats struct {
	Subscribers   int
	DroppedTotal  uint64
	TrackedGrants int
	// SamplesTotal is the number of PCM samples the decode path has
	// handed the publisher since start-up, whether or not anyone was
	// subscribed. Zero means no voice has been decoded at all.
	SamplesTotal uint64
	// LastPCMAt is when the most recent PCM arrived; the zero time when
	// SamplesTotal is 0.
	LastPCMAt time.Time
}

func (p *AudioPublisher) Stats() AudioPublisherStats {
	p.mu.RLock()
	defer p.mu.RUnlock()
	st := AudioPublisherStats{
		Subscribers:   len(p.subs),
		DroppedTotal:  p.dropped.Load(),
		TrackedGrants: len(p.grants),
		SamplesTotal:  p.received.Load(),
	}
	if ns := p.lastPCM.Load(); ns != 0 {
		st.LastPCMAt = time.Unix(0, ns).UTC()
	}
	return st
}

// WritePCM satisfies composer.PCMSink. It fans live PCM to every
// subscriber whose filter matches, INDEPENDENT of whether a CallStart
// grant has been observed for this device.
//
// The grant cache is fed by the publisher's own events-bus
// subscription, which the bus can drop under load (full channel) — and
// on a busy control channel with multiple voice taps that happens often
// enough that gating audio on it left the WebUI live stream silent
// while disk recordings (a separate, grant-free PCM sink) kept working
// (issue #598). Neither stream consumer reads the frame's Grant for its
// payload: the HTTP handler writes raw PCM samples and gRPC StreamAudio
// forwards the frame verbatim. So when the grant is unknown we still
// emit the PCM with a zero Grant. Unfiltered and device-serial-only
// subscribers receive it; only talkgroup-filtered subscribers are
// skipped, since their predicate can't be evaluated without a known
// GroupID and we must not leak another talkgroup's audio to them.
//
// The frame is built lazily on the first matching subscriber so the
// no-subscriber and no-match paths stay allocation-free.
func (p *AudioPublisher) WritePCM(deviceSerial string, samples []int16) error {
	return p.writePCM(deviceSerial, 0, samples)
}

// WritePCMForCall is WritePCM plus the CallID the PCM was decoded for. It
// satisfies voice.DecodedPCMCallSink so the recorder's decoded-audio tap can
// fence a stale frame from the call that previously held a reused voice-tap
// serial: when the live grant for the serial has already flipped to a newer
// call (its CallStart updated p.grants), PCM still draining from the older call
// would otherwise be fanned out labelled with — and leaked to subscribers
// filtered on — the new call's talkgroup. Dropping the mismatched frame closes
// that cross-call audio-bleed window. A zero CallID on either side matches
// (un-stamped / synthetic / analog calls), preserving WritePCM's behaviour.
func (p *AudioPublisher) WritePCMForCall(deviceSerial string, callID uint64, samples []int16) error {
	return p.writePCM(deviceSerial, callID, samples)
}

func (p *AudioPublisher) writePCM(deviceSerial string, callID uint64, samples []int16) error {
	if p == nil || len(samples) == 0 {
		return nil
	}
	p.received.Add(uint64(len(samples)))
	p.lastPCM.Store(time.Now().UnixNano())
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.subs) == 0 {
		return nil
	}
	grant, haveGrant := p.grants[deviceSerial]
	// Cross-call fence: this PCM belongs to callID, but the serial's live
	// grant has moved on to a different call. Drop rather than mislabel the
	// old call's tail as the new call's audio.
	if haveGrant && callID != 0 && grant.CallID != 0 && callID != grant.CallID {
		return nil
	}

	var frame *apiv1.AudioFrame // built on first match
	for sub := range p.subs {
		// A talkgroup filter needs a known GroupID to evaluate;
		// without a grant we can't prove a match, so skip rather than
		// risk leaking unrelated audio.
		if sub.filter.needsGrant() && !haveGrant {
			continue
		}
		if !sub.filter.matches(deviceSerial, grant.System, grant.GroupID) {
			continue
		}
		if frame == nil {
			frame = buildPCMFrame(grant, deviceSerial, samples, p.SampleRate())
		}
		select {
		case sub.ch <- frame:
			p.markFanned(sub)
		default:
			sub.dropped.Add(uint64(len(samples)))
			p.dropped.Add(uint64(len(samples)))
			p.markChannelFull(sub)
		}
	}
	return nil
}

// WriteRawFrame fans a verbatim, un-decoded vocoder frame (IMBE / AMBE+2) to
// subscribers that asked for raw bytes (filter.IncludeRaw). It satisfies
// voice.RawFrameSink so the recorder's raw tap can stream the same bytes it
// writes to the .raw sidecar. vocoder is the codec name that produced the
// session (may be empty for protocols with no in-process decoder, e.g.
// ProVoice); it labels the wire frame but is not required.
func (p *AudioPublisher) WriteRawFrame(deviceSerial, vocoder string, frame []byte) error {
	return p.writeRaw(deviceSerial, 0, vocoder, frame)
}

// WriteRawFrameForCall is WriteRawFrame plus the CallID the frame was decoded
// for. It satisfies voice.RawFrameCallSink so a raw frame still draining from
// the call that previously held a reused voice-tap serial is fenced the same
// way WritePCMForCall fences decoded PCM — dropped rather than fanned out
// labelled with (and leaked to subscribers filtered on) the newer call's
// talkgroup. A zero CallID on either side matches, preserving WriteRawFrame's
// behaviour.
func (p *AudioPublisher) WriteRawFrameForCall(deviceSerial string, callID uint64, vocoder string, frame []byte) error {
	return p.writeRaw(deviceSerial, callID, vocoder, frame)
}

// writeRaw mirrors writePCM — same cross-call fence and grant-labelling /
// skip-talkgroup-without-grant logic — but emits an AudioFrame_Raw and fans
// only to subscribers that set IncludeRaw. Raw is purely additive: PCM-only
// subscribers (the common case, incl. the WebUI) never see these frames.
func (p *AudioPublisher) writeRaw(deviceSerial string, callID uint64, vocoder string, frame []byte) error {
	if p == nil || len(frame) == 0 {
		return nil
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if len(p.subs) == 0 {
		return nil
	}
	grant, haveGrant := p.grants[deviceSerial]
	// Cross-call fence: this raw frame belongs to callID, but the serial's
	// live grant has moved on. Drop rather than mislabel the old call's tail.
	if haveGrant && callID != 0 && grant.CallID != 0 && callID != grant.CallID {
		return nil
	}

	var built *apiv1.AudioFrame // built on first matching raw subscriber
	for sub := range p.subs {
		// Raw is opt-in; PCM-only subscribers are skipped entirely.
		if !sub.filter.IncludeRaw {
			continue
		}
		// A talkgroup filter needs a known GroupID to evaluate; without a
		// grant we can't prove a match, so skip rather than risk a leak.
		if sub.filter.needsGrant() && !haveGrant {
			continue
		}
		if !sub.filter.matches(deviceSerial, grant.System, grant.GroupID) {
			continue
		}
		if built == nil {
			built = buildRawFrame(grant, deviceSerial, vocoder, frame)
		}
		select {
		case sub.ch <- built:
			p.markFanned(sub)
		default:
			sub.dropped.Add(uint64(len(frame)))
			p.dropped.Add(uint64(len(frame)))
			p.markChannelFull(sub)
		}
	}
	return nil
}

// markFanned logs once, the first time a subscriber actually receives a
// PCM frame — a cheap "live audio is flowing" signal for operators.
func (p *AudioPublisher) markFanned(sub *audioSubscriber) {
	if sub.loggedFan.CompareAndSwap(false, true) {
		p.log.Debug("audio: first PCM frame fanned to subscriber")
	}
}

// markChannelFull logs once, the first time a subscriber's bounded
// channel overflows — surfaces a slow/stalled consumer without spamming
// a log line per dropped chunk.
func (p *AudioPublisher) markChannelFull(sub *audioSubscriber) {
	if sub.loggedFull.CompareAndSwap(false, true) {
		p.log.Warn("audio: subscriber channel full, dropping PCM (slow consumer)")
	}
}

// Subscribe registers a new subscriber and returns its frame
// channel. Caller MUST call Unsubscribe(ret) before letting the
// channel go out of scope — leaked subscribers keep the publisher
// fanning frames into them forever. Channel capacity is audioSubChanCap
// frames (a few seconds of audio at typical chunk sizes).
func (p *AudioPublisher) Subscribe(filter AudioSubFilter) *audioSubscriber {
	sub := &audioSubscriber{
		filter: filter,
		ch:     make(chan *apiv1.AudioFrame, audioSubChanCap),
	}
	p.mu.Lock()
	p.subs[sub] = struct{}{}
	n := len(p.subs)
	p.mu.Unlock()
	p.log.Debug("audio subscriber connected",
		"device_serials", filter.DeviceSerials,
		"talkgroup_ids", filter.TalkgroupIDs,
		"systems", filter.Systems,
		"subscribers", n)
	return sub
}

// Unsubscribe removes the subscriber. Idempotent. After
// unsubscribing the channel is closed so any reader sees io.EOF /
// channel-closed.
func (p *AudioPublisher) Unsubscribe(sub *audioSubscriber) {
	if sub == nil {
		return
	}
	p.mu.Lock()
	removed := false
	if _, ok := p.subs[sub]; ok {
		delete(p.subs, sub)
		close(sub.ch)
		removed = true
	}
	n := len(p.subs)
	p.mu.Unlock()
	if removed {
		p.log.Debug("audio subscriber disconnected", "subscribers", n)
	}
}

// needsGrant reports whether the filter can only be evaluated against a
// known grant: a talkgroup or system filter cannot prove a match for PCM
// whose call is unknown, so such PCM is skipped rather than leaked.
func (f AudioSubFilter) needsGrant() bool {
	return len(f.TalkgroupIDs) > 0 || len(f.Systems) > 0
}

// matches reports whether this subscriber wants a frame for the
// given device serial, system + talkgroup ID. Empty filter slices match
// everything; non-empty slices act as allow-lists.
func (f AudioSubFilter) matches(serial, system string, groupID uint32) bool {
	if len(f.Systems) > 0 {
		hit := false
		for _, s := range f.Systems {
			if s == system {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if len(f.DeviceSerials) > 0 {
		hit := false
		for _, s := range f.DeviceSerials {
			if s == serial {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if len(f.TalkgroupIDs) > 0 {
		hit := false
		for _, id := range f.TalkgroupIDs {
			if id == groupID {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

// buildPCMFrame builds the wire-side AudioFrame for a chunk of
// samples. We copy the int16 buffer into a fresh byte slice so the
// caller can reuse theirs without mutating in-flight frames.
func buildPCMFrame(grant trunking.Grant, serial string, samples []int16, rate uint32) *apiv1.AudioFrame {
	body := make([]byte, len(samples)*2)
	for i, s := range samples {
		u := uint16(s)
		body[i*2] = byte(u)
		body[i*2+1] = byte(u >> 8)
	}
	return &apiv1.AudioFrame{
		Grant:        grantToPB(grant),
		DeviceSerial: serial,
		Body: &apiv1.AudioFrame_Pcm{
			Pcm: &apiv1.PCMSamples{
				SampleRate: rate,
				Samples:    body,
			},
		},
	}
}

// buildRawFrame builds the wire-side AudioFrame for a verbatim vocoder frame.
// We copy the byte slice so the caller (the recorder's hot path) can reuse its
// buffer without mutating an in-flight frame, mirroring buildPCMFrame.
func buildRawFrame(grant trunking.Grant, serial, vocoder string, frame []byte) *apiv1.AudioFrame {
	return &apiv1.AudioFrame{
		Grant:        grantToPB(grant),
		DeviceSerial: serial,
		Body: &apiv1.AudioFrame_Raw{
			Raw: &apiv1.RawVocoderFrame{
				Vocoder: vocoder,
				Frame:   append([]byte(nil), frame...),
			},
		},
	}
}
