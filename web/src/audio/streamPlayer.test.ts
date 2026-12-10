import { describe, it, expect, vi, afterEach } from "vitest";
import {
  parseWavHeader,
  int16ToFloat32,
  PcmFramer,
  WAV_HEADER_SIZE,
  createAudioContext,
  STREAM_SAMPLE_RATE,
  WorkletSink,
  createStreamPlayer,
  httpFailure,
} from "./streamPlayer";
import { MAX_VOLUME } from "./volume";

// Build a canonical 44-byte RIFF/WAVE header byte-for-byte the way the
// daemon does in internal/api/handlers_audio_stream.go
// (streamingWAVHeader): 16-bit little-endian mono PCM at the given rate.
// Pinning the layout here is the whole point — the framer's offsets must
// match the server's.
function makeHeader(sampleRate: number): Uint8Array {
  const buf = new Uint8Array(WAV_HEADER_SIZE);
  const dv = new DataView(buf.buffer);
  const ascii = (off: number, s: string) => {
    for (let i = 0; i < s.length; i++) buf[off + i] = s.charCodeAt(i);
  };
  const dataSize = 0x7fffffff;
  ascii(0, "RIFF");
  dv.setUint32(4, dataSize - 36, true);
  ascii(8, "WAVE");
  ascii(12, "fmt ");
  dv.setUint32(16, 16, true);
  dv.setUint16(20, 1, true); // PCM
  dv.setUint16(22, 1, true); // mono
  dv.setUint32(24, sampleRate, true);
  dv.setUint32(28, (sampleRate * 1 * 16) / 8, true);
  dv.setUint16(32, 2, true);
  dv.setUint16(34, 16, true);
  ascii(36, "data");
  dv.setUint32(40, dataSize, true);
  return buf;
}

// Encode int16 samples to a little-endian byte buffer.
function pcmBytes(samples: number[]): Uint8Array {
  const buf = new Uint8Array(samples.length * 2);
  const dv = new DataView(buf.buffer);
  samples.forEach((s, i) => dv.setInt16(i * 2, s, true));
  return buf;
}

function concat(...parts: Uint8Array[]): Uint8Array {
  const total = parts.reduce((n, p) => n + p.length, 0);
  const out = new Uint8Array(total);
  let off = 0;
  for (const p of parts) {
    out.set(p, off);
    off += p.length;
  }
  return out;
}

describe("parseWavHeader", () => {
  it("extracts the format from a canonical 8 kHz header", () => {
    const fmt = parseWavHeader(makeHeader(8000));
    expect(fmt).toEqual({ sampleRate: 8000, channels: 1, bitsPerSample: 16 });
  });

  it("reads the sample rate from the header (not hardcoded)", () => {
    expect(parseWavHeader(makeHeader(16000))?.sampleRate).toBe(16000);
  });

  it("returns null when fewer than 44 bytes are buffered", () => {
    expect(parseWavHeader(makeHeader(8000).subarray(0, 30))).toBeNull();
  });

  it("throws on bad RIFF magic", () => {
    const bad = makeHeader(8000);
    bad[0] = "X".charCodeAt(0);
    expect(() => parseWavHeader(bad)).toThrow(/RIFF/);
  });

  it("throws on bad WAVE magic", () => {
    const bad = makeHeader(8000);
    bad[8] = "X".charCodeAt(0);
    expect(() => parseWavHeader(bad)).toThrow(/WAVE/);
  });
});

describe("int16ToFloat32", () => {
  it("maps boundary values into [-1, 1)", () => {
    const out = int16ToFloat32(pcmBytes([0, -32768, 32767, 1]));
    expect(out[0]).toBe(0);
    expect(out[1]).toBe(-1);
    expect(out[2]).toBeCloseTo(0.99997, 4);
    expect(out[3]).toBeCloseTo(1 / 32768, 8);
  });

  it("decodes little-endian byte order", () => {
    // 0x0100 little-endian = 1.
    const out = int16ToFloat32(new Uint8Array([0x01, 0x00]));
    expect(out[0]).toBeCloseTo(1 / 32768, 8);
  });
});

