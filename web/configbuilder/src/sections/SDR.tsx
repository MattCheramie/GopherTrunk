import { Section } from "../components/Section";
import {
  BoolField,
  Fieldset,
  HzField,
  NumberField,
  SelectField,
  TextField,
} from "../components/fields";
import { ListEditor } from "../components/ListEditor";
import { AdvancedJSON } from "../components/AdvancedJSON";
import { NOISE_SQUELCH_OPTIONS, isAnalogFM, noiseSquelchValue, parseNoiseSquelch } from "../lib/noiseSquelch";
import { DC_CORRECTION_OPTIONS, dcCorrectionValue, parseDCCorrection } from "../lib/espsdr";
import { useStore } from "../store/shared";
import { formatCommaList, parseCommaList } from "../lib/csvList";
import type {
  ControlHuntConfig,
  ConvChannelConfig,
  DeviceChannelConfig,
  DeviceConfig,
  ESPSDRConfig,
  EncryptionKey,
  IIOConfig,
  RTLTCPConfig,
  SDRConfig,
  SDRGroupConfig,
  SidecarConfig,
  SoapyRemoteConfig,
} from "../api/types";

const ROLES = [
  { value: "", label: "(auto)" },
  { value: "control", label: "control" },
  { value: "voice", label: "voice" },
  { value: "auto", label: "auto" },
  { value: "wideband", label: "wideband" },
];

// Remote sources can't be wideband.
const REMOTE_ROLES = [
  { value: "", label: "(auto)" },
  { value: "control", label: "control" },
  { value: "voice", label: "voice" },
  { value: "auto", label: "auto" },
];

const DEVICE_ADVANCED: (keyof DeviceConfig)[] = [
  "BlogV4", "BlogV4Lite", "IQCorrect", "IQInvert", "DCAvoid", "DCAvoidOffsetHz",
  "GainElements",
];

export function SDRSection() {
  const cfg = useStore((s) => s.config?.SDR) as SDRConfig;
  const systems = useStore((s) => s.config?.Trunking?.Systems) ?? [];
  const patch = useStore((s) => s.patchSection);
  const set = (v: SDRConfig) => patch("SDR", v);
  const systemNames = systems.map((s) => s.Name).filter(Boolean);

  const devices = cfg.Devices ?? [];
  const setDevice = (i: number, d: DeviceConfig) => {
    const next = devices.slice();
    next[i] = d;
    set({ ...cfg, Devices: next });
  };
  const addDevice = () =>
    set({
      ...cfg,
      Devices: [...devices, { Serial: "", Role: "", PPM: 0, Gain: "auto", BiasTee: false, CenterFreqHz: 0 }],
    });
  const removeDevice = (i: number) => set({ ...cfg, Devices: devices.filter((_, k) => k !== i) });

  return (
    <Section
      sectionKey="sdr"
      title="SDR Hardware"
    >
      <NumberField
        label="Sample rate (Hz)"
        value={cfg.SampleRate}
        onChange={(x) => set({ ...cfg, SampleRate: x })}
        placeholder="2400000"
        help="RTL dongles cap at ~3.2 MHz; higher rates need wideband sources (USRP/Lime/etc)."
      />

      <div className="space-y-3">
        <div className="flex items-center justify-between">
          <span className="label mb-0">Local devices ({devices.length})</span>
          <button className="btn-ghost" onClick={addDevice}>
            + Add device
          </button>
        </div>
        {devices.length === 0 ? (
          <p className="help">No devices yet. Add at least a control + voice dongle for trunking.</p>
        ) : null}
        {devices.map((d, i) => (
          <div key={i} className="rounded-md border border-line p-3 space-y-3">
            <div className="flex items-center justify-between">
              <span className="text-sm font-medium">{d.Serial || `Device ${i + 1}`}</span>
              <button className="btn-danger" onClick={() => removeDevice(i)}>
                Remove
              </button>
            </div>
            <DeviceEditor d={d} systemNames={systemNames} onChange={(next) => setDevice(i, next)} />
          </div>
        ))}
      </div>

      <Fieldset legend="SDR groups (gang wideband sticks)">
        <ListEditor<SDRGroupConfig>
          label="Groups"
          items={cfg.Groups}
          onChange={(x) => set({ ...cfg, Groups: x })}
          makeNew={() => ({
            Name: "",
            LowHz: 0,
            HighHz: 0,
            OverlapHz: 0,
            VoiceTaps: 0,
            SignallingTaps: 0,
            TunerStrategy: "",
            Channels: null,
            Conventional: null,
          })}
          itemTitle={(g) => {
            const n = devices.filter((d) => (d.Group ?? "").trim() === g.Name && g.Name !== "").length;
            return `${g.Name || "group"} · ${n} member${n === 1 ? "" : "s"}`;
          }}
          emptyHint="Several role: wideband sticks that tile a span wider than one of them, acting as one receiver. Set each member device's SDR group to the group's name."
          renderItem={(g, setGroup) => (
            <div className="space-y-3">
              <div className="grid gap-3 sm:grid-cols-2">
                <TextField label="Name" value={g.Name} onChange={(v) => setGroup({ ...g, Name: v })} placeholder="south" />
                <HzField label="Span low (blank = channel extent)" value={g.LowHz} onChange={(v) => setGroup({ ...g, LowHz: v })} />
                <HzField label="Span high" value={g.HighHz} onChange={(v) => setGroup({ ...g, HighHz: v })} />
                <HzField label="Overlap (blank = auto)" value={g.OverlapHz} onChange={(v) => setGroup({ ...g, OverlapHz: v })} />
                <NumberField label="Voice taps per member" value={g.VoiceTaps} onChange={(v) => setGroup({ ...g, VoiceTaps: v })} />
                <NumberField
                  label="Signalling taps per member"
                  value={g.SignallingTaps}
                  onChange={(v) => setGroup({ ...g, SignallingTaps: v })}
                />
                <SelectField
                  label="Tuner strategy"
                  value={g.TunerStrategy}
                  onChange={(v) => setGroup({ ...g, TunerStrategy: v })}
                  options={[
                    { value: "", label: "(auto)" },
                    { value: "ddc", label: "ddc" },
                    { value: "polyphase", label: "polyphase" },
                    { value: "ols", label: "ols (overlap-save)" },
                  ]}
                />
              </div>
              <WidebandChannelsList
                items={g.Channels}
                systemNames={systemNames}
                onChange={(x) => setGroup({ ...g, Channels: x })}
                emptyHint="Control channels / Tier II carriers anywhere in the group's span; each runs on the member that covers it."
              />
              <WidebandConventionalList
                items={g.Conventional}
                onChange={(x) => setGroup({ ...g, Conventional: x })}
                emptyHint="Continuous analog / digital conventional channels anywhere in the group's span."
              />
            </div>
          )}
        />
      </Fieldset>

      <Fieldset legend="Remote rtl_tcp sources">
        <ListEditor<RTLTCPConfig>
          label="rtl_tcp endpoints"
          items={cfg.RTLTCP}
          onChange={(x) => set({ ...cfg, RTLTCP: x })}
          makeNew={() => ({ Addr: "", Serial: "", Role: "", PPM: 0, Gain: "auto", BiasTee: false, ConnectTimeoutMs: 0 })}
          itemTitle={(r) => r.Addr || "rtl_tcp"}
          emptyHint="Network rtl_tcp dongles (host:port)."
          renderItem={(r, set) => (
            <div className="grid gap-3 sm:grid-cols-2">
              <TextField label="Address" value={r.Addr} onChange={(v) => set({ ...r, Addr: v })} placeholder="192.168.1.50:1234" />
              <SelectField label="Role" value={r.Role} onChange={(v) => set({ ...r, Role: v })} options={REMOTE_ROLES} />
              <TextField label="Serial" value={r.Serial} onChange={(v) => set({ ...r, Serial: v })} />
              <TextField label="Gain" value={r.Gain} onChange={(v) => set({ ...r, Gain: v })} placeholder="auto or tenths-dB" />
              <NumberField label="PPM" value={r.PPM} onChange={(v) => set({ ...r, PPM: v })} />
              <NumberField label="Connect timeout (ms)" value={r.ConnectTimeoutMs} onChange={(v) => set({ ...r, ConnectTimeoutMs: v })} />
              <BoolField label="Bias-tee" value={r.BiasTee} onChange={(v) => set({ ...r, BiasTee: v })} />
            </div>
          )}
        />
      </Fieldset>

      <Fieldset legend="Pluto / AD936x boards (iiod)">
        <ListEditor<IIOConfig>
          label="iio boards"
          items={cfg.IIO}
          onChange={(x) => set({ ...cfg, IIO: x })}
          makeNew={() => ({ Addr: "192.168.2.1", Serial: "", Role: "", Gain: "auto", RFBandwidthHz: 0, RFPort: "", ConnectTimeoutMs: 0 })}
          itemTitle={(b) => b.Addr || "iio"}
          emptyHint="ADALM-Pluto / PlutoSky over the board's own iiod (no SoapySDR needed)."
          renderItem={(b, set) => (
            <div className="grid gap-3 sm:grid-cols-2">
              <TextField label="Address" value={b.Addr} onChange={(v) => set({ ...b, Addr: v })} placeholder="192.168.2.1" />
              <SelectField label="Role" value={b.Role} onChange={(v) => set({ ...b, Role: v })} options={REMOTE_ROLES} />
              <TextField label="Serial" value={b.Serial} onChange={(v) => set({ ...b, Serial: v })} />
              <TextField label="Gain" value={b.Gain} onChange={(v) => set({ ...b, Gain: v })} placeholder="auto or tenths-dB (400 = 40 dB)" />
              <NumberField label="RF bandwidth (Hz)" value={b.RFBandwidthHz} onChange={(v) => set({ ...b, RFBandwidthHz: v })} placeholder="0 = follow sample rate" />
              <TextField label="RF port" value={b.RFPort} onChange={(v) => set({ ...b, RFPort: v })} placeholder="A_BALANCED" />
              <NumberField label="Connect timeout (ms)" value={b.ConnectTimeoutMs} onChange={(v) => set({ ...b, ConnectTimeoutMs: v })} />
            </div>
          )}
        />
      </Fieldset>

      <Fieldset legend="ESP-SDR boards (ESP32, serial port or network)">
        <ListEditor<ESPSDRConfig>
          label="ESP-SDR boards"
          items={cfg.ESPSDR}
          onChange={(x) => set({ ...cfg, ESPSDR: x })}
          makeNew={() => ({ Port: "", Host: "", Serial: "", Baud: 0, Reset: "", SampleRate: 0, BoardRate: 0, CenterFreqHz: 0, Gain: "", PPM: 0, BandwidthMHz: 0, Spectrum: "" })}
          itemTitle={(b) => b.Port || b.Host || "esp_sdr"}
          emptyHint="ESP32 boards running the ESP-SDR firmware. At a burst rate they feed the Spectrum view and Signal Lab only (IQ comes in bursts, which no decoder can use); an ESP32-S3 on its native USB port streams continuous IQ at 15625 to 250000 S/s, and an ESP32-S31 on the network (Host) at 4 to 20 MS/s, which a single-channel decoder can use too. Not tested on hardware yet."
          renderItem={(b, set) => (
            <div className="grid gap-3 sm:grid-cols-2">
              <TextField label="Port" value={b.Port} onChange={(v) => set({ ...b, Port: v })} placeholder="/dev/ttyACM0 or COM5 (or give a Host)" />
              <TextField label="Host" value={b.Host} onChange={(v) => set({ ...b, Host: v })} placeholder="ESP32-S31 on the network: 192.168.1.50" />
              <TextField label="Serial" value={b.Serial} onChange={(v) => set({ ...b, Serial: v })} placeholder="empty = espsdr:<port name or host>" />
              <SelectField
                label="Reset"
                value={b.Reset}
                onChange={(v) => set({ ...b, Reset: v })}
                options={[
                  { value: "", label: "(auto)" },
                  { value: "none", label: "none" },
                  { value: "bridge", label: "bridge (USB-UART)" },
                  { value: "s2", label: "s2 (USB OTG)" },
                  { value: "jtag", label: "jtag (USB Serial/JTAG)" },
                ]}
              />
              <NumberField label="Baud" value={b.Baud} onChange={(v) => set({ ...b, Baud: v })} placeholder="0 = 2000000 (USB-UART only)" />
              <NumberField label="Sample rate (S/s)" value={b.SampleRate} onChange={(v) => set({ ...b, SampleRate: v })} placeholder="0 = bursts at 16 MS/s or more; 250000 = ESP32-S3 stream" />
              <NumberField label="Board rate (S/s, Host only)" value={b.BoardRate} onChange={(v) => set({ ...b, BoardRate: v })} placeholder="0 = the sample rate; 40000000 = filtered to 20 MS/s" />
              <NumberField label="Centre frequency (Hz)" value={b.CenterFreqHz} onChange={(v) => set({ ...b, CenterFreqHz: v })} placeholder="0 = untuned; 2440000000" />
              <TextField label="Gain" value={b.Gain} onChange={(v) => set({ ...b, Gain: v })} placeholder="empty = board's own; auto; index x10 (200)" />
              <NumberField label="PPM" value={b.PPM} onChange={(v) => set({ ...b, PPM: v })} step={0.01} placeholder="crystal error; gophertrunk espsdr ppm measures it" />
              <NumberField label="Bandwidth (MHz)" value={b.BandwidthMHz} onChange={(v) => set({ ...b, BandwidthMHz: v })} placeholder="0 = narrowest at or above the rate" />
              <SelectField
                label="Spectrum"
                value={b.Spectrum}
                onChange={(v) => set({ ...b, Spectrum: v })}
                options={[
                  { value: "", label: "(auto: on-chip when offered)" },
                  { value: "bursts", label: "bursts (always from IQ)" },
                ]}
              />
              <TextField
                label="GPIO outputs (Port only)"
                value={formatCommaList(b.GPIO)}
                onChange={(v) => set({ ...b, GPIO: parseCommaList(v) })}
                placeholder="pin=Z|0|1, e.g. 4=1, 14=0 (set at every open)"
              />
              <SelectField
                label="DC correction (Host only)"
                value={dcCorrectionValue(b.DCCorrection)}
                onChange={(v) => set({ ...b, DCCorrection: parseDCCorrection(v) })}
                options={DC_CORRECTION_OPTIONS}
              />
            </div>
          )}
        />
      </Fieldset>

      <Fieldset legend="Remote SoapySDR sources">
        <ListEditor<SoapyRemoteConfig>
          label="soapy_remote endpoints"
          items={cfg.SoapyRemote}
          onChange={(x) => set({ ...cfg, SoapyRemote: x })}
          makeNew={() => ({ Addr: "", Driver: "", Args: "", MasterClockHz: 0, Serial: "", Role: "", Format: "", StreamProtocol: "", StreamMTU: 0, StreamWindow: 0, PPM: 0, Gain: "auto", BiasTee: false, ConnectTimeoutMs: 0, Diversity: "", DiversityCapture: "", DiversityCaptureSeconds: 0, DiversityCaptureFormat: "", VerboseDebug: false })}
          itemTitle={(s) => s.Addr || "soapy_remote"}
          emptyHint="SoapySDRServer endpoints (USRP, Lime, bladeRF, HackRF, Airspy, …)."
          renderItem={(s, set) => (
            <div className="grid gap-3 sm:grid-cols-2">
              <TextField label="Address" value={s.Addr} onChange={(v) => set({ ...s, Addr: v })} placeholder="192.168.1.60:55132" />
              <TextField label="Driver" value={s.Driver} onChange={(v) => set({ ...s, Driver: v })} placeholder="uhd / lime / bladerf / hackrf / airspy / rtlsdr" />
              <TextField label="Args" value={s.Args} onChange={(v) => set({ ...s, Args: v })} placeholder="key=value,key2=value2" />
              <NumberField label="Master clock (Hz)" value={s.MasterClockHz} onChange={(v) => set({ ...s, MasterClockHz: v })} placeholder="0 = device default; B210: 61440000" />
              <TextField label="Serial" value={s.Serial} onChange={(v) => set({ ...s, Serial: v })} />
              <SelectField label="Role" value={s.Role} onChange={(v) => set({ ...s, Role: v })} options={REMOTE_ROLES} />
              <SelectField
                label="Sample format"
                value={s.Format}
                onChange={(v) => set({ ...s, Format: v })}
                options={[
                  { value: "", label: "(default)" },
                  { value: "CS16", label: "CS16" },
                  { value: "CF32", label: "CF32" },
                ]}
              />
              <SelectField
                label="Stream protocol"
                value={s.StreamProtocol}
                onChange={(v) => set({ ...s, StreamProtocol: v })}
                options={[
                  { value: "", label: "(default)" },
                  { value: "tcp", label: "tcp" },
                ]}
              />
              <NumberField label="Stream MTU (bytes)" value={s.StreamMTU} onChange={(v) => set({ ...s, StreamMTU: v })} placeholder="0 = default 1500" />
              <NumberField label="Stream window (bytes)" value={s.StreamWindow} onChange={(v) => set({ ...s, StreamWindow: v })} placeholder="0 = default 8 MiB" />
              <TextField label="Gain" value={s.Gain} onChange={(v) => set({ ...s, Gain: v })} placeholder="auto or tenths-dB" />
              <NumberField label="PPM" value={s.PPM} onChange={(v) => set({ ...s, PPM: v })} />
              <NumberField label="Connect timeout (ms)" value={s.ConnectTimeoutMs} onChange={(v) => set({ ...s, ConnectTimeoutMs: v })} />
              <BoolField label="Bias-tee" value={s.BiasTee} onChange={(v) => set({ ...s, BiasTee: v })} />
              <SelectField
                label="Diversity (experimental)"
                value={s.Diversity}
                onChange={(v) => set({ ...s, Diversity: v })}
                options={[
                  { value: "", label: "(none)" },
                  { value: "mrc", label: "mrc (RX0+RX1, tracking)" },
                  { value: "mrc-static", label: "mrc-static (one-shot gain)" },
                ]}
              />
              <TextField
                label="RX antenna (per channel)"
                // Read the primary antenna: field, falling back to the legacy
                // antennas: so an older config still shows its port. On change
                // we write antenna: and clear antennas: (setting both is an
                // error) — antenna=RX1 in args is silently ignored by make(),
                // so this list is the only path that selects the RX port.
                value={(s.Antenna ?? s.Antennas ?? []).join(", ")}
                onChange={(v) => {
                  const list = v
                    .split(",")
                    .map((x) => x.trim())
                    .filter((x) => x !== "");
                  set({
                    ...s,
                    Antenna: list.length ? list : undefined,
                    Antennas: undefined,
                  });
                }}
                placeholder="e.g. RX1 (single) or RX1, RX2 (X310 under mrc)"
              />
              <TextField
                label="Diversity capture (path prefix)"
                value={s.DiversityCapture}
                onChange={(v) => set({ ...s, DiversityCapture: v })}
                placeholder="pre-combine per-branch IQ, e.g. iq/mrc/x310"
              />
              <NumberField
                label="Diversity capture seconds"
                value={s.DiversityCaptureSeconds}
                onChange={(v) => set({ ...s, DiversityCaptureSeconds: v })}
                placeholder="0 = 5 s (1..1200)"
              />
              <SelectField
                label="Diversity capture format"
                value={s.DiversityCaptureFormat}
                onChange={(v) => set({ ...s, DiversityCaptureFormat: v })}
                options={[
                  { value: "", label: "cs16 (default)" },
                  { value: "flac", label: "flac (lossless, 30-50% smaller)" },
                ]}
              />
              <BoolField
                label="Verbose RPC debug"
                value={s.VerboseDebug}
                onChange={(v) => set({ ...s, VerboseDebug: v })}
              />
            </div>
          )}
        />
      </Fieldset>

      <Fieldset legend="Sidecar sources">
        <ListEditor<SidecarConfig>
          label="sidecar endpoints"
          items={cfg.Sidecar}
          onChange={(x) => set({ ...cfg, Sidecar: x })}
          makeNew={() => ({ Transport: "tcp", DataAddr: "", ControlAddr: "", Format: "cs16", SampleRateHz: 0, FreqMinHz: 0, FreqMaxHz: 0, Serial: "", Role: "", Gain: "auto", ConnectTimeoutMs: 0 })}
          itemTitle={(s) => s.DataAddr || "sidecar"}
          emptyHint="An external process that owns a radio and streams raw IQ to GopherTrunk (UHD/RFNoC, GNU Radio, a vendor tool with no SoapySDR support)."
          renderItem={(s, set) => (
            <div className="grid gap-3 sm:grid-cols-2">
              <SelectField
                label="Transport"
                value={s.Transport}
                onChange={(v) => set({ ...s, Transport: v })}
                options={[
                  { value: "", label: "(default: tcp)" },
                  { value: "unix_pipe", label: "unix_pipe (FIFO, POSIX only)" },
                  { value: "tcp", label: "tcp" },
                  { value: "udp", label: "udp" },
                ]}
              />
              <TextField label="Data address" value={s.DataAddr} onChange={(v) => set({ ...s, DataAddr: v })} placeholder="/tmp/iq.fifo or 127.0.0.1:5001" />
              <TextField label="Control address" value={s.ControlAddr} onChange={(v) => set({ ...s, ControlAddr: v })} placeholder="127.0.0.1:4001 (empty = sidecar owns tuning)" />
              <SelectField
                label="Sample format"
                value={s.Format}
                onChange={(v) => set({ ...s, Format: v })}
                options={[
                  { value: "", label: "(default: cs16)" },
                  { value: "cs16", label: "cs16" },
                  { value: "complex64", label: "complex64" },
                ]}
              />
              <NumberField label="Sample rate (Hz)" value={s.SampleRateHz} onChange={(v) => set({ ...s, SampleRateHz: v })} placeholder="required — the stream carries no metadata" />
              <TextField label="Serial" value={s.Serial} onChange={(v) => set({ ...s, Serial: v })} />
              <SelectField label="Role" value={s.Role} onChange={(v) => set({ ...s, Role: v })} options={REMOTE_ROLES} />
              <TextField label="Gain" value={s.Gain} onChange={(v) => set({ ...s, Gain: v })} placeholder="auto or tenths-dB" />
              <NumberField label="Min frequency (Hz)" value={s.FreqMinHz} onChange={(v) => set({ ...s, FreqMinHz: v })} placeholder="0 = unknown" />
              <NumberField label="Max frequency (Hz)" value={s.FreqMaxHz} onChange={(v) => set({ ...s, FreqMaxHz: v })} placeholder="0 = unknown" />
              <NumberField label="Connect timeout (ms)" value={s.ConnectTimeoutMs} onChange={(v) => set({ ...s, ConnectTimeoutMs: v })} placeholder="0 = default 3000" />
            </div>
          )}
        />
      </Fieldset>
    </Section>
  );
}