describe("PcmFramer", () => {
  it("decodes header + samples delivered in one chunk", () => {
    const f = new PcmFramer();
    f.feed(concat(makeHeader(8000), pcmBytes([100, -100, 200])));
    expect(f.format).toBeNull(); // not parsed until takeSamples
    const got = f.takeSamples();
    expect(f.format?.sampleRate).toBe(8000);
    expect(Array.from(got!)).toEqual([100 / 32768, -100 / 32768, 200 / 32768]);
  });

  it("waits for the header to fully arrive across feeds", () => {
    const f = new PcmFramer();
    const header = makeHeader(8000);
    f.feed(header.subarray(0, 30));
    expect(f.takeSamples()).toBeNull();
    expect(f.format).toBeNull();
    f.feed(header.subarray(30));
    f.feed(pcmBytes([7]));
    const got = f.takeSamples();
    expect(f.format?.sampleRate).toBe(8000);
    expect(Array.from(got!)).toEqual([7 / 32768]);
  });

  it("carries a trailing odd byte to the next feed", () => {
    const f = new PcmFramer();
    const body = pcmBytes([300, 400]); // 4 bytes
    f.feed(concat(makeHeader(8000), body.subarray(0, 3))); // header + 3 bytes
    expect(Array.from(f.takeSamples()!)).toEqual([300 / 32768]); // 1 sample, 1 byte held
    expect(f.takeSamples()).toBeNull(); // odd byte alone is not a sample
    f.feed(body.subarray(3)); // completes the second sample
    expect(Array.from(f.takeSamples()!)).toEqual([400 / 32768]);
  });

  it("reconstructs an int16 split across the chunk boundary", () => {
    const f = new PcmFramer();
    const body = pcmBytes([-12345]);
    f.feed(concat(makeHeader(8000), body.subarray(0, 1))); // low byte only
    expect(f.takeSamples()).toBeNull();
    f.feed(body.subarray(1)); // high byte
    expect(Array.from(f.takeSamples()!)).toEqual([-12345 / 32768]);
  });

  it("byte-by-byte feeds yield the same result as one big feed", () => {
    const stream = concat(
      makeHeader(8000),
      pcmBytes([1, -2, 3, -4, 5, -6, 7, -8]),
    );

    const bulk = new PcmFramer();
    bulk.feed(stream);
    const bulkOut = Array.from(bulk.takeSamples()!);

    const drip = new PcmFramer();
    const dripOut: number[] = [];
    for (const byte of stream) {
      drip.feed(new Uint8Array([byte]));
      const got = drip.takeSamples();
      if (got) dripOut.push(...got);
    }
    expect(dripOut).toEqual(bulkOut);
  });

  it("ignores empty chunks", () => {
    const f = new PcmFramer();
    f.feed(new Uint8Array(0));
    f.feed(concat(makeHeader(8000), pcmBytes([42])));
    f.feed(new Uint8Array(0));
    expect(Array.from(f.takeSamples()!)).toEqual([42 / 32768]);
  });
});

describe("createAudioContext", () => {
  // Regression (#598 follow-up): the context must run at the hardware-native
  // rate. Forcing the stream's 8 kHz here made Windows/WASAPI accept the context
  // yet render silence in every browser. Assert we request NO explicit
  // sampleRate so the OS picks a rate its audio engine can actually play.
  it("builds the context at the hardware-native rate (no forced sampleRate)", () => {
    const seen: (AudioContextOptions | undefined)[] = [];
    class FakeCtx {
      constructor(opts?: AudioContextOptions) {
        seen.push(opts);
      }
    }
    const ctx = createAudioContext(FakeCtx as unknown as typeof AudioContext);
    expect(ctx).toBeInstanceOf(FakeCtx);
    expect(seen).toEqual([undefined]); // constructed with no sampleRate option
  });
});