function DeviceEditor(props: {
  d: DeviceConfig;
  systemNames: string[];
  onChange: (next: DeviceConfig) => void;
}) {
  const { d, systemNames, onChange } = props;
  const isWideband = d.Role === "wideband";
  // A group member takes its channels, taps and strategy from its group.
  const inGroup = (d.Group ?? "").trim() !== "";
  // The two control hunt forms exclude each other (config validation refuses
  // both), so each editor is offered only while the other is unused.
  const hasControlHunts = (d.ControlHunts?.length ?? 0) > 0;
  const singleHunt = (d.ControlHunt ?? false) || (d.ControlSystem ?? "") !== "" || (d.ControlDwellMs ?? 0) !== 0;
  return (
    <div className="space-y-3">
      <div className="grid gap-3 sm:grid-cols-2">
        <TextField label="Serial" value={d.Serial} onChange={(x) => onChange({ ...d, Serial: x })} placeholder="00000001" />
        <SelectField label="Role" value={d.Role} onChange={(x) => onChange({ ...d, Role: x })} options={ROLES} />
        <TextField label="Gain" value={d.Gain} onChange={(x) => onChange({ ...d, Gain: x })} placeholder="auto or tenths-dB e.g. 496" />
        <NumberField label="PPM correction" value={d.PPM} onChange={(x) => onChange({ ...d, PPM: x })} />
        {isWideband ? (
          <TextField
            label="SDR group"
            value={d.Group ?? ""}
            onChange={(x) => onChange({ ...d, Group: x })}
            placeholder="(none)"
            help="Name an SDR group below to make this stick one of its members: the group supplies the channels and plans the centre frequency."
          />
        ) : null}
        {isWideband && inGroup ? (
          <HzField
            label="Center freq (pin; blank = planned)"
            value={d.CenterFreqHz}
            onChange={(x) => onChange({ ...d, CenterFreqHz: x })}
          />
        ) : null}
        {isWideband && !inGroup ? (
          <>
            <HzField label="Center freq" value={d.CenterFreqHz} onChange={(x) => onChange({ ...d, CenterFreqHz: x })} />
            <SelectField
              label="Tuner strategy"
              value={d.TunerStrategy ?? ""}
              onChange={(x) => onChange({ ...d, TunerStrategy: x })}
              options={[
                { value: "", label: "(auto)" },
                { value: "ddc", label: "ddc" },
                { value: "polyphase", label: "polyphase" },
                { value: "ols", label: "ols (overlap-save)" },
              ]}
            />
            <NumberField label="Voice taps" value={d.VoiceTaps ?? 0} onChange={(x) => onChange({ ...d, VoiceTaps: x })} />
            <NumberField label="Signalling taps (P25 P2 alias)" value={d.SignallingTaps ?? 0} onChange={(x) => onChange({ ...d, SignallingTaps: x })} />
            {!inGroup && !hasControlHunts ? (
              <>
                <BoolField
                  label="Control hunt (one retunable control tap, P25)"
                  value={d.ControlHunt ?? false}
                  onChange={(x) => onChange({ ...d, ControlHunt: x })}
                />
                {d.ControlHunt ? (
                  <>
                    <TextField label="Control hunt system (blank = the only one)" value={d.ControlSystem ?? ""} onChange={(x) => onChange({ ...d, ControlSystem: x })} />
                    <NumberField label="Control hunt dwell (ms; 0 = 5000)" value={d.ControlDwellMs ?? 0} onChange={(x) => onChange({ ...d, ControlDwellMs: x })} />
                  </>
                ) : null}
              </>
            ) : null}
          </>
        ) : null}
      </div>
      <BoolField
        label="Bias-tee (5V antenna power)"
        value={d.BiasTee}
        onChange={(x) => onChange({ ...d, BiasTee: x })}
      />
      {d.Role === "voice" || d.Role === "control" || (isWideband && !inGroup) ? (
        <NumberField
          label="Own sample rate (Hz; 0 = shared)"
          value={d.SampleRate ?? 0}
          onChange={(x) => onChange({ ...d, SampleRate: x })}
        />
      ) : null}

      {isWideband && !inGroup ? (
        <WidebandChannelsList
          items={d.Channels}
          systemNames={systemNames}
          onChange={(x) => onChange({ ...d, Channels: x })}
        />
      ) : null}

      {isWideband && !inGroup ? (
        <WidebandConventionalList items={d.Conventional} onChange={(x) => onChange({ ...d, Conventional: x })} />
      ) : null}

      {isWideband && !inGroup && !singleHunt ? (
        <ControlHuntsList
          items={d.ControlHunts}
          systemNames={systemNames}
          onChange={(x) => onChange({ ...d, ControlHunts: x })}
        />
      ) : null}

      <AdvancedJSON<DeviceConfig>
        label="Advanced device flags (JSON)"
        value={d}
        onChange={onChange}
        pick={DEVICE_ADVANCED}
        help="RTL-SDR Blog V4 mode (blog_v4 / blog_v4_lite), IQ correction/inversion flags, and per-stage gain (GainElements, e.g. VGA 5 on an Airspy)."
      />
    </div>
  );
}

// WidebandChannelsList edits a wideband channel plan: a standalone wideband
// device's, or an SDR group's (sdr.groups[].channels).
function WidebandChannelsList(props: {
  items: DeviceChannelConfig[] | null | undefined;
  systemNames: string[];
  onChange: (next: DeviceChannelConfig[]) => void;
  emptyHint?: string;
}) {
  const { items, systemNames, onChange } = props;
  return (
    <Fieldset legend="Wideband channels" defaultOpen>
      <ListEditor<DeviceChannelConfig>
        label="Channels"
        items={items}
        onChange={onChange}
        makeNew={() => ({ FrequencyHz: 0, System: systemNames[0] ?? "" })}
        itemTitle={(c) => c.System || "channel"}
        emptyHint={props.emptyHint ?? "Per-repeater carriers inside this dongle's IQ band; each binds to a trunking system."}
        renderItem={(c, set) => (
          <div className="grid gap-3 sm:grid-cols-2">
            <HzField label="Frequency" value={c.FrequencyHz} onChange={(v) => set({ ...c, FrequencyHz: v })} />
            {systemNames.length > 0 ? (
              <SelectField
                label="System"
                value={c.System}
                onChange={(v) => set({ ...c, System: v })}
                options={systemNames.map((n) => ({ value: n, label: n }))}
              />
            ) : (
              <TextField label="System" value={c.System} onChange={(v) => set({ ...c, System: v })} help="Must match a trunking system name." />
            )}
            <SelectField
              label="P25 Ph1 demod override"
              value={c.P25Phase1DemodMode ?? ""}
              onChange={(v) => set({ ...c, P25Phase1DemodMode: v })}
              options={[
                { value: "", label: "Inherit system default" },
                { value: "c4fm", label: "C4FM / FM" },
                { value: "cqpsk", label: "CQPSK / LSM (linear)" },
              ]}
              help="Override the system's demod path for this site only. Use when one P25 system genuinely mixes CQPSK/linear (LSM) sites and C4FM sites — decided empirically (a strong signal won't lock in C4FM), NOT just because a site is simulcast (most simulcast is C4FM). Issue #935. P25 Phase 1 only."
            />
          </div>
        )}
      />
    </Fieldset>
  );
}