describe("WorkletSink", () => {
  // A minimal AudioWorkletNode stand-in capturing what push() posts to the
  // audio thread.
  function fakeNode() {
    const posts: { type: string; samples?: Float32Array }[] = [];
    const node = {
      port: {
        postMessage: (msg: { type: string; samples?: Float32Array }) => {
          posts.push(msg);
        },
      },
    };
    return { node: node as unknown as AudioWorkletNode, posts };
  }

  // With the context at the native 48 kHz and the stream at 8 kHz, the sink must
  // upsample so audio actually reaches the ring buffer — this is the path that
  // replaced the silent 8 kHz-pinned context.
  it("resamples an 8 kHz stream up to a 48 kHz context", () => {
    const { node, posts } = fakeNode();
    const sink = new WorkletSink(node, 48000);
    sink.configure(STREAM_SAMPLE_RATE); // 8000

    const input = new Float32Array(64).fill(0.5);
    sink.push(input);

    const pushed = posts.filter((p) => p.type === "push");
    expect(pushed.length).toBe(1);
    const out = pushed[0].samples!;
    // ~6x the input length (48000/8000), minus the resampler's kernel-warmup
    // tail it defers to the next chunk — so well above the input count and
    // clearly non-empty (audio is flowing at the native rate).
    expect(out.length).toBeGreaterThan(input.length * 4);
  });

  // A device whose native rate is already 8 kHz needs no resampling: the sink
  // passes samples straight through unchanged.
  it("passes through when context and stream rates match", () => {
    const { node, posts } = fakeNode();
    const sink = new WorkletSink(node, STREAM_SAMPLE_RATE);
    sink.configure(STREAM_SAMPLE_RATE);

    const input = new Float32Array([0.1, -0.2, 0.3, -0.4]);
    sink.push(input);

    const pushed = posts.filter((p) => p.type === "push");
    expect(pushed.length).toBe(1);
    expect(Array.from(pushed[0].samples!)).toEqual(Array.from(input));
  });
});

// Regression for the silence bug: following a new call must REUSE the one
// AudioContext, not build a fresh one per switch. Building a context per
// follow-switch accumulated suspended contexts until Chrome's ~6-per-page cap
// threw and playback went permanently silent (macOS Chrome first). We stand in
// for that ceiling by counting how many contexts the player constructs.
describe("createStreamPlayer AudioContext lifecycle", () => {
  const origFetch = globalThis.fetch;
  afterEach(() => {
    globalThis.fetch = origFetch;
  });

  // A minimal AudioContext stub. audioWorklet is absent so the player takes the
  // LegacySink path (no worklet module to load), and fetch resolves with no
  // body so run() returns immediately without touching the network.
  function makeFakeContext() {
    return {
      sampleRate: 48000,
      currentTime: 0,
      destination: {},
      audioWorklet: undefined,
      createGain: () => ({
        gain: { setTargetAtTime: () => {} },
        connect: () => {},
      }),
      resume: vi.fn(() => Promise.resolve()),
      suspend: vi.fn(() => Promise.resolve()),
      close: vi.fn(() => Promise.resolve()),
    } as unknown as AudioContext;
  }

  it("builds exactly one context across many follow-switches", () => {
    globalThis.fetch = vi.fn(() =>
      Promise.resolve({ ok: true, body: null } as Response),
    );
    const contexts: AudioContext[] = [];
    const player = createStreamPlayer({
      url: "https://d/api/v1/audio/stream",
      token: null,
      onError: () => {},
      onStateChange: () => {},
      contextFactory: () => {
        const c = makeFakeContext();
        contexts.push(c);
        return c;
      },
    });

    player.start();
    for (let i = 0; i < 10; i++) {
      player.reconnect(`https://d/api/v1/audio/stream?device=dev-${i}`);
    }

    // The whole point: one context, not eleven.
    expect(contexts.length).toBe(1);
    expect((contexts[0].close as ReturnType<typeof vi.fn>)).not.toHaveBeenCalled();
  });

  it("closes the context on stop and rebuilds on the next start", () => {
    globalThis.fetch = vi.fn(() =>
      Promise.resolve({ ok: true, body: null } as Response),
    );
    const contexts: AudioContext[] = [];
    const player = createStreamPlayer({
      url: "https://d/api/v1/audio/stream",
      token: null,
      onError: () => {},
      onStateChange: () => {},
      contextFactory: () => {
        const c = makeFakeContext();
        contexts.push(c);
        return c;
      },
    });

    player.start();
    player.stop();
    expect(contexts.length).toBe(1);
    expect(contexts[0].close as ReturnType<typeof vi.fn>).toHaveBeenCalledTimes(1);

    // A fresh start must build a new context (the old one was closed, not
    // suspended-and-leaked).
    player.start();
    expect(contexts.length).toBe(2);
  });
});