// ControlHuntsList edits a wideband device's control_hunts (#1467): one
// retunable control tap per listed P25 system, each walking that system's own
// control channels. A system listed here has no entry under Wideband channels.
function ControlHuntsList(props: {
  items: ControlHuntConfig[] | null | undefined;
  systemNames: string[];
  onChange: (next: ControlHuntConfig[]) => void;
}) {
  const { items, systemNames, onChange } = props;
  // A new entry starts on the first system no other entry hunts yet.
  const taken = new Set((items ?? []).map((h) => h.System));
  const nextSystem = systemNames.find((n) => !taken.has(n)) ?? "";
  return (
    <Fieldset legend="Control hunts (one retunable control tap per P25 system)">
      <ListEditor<ControlHuntConfig>
        label="Control hunts"
        items={items}
        onChange={onChange}
        makeNew={() => ({ System: nextSystem, DwellMs: 0 })}
        itemTitle={(h) => h.System || "control hunt"}
        emptyHint="For two or more P25 systems on this one SDR whose sites rotate their control channel: each system listed here gets its own tap that walks that system's control_channels, parks on the one that decodes and moves on when it goes quiet. Every candidate must sit inside this device's IQ band. Leave a hunted system out of Wideband channels. For a single system, the Control hunt switch above does the same with one tap."
        renderItem={(h, set) => (
          <div className="grid gap-3 sm:grid-cols-2">
            {systemNames.length > 0 ? (
              <SelectField
                label="System"
                value={h.System}
                onChange={(v) => set({ ...h, System: v })}
                options={[
                  // An entry with no system yet (every system already hunted)
                  // must not display the first system as if it were chosen.
                  ...(h.System === "" ? [{ value: "", label: "(choose a system)" }] : []),
                  // Keep a name that is no longer a system visible, so it can be corrected.
                  ...(h.System !== "" && !systemNames.includes(h.System) ? [{ value: h.System, label: `${h.System} (not a system)` }] : []),
                  ...systemNames.map((n) => ({ value: n, label: n })),
                ]}
              />
            ) : (
              <TextField label="System" value={h.System} onChange={(v) => set({ ...h, System: v })} help="Must match a trunking system name." />
            )}
            <NumberField label="Dwell per candidate (ms; 0 = 5000)" value={h.DwellMs ?? 0} onChange={(v) => set({ ...h, DwellMs: v })} />
          </div>
        )}
      />
    </Fieldset>
  );
}