// #1261: "the dashboard audio is quiet; raise the slider max". The volume
// used to clamp at 1 (the daemon's own level), so the slider could only turn
// audio down. It now reaches MAX_VOLUME, and a boost above 1 runs through a
// peak limiter so loud calls compress instead of clipping.
describe("createStreamPlayer volume boost", () => {
  const origFetch = globalThis.fetch;
  afterEach(() => {
    globalThis.fetch = origFetch;
  });

  function makeGraphContext() {
    const destination = { name: "destination" };
    const gainTargets: number[] = [];
    const links: Array<[string, unknown]> = [];
    const limiter = {
      name: "limiter",
      threshold: { value: 0 },
      knee: { value: 30 },
      ratio: { value: 12 },
      attack: { value: 0.003 },
      release: { value: 0.25 },
      connect: (n: unknown) => links.push(["limiter", n]),
    };
    const ctx = {
      sampleRate: 48000,
      currentTime: 0,
      destination,
      audioWorklet: undefined,
      createGain: () => ({
        gain: { setTargetAtTime: (v: number) => gainTargets.push(v) },
        connect: (n: unknown) => links.push(["gain", n]),
      }),
      createDynamicsCompressor: () => limiter,
      resume: vi.fn(() => Promise.resolve()),
      suspend: vi.fn(() => Promise.resolve()),
      close: vi.fn(() => Promise.resolve()),
    } as unknown as AudioContext;
    return { ctx, destination, limiter, gainTargets, links };
  }

  function startWith(ctx: AudioContext) {
    globalThis.fetch = vi.fn(() =>
      Promise.resolve({ ok: true, body: null } as Response),
    );
    const player = createStreamPlayer({
      url: "https://d/api/v1/audio/stream",
      token: null,
      onError: () => {},
      onStateChange: () => {},
      contextFactory: () => ctx,
    });
    player.start();
    return player;
  }

  it("applies a gain above 1 instead of clamping to 1", () => {
    const g = makeGraphContext();
    const player = startWith(g.ctx);
    player.setVolume(2.5);
    expect(g.gainTargets.at(-1)).toBe(2.5);
    player.setVolume(10);
    expect(g.gainTargets.at(-1)).toBe(MAX_VOLUME);
    player.setVolume(-1);
    expect(g.gainTargets.at(-1)).toBe(0);
  });

  it("routes the gain through a peak limiter just under full scale", () => {
    const g = makeGraphContext();
    startWith(g.ctx);
    expect(g.links).toContainEqual(["gain", g.limiter]);
    expect(g.links).toContainEqual(["limiter", g.destination]);
    expect(g.links).not.toContainEqual(["gain", g.destination]);
    expect(g.limiter.threshold.value).toBeLessThan(0);
    expect(g.limiter.threshold.value).toBeGreaterThanOrEqual(-3);
    expect(g.limiter.ratio.value).toBeGreaterThanOrEqual(20);
  });

  it("connects straight to the destination without a compressor", () => {
    const g = makeGraphContext();
    delete (g.ctx as unknown as Record<string, unknown>).createDynamicsCompressor;
    startWith(g.ctx);
    expect(g.links).toContainEqual(["gain", g.destination]);
  });
});