// WidebandConventionalList edits continuous conventional channels on a
// wideband device or an SDR group.
function WidebandConventionalList(props: {
  items: ConvChannelConfig[] | null | undefined;
  onChange: (next: ConvChannelConfig[]) => void;
  emptyHint?: string;
}) {
  const { items, onChange } = props;
  return (
    <Fieldset legend="Conventional FM / AM channels (continuous)">
      <ListEditor<ConvChannelConfig>
        label="Conventional"
        items={items}
        onChange={onChange}
        makeNew={() => ({
          Label: "",
          FrequencyHz: 0,
          Mode: "nfm",
          SquelchDbFS: 0,
          SquelchCNDb: 0,
          HangtimeMs: 0,
          ActivityDebounceMs: 0,
          SquelchHysteresisDb: 0,
          SquelchOpenMs: 0,
          Priority: 0,
          TalkgroupID: 0,
          Gain: "",
          AudioGainDB: 0,
          Device: "",
          Tone: { Mode: "", CTCSSHz: 0, DCSCode: "", DCSPolarity: "" },
          Decoders: null,
          NAC: "",
          P25Phase1DemodMode: "",
        })}
        itemTitle={(c) => c.Label || "channel"}
        emptyHint={props.emptyHint ?? "Analog FM / AM channels inside this dongle's IQ band, each monitored all the time on its own tap: overlapping transmissions record as separate calls (no scanning)."}
        renderItem={(c, set) => (
          <div className="grid gap-3 sm:grid-cols-2">
            <TextField label="Label" value={c.Label} onChange={(v) => set({ ...c, Label: v })} />
            <HzField label="Frequency" value={c.FrequencyHz} onChange={(v) => set({ ...c, FrequencyHz: v })} />
            <SelectField
              label="Mode"
              value={c.Mode}
              // The noise squelch is an fm / nfm setting: another mode must not carry it.
              onChange={(v) => set({ ...c, Mode: v, NoiseSquelch: isAnalogFM(v) ? c.NoiseSquelch : undefined })}
              options={[
                { value: "nfm", label: "nfm" },
                { value: "fm", label: "fm" },
                { value: "am", label: "am" },
              ]}
            />
            {c.Mode === "am" ? (
              <NumberField
                label="Squelch C/N (dB, 0 = 12)"
                step={0.5}
                value={c.SquelchCNDb ?? 0}
                onChange={(v) => set({ ...c, SquelchCNDb: v })}
              />
            ) : (
              <NumberField label="Squelch (dBFS)" step={0.1} value={c.SquelchDbFS} onChange={(v) => set({ ...c, SquelchDbFS: v })} />
            )}
            <NumberField label="Hangtime (ms)" value={c.HangtimeMs} onChange={(v) => set({ ...c, HangtimeMs: v })} />
            <NumberField label="Squelch open delay (ms)" value={c.SquelchOpenMs} onChange={(v) => set({ ...c, SquelchOpenMs: v })} />
            {isAnalogFM(c.Mode) ? (
              <SelectField
                label="Noise squelch"
                value={noiseSquelchValue(c.NoiseSquelch)}
                onChange={(v) => set({ ...c, NoiseSquelch: parseNoiseSquelch(v) })}
                options={NOISE_SQUELCH_OPTIONS}
                help="On: the channel opens only on a carrier, never on noise above the squelch level."
              />
            ) : null}
            <NumberField label="Talkgroup ID (0 = positional)" value={c.TalkgroupID} onChange={(v) => set({ ...c, TalkgroupID: v })} />
            <NumberField label="Audio gain (dB)" step={0.5} value={c.AudioGainDB ?? 0} onChange={(v) => set({ ...c, AudioGainDB: v })} />
            <SelectField
              label="Tone mode"
              value={c.Tone?.Mode ?? ""}
              onChange={(v) => set({ ...c, Tone: { ...c.Tone, Mode: v } })}
              options={[
                { value: "", label: "none" },
                { value: "ctcss", label: "CTCSS" },
                { value: "dcs", label: "DCS" },
              ]}
            />
            {c.Tone?.Mode === "ctcss" ? (
              <NumberField
                label="CTCSS (Hz, 50–300)"
                step={0.1}
                value={c.Tone?.CTCSSHz ?? 0}
                onChange={(v) => set({ ...c, Tone: { ...c.Tone, CTCSSHz: v } })}
              />
            ) : null}
            {c.Tone?.Mode === "dcs" ? (
              <TextField
                label="DCS code (3 octal digits)"
                value={c.Tone?.DCSCode ?? ""}
                onChange={(v) => set({ ...c, Tone: { ...c.Tone, DCSCode: v } })}
                placeholder="023"
              />
            ) : null}
            <TextField
              label="Data decoders"
              value={formatCommaList(c.Decoders)}
              onChange={(v) => set({ ...c, Decoders: parseCommaList(v) })}
              placeholder="mdc1200, fleetsync"
            />
            <ListEditor<EncryptionKey>
              label="Decryption keys"
              items={c.EncryptionKeys ?? null}
              onChange={(x) => set({ ...c, EncryptionKeys: x })}
              makeNew={() => ({ KeyID: 0, Talkgroup: 0, Algorithm: "scrambler", Key: "" })}
              itemTitle={(e) => (e.Talkgroup ? `Key ID ${e.KeyID} · TG ${e.Talkgroup}` : `Key ID ${e.KeyID}`)}
              emptyHint="Digital channels only: an NXDN channel's scrambler keys (algorithm scrambler, the radio's decimal 15-bit key, key_id as the VCALL names it). The voice chain descrambles a call whose key ID matches."
              renderItem={(e, setKey) => (
                <div className="grid gap-3 sm:grid-cols-3">
                  <NumberField label="Key ID" value={e.KeyID} onChange={(v) => setKey({ ...e, KeyID: v })} />
                  <NumberField label="Talkgroup (0 = all)" value={e.Talkgroup ?? 0} onChange={(v) => setKey({ ...e, Talkgroup: v })} />
                  <SelectField
                    label="Algorithm"
                    value={e.Algorithm}
                    onChange={(v) => setKey({ ...e, Algorithm: v })}
                    options={[
                      { value: "scrambler", label: "scrambler (NXDN 15-bit scrambler, decimal key)" },
                      { value: "rc4", label: "rc4 (DMR Enhanced Privacy / P25 ADP)" },
                      { value: "des", label: "des (P25 DES-OFB)" },
                      { value: "tdes", label: "tdes (P25 Triple-DES)" },
                      { value: "aes", label: "aes (P25 AES-128 / AES-256)" },
                    ]}
                  />
                  <TextField label="Key" type="password" value={e.Key} onChange={(v) => setKey({ ...e, Key: v })} />
                </div>
              )}
            />
          </div>
        )}
      />
    </Fieldset>
  );
}