// The daemon refuses a stream with a status and a JSON {"error": "..."} body.
// The reason is what tells the operator what to change (a listen frequency
// outside the SDR's span, too many listeners), so it has to reach onError.
describe("a stream the daemon refuses", () => {
  const origFetch = globalThis.fetch;
  afterEach(() => {
    globalThis.fetch = origFetch;
  });

  function makeFakeContext() {
    return {
      sampleRate: 48000,
      currentTime: 0,
      destination: {},
      audioWorklet: undefined,
      createGain: () => ({
        gain: { setTargetAtTime: () => {} },
        connect: () => {},
      }),
      resume: vi.fn(() => Promise.resolve()),
      suspend: vi.fn(() => Promise.resolve()),
      close: vi.fn(() => Promise.resolve()),
    } as unknown as AudioContext;
  }

  function playerOn(response: Response) {
    globalThis.fetch = vi.fn(() => Promise.resolve(response));
    const errors: string[] = [];
    const states: string[] = [];
    const player = createStreamPlayer({
      url: "https://d/api/v1/spectrum/listen?device=rtl-1&freq_hz=1&mode=nfm",
      token: null,
      onError: (msg) => errors.push(msg),
      onStateChange: (s) => states.push(s),
      contextFactory: makeFakeContext,
    });
    return { player, errors, states };
  }

  it("words the status with the daemon's reason", async () => {
    const refused = (status: number, body: string) =>
      httpFailure(new Response(body, { status }));
    expect(await refused(400, JSON.stringify({ error: "433.5000 MHz is outside what rtl-1 is receiving" }))).toBe(
      "stream HTTP 400: 433.5000 MHz is outside what rtl-1 is receiving",
    );
    // A body that is not the daemon's envelope leaves the status alone.
    expect(await refused(502, "<html>Bad Gateway</html>")).toBe("stream HTTP 502");
    expect(await refused(503, "")).toBe("stream HTTP 503");
    expect(await refused(500, JSON.stringify({ error: 7 }))).toBe("stream HTTP 500");
    expect(await refused(500, "null")).toBe("stream HTTP 500");
  });

  it("reports the reason and ends in the error state", async () => {
    const { player, errors, states } = playerOn(
      new Response(
        JSON.stringify({
          error: "4 listen streams are already open, which is the limit; stop one first",
        }),
        { status: 429 },
      ),
    );
    player.start();
    await vi.waitFor(() => expect(states.at(-1)).toBe("error"), { timeout: 10_000 });
    expect(errors).toEqual([
      "stream HTTP 429: 4 listen streams are already open, which is the limit; stop one first",
    ]);
  });

  it("says nothing about a refusal the user has already stopped waiting for", async () => {
    // The reason is still being read when Stop is pressed.
    let finishBody: (body: unknown) => void = () => {};
    const body = new Promise<unknown>((resolve) => {
      finishBody = resolve;
    });
    const json = vi.fn(() => body);
    const { player, errors, states } = playerOn({
      ok: false,
      status: 400,
      json,
    } as unknown as Response);

    player.start();
    await vi.waitFor(() => expect(json).toHaveBeenCalled(), { timeout: 10_000 });
    player.stop();
    finishBody({ error: "too late to matter" });
    // Let the refused request's continuation run.
    await body;
    await new Promise((resolve) => setTimeout(resolve, 0));

    expect(errors).toEqual([]);
    expect(states.at(-1)).toBe("stopped");
    expect(states).not.toContain("error");
  });
});
