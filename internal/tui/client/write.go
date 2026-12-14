package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
)

// MutationStatus mirrors GET /api/v1/mutations. The TUI fetches it
// once at startup to decide which write keybindings to expose. A
// daemon that doesn't know the route (older build) returns 404 and
// the TUI treats that as "no mutations".
type MutationStatus struct {
	AllowMutations    bool `json:"allow_mutations"`
	EngineWritable    bool `json:"engine_writable"`
	RetentionWritable bool `json:"retention_writable"`
	TonesWritable     bool `json:"tones_writable"`
}

// MutationStatus calls GET /api/v1/mutations. Returns a zero-value
// status (and a nil error) if the daemon doesn't know the route.
func (c *Client) MutationStatus(ctx context.Context) (MutationStatus, error) {
	var s MutationStatus
	err := c.getJSON(ctx, "/api/v1/mutations", &s)
	if err != nil {
		var herr *HTTPError
		if asHTTPErr(err, &herr) && herr.Status == http.StatusNotFound {
			return MutationStatus{}, nil
		}
		return MutationStatus{}, err
	}
	return s, nil
}

// EndCall calls POST /api/v1/calls/{deviceSerial}/end. reason is
// optional; defaults to "manual".
func (c *Client) EndCall(ctx context.Context, deviceSerial, reason string) error {
	if deviceSerial == "" {
		return fmt.Errorf("client: deviceSerial required")
	}
	body := map[string]string{"reason": reason}
	return c.do(ctx, http.MethodPost,
		"/api/v1/calls/"+deviceSerial+"/end",
		body, nil)
}

// UpdateTalkgroup calls PATCH /api/v1/talkgroups/{id}. Pass nil for
// fields you don't want to change.
func (c *Client) UpdateTalkgroup(ctx context.Context, system string, id uint32, priority *int, lockout *bool, scan *bool) (TalkgroupDTO, error) {
	body := map[string]any{}
	if priority != nil {
		body["priority"] = *priority
	}
	if lockout != nil {
		body["lockout"] = *lockout
	}
	if scan != nil {
		body["scan"] = *scan
	}
	if len(body) == 0 {
		return TalkgroupDTO{}, fmt.Errorf("client: supply priority, lockout, or scan")
	}
	var out TalkgroupDTO
	// ?system= is always sent: a row is one system's talkgroup, and an empty
	// value names the record every system shares (issue #1510).
	if err := c.do(ctx, http.MethodPatch,
		fmt.Sprintf("/api/v1/talkgroups/%d?system=%s", id, url.QueryEscape(system)),
		body, &out); err != nil {
		return TalkgroupDTO{}, err
	}
	return out, nil
}

// SweepRetention calls POST /api/v1/retention/sweep.
func (c *Client) SweepRetention(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/v1/retention/sweep", nil, nil)
}

// ScannerSetMode calls PATCH /api/v1/scanner with the new global
// scan_mode ("all" or "list").
func (c *Client) ScannerSetMode(ctx context.Context, mode string) error {
	return c.do(ctx, http.MethodPatch, "/api/v1/scanner",
		map[string]string{"scan_mode": mode}, nil)
}

// HuntStartRequest is the POST /api/v1/hunt/start body the TUI sends. It
// mirrors the subset of api.HuntStartRequest the panel collects.
type HuntStartRequest struct {
	Bands      []string  `json:"bands,omitempty"`
	Candidates []float64 `json:"candidates,omitempty"`
	NoSweep    bool      `json:"no_sweep,omitempty"`
	Survey     bool      `json:"survey,omitempty"`
	Name       string    `json:"name,omitempty"`
	Serial     string    `json:"serial,omitempty"`
	Protocol   string    `json:"protocol,omitempty"`
}

// HuntStart launches a live system-discovery run.
func (c *Client) HuntStart(ctx context.Context, req HuntStartRequest) error {
	return c.do(ctx, http.MethodPost, "/api/v1/hunt/start", req, nil)
}

// HuntStop cancels the active live system-discovery run.
func (c *Client) HuntStop(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/v1/hunt/stop", nil, nil)
}

// HuntCaptureRequest is the POST /api/v1/hunt/capture body — record one signal
// from the inventory and route it to SigLab/CryptoLab.
type HuntCaptureRequest struct {
	FreqHz  uint32  `json:"freq_hz"`
	Seconds float64 `json:"seconds,omitempty"`
	Target  string  `json:"target,omitempty"`
}

// HuntCapture records a signal from the survey inventory and routes it onward.
func (c *Client) HuntCapture(ctx context.Context, req HuntCaptureRequest) error {
	return c.do(ctx, http.MethodPost, "/api/v1/hunt/capture", req, nil)
}

// ScannerHuntHold / ScannerHuntResume / ScannerHuntRetune call the
// per-system hunt mutation endpoints. system must match a configured
// trunked system name.
func (c *Client) ScannerHuntHold(ctx context.Context, system string) error {
	return c.do(ctx, http.MethodPost,
		"/api/v1/scanner/hunt/"+system+"/hold", nil, nil)
}
func (c *Client) ScannerHuntResume(ctx context.Context, system string) error {
	return c.do(ctx, http.MethodPost,
		"/api/v1/scanner/hunt/"+system+"/resume", nil, nil)
}
func (c *Client) ScannerHuntRetune(ctx context.Context, system string) error {
	return c.do(ctx, http.MethodPost,
		"/api/v1/scanner/hunt/"+system+"/retune", nil, nil)
}

// ScannerConvHold / ScannerConvResume / ScannerConvDwell drive the
// conventional FM scanner.
func (c *Client) ScannerConvHold(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/v1/scanner/conventional/hold", nil, nil)
}
func (c *Client) ScannerConvResume(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/api/v1/scanner/conventional/resume", nil, nil)
}
func (c *Client) ScannerConvDwell(ctx context.Context, index int) error {
	return c.do(ctx, http.MethodPost,
		fmt.Sprintf("/api/v1/scanner/conventional/%d/dwell", index),
		nil, nil)
}

// TalkgroupHold follows only the given talkgroup until ReleaseHold
// (POST /api/v1/scanner/hold). An empty system matches it on any system.
func (c *Client) TalkgroupHold(ctx context.Context, system string, tg uint32) error {
	return c.do(ctx, http.MethodPost, "/api/v1/scanner/hold",
		map[string]any{"system": system, "talkgroup": tg}, nil)
}

// ReleaseHold clears the talkgroup hold (DELETE /api/v1/scanner/hold).
func (c *Client) ReleaseHold(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/scanner/hold", nil, nil)
}

// TalkgroupAvoid locks a talkgroup out for minutes (<= 0 = the daemon's
// default, 30), after which scanning resumes on its own.
func (c *Client) TalkgroupAvoid(ctx context.Context, system string, tg uint32, minutes int) error {
	body := map[string]any{"system": system}
	if minutes > 0 {
		body["minutes"] = minutes
	}
	return c.do(ctx, http.MethodPost,
		fmt.Sprintf("/api/v1/talkgroups/%d/avoid", tg), body, nil)
}

// TalkgroupUnavoid clears a timed lockout early.
func (c *Client) TalkgroupUnavoid(ctx context.Context, system string, tg uint32) error {
	path := fmt.Sprintf("/api/v1/talkgroups/%d/avoid", tg)
	if system != "" {
		path += "?system=" + url.QueryEscape(system)
	}
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

// ScannerConvLockout / ScannerConvUnlockout toggle the per-channel
// lockout the scanner respects when picking the next channel to
// dwell on. The daemon persists the flag by frequency when storage is
// configured, so it survives a restart.
func (c *Client) ScannerConvLockout(ctx context.Context, index int) error {
	return c.do(ctx, http.MethodPost,
		fmt.Sprintf("/api/v1/scanner/conventional/%d/lockout", index),
		nil, nil)
}
func (c *Client) ScannerConvUnlockout(ctx context.Context, index int) error {
	return c.do(ctx, http.MethodPost,
		fmt.Sprintf("/api/v1/scanner/conventional/%d/unlockout", index),
		nil, nil)
}

// AudioStatusDTO mirrors api.AudioStatusDTO for the wire layer.
type AudioStatusDTO struct {
	BackendEnabled   bool    `json:"backend_enabled"`
	SampleRate       uint32  `json:"sample_rate"`
	Volume           float32 `json:"volume"`
	Muted            bool    `json:"muted"`
	RecordingEnabled bool    `json:"recording_enabled"`
	DropsTotal       uint64  `json:"drops_total"`
}

// AudioStatus calls GET /api/v1/audio. Returns a zero value (no
// error) when the daemon doesn't have the audio cockpit wired so
// older daemons don't break the TUI.
func (c *Client) AudioStatus(ctx context.Context) (AudioStatusDTO, error) {
	var s AudioStatusDTO
	err := c.getJSON(ctx, "/api/v1/audio", &s)
	if err != nil {
		var herr *HTTPError
		if asHTTPErr(err, &herr) && (herr.Status == http.StatusNotFound || herr.Status == http.StatusServiceUnavailable) {
			return AudioStatusDTO{}, nil
		}
		return AudioStatusDTO{}, err
	}
	return s, nil
}

// SetAudio calls PATCH /api/v1/audio with whichever knobs are non-nil.
// Pass nil to leave a field unchanged.
func (c *Client) SetAudio(ctx context.Context, volume *float32, muted *bool, recording *bool) (AudioStatusDTO, error) {
	body := map[string]any{}
	if volume != nil {
		body["volume"] = *volume
	}
	if muted != nil {
		body["muted"] = *muted
	}
	if recording != nil {
		body["recording_enabled"] = *recording
	}
	if len(body) == 0 {
		return AudioStatusDTO{}, fmt.Errorf("client: supply volume, muted, or recording_enabled")
	}
	var out AudioStatusDTO
	if err := c.do(ctx, http.MethodPatch, "/api/v1/audio", body, &out); err != nil {
		return AudioStatusDTO{}, err
	}
	return out, nil
}

// ScannerManualTune calls POST /api/v1/scanner/manual_tune. The
// optional label / mode / squelch_dbfs default on the server side
// when empty; only frequency_hz is required.
func (c *Client) ScannerManualTune(ctx context.Context, freqHz uint32, label, mode string) (int, error) {
	body := map[string]any{"frequency_hz": freqHz}
	if label != "" {
		body["label"] = label
	}
	if mode != "" {
		body["mode"] = mode
	}
	var out struct {
		OK    bool `json:"ok"`
		Index int  `json:"index"`
	}
	if err := c.do(ctx, http.MethodPost, "/api/v1/scanner/manual_tune", body, &out); err != nil {
		return 0, err
	}
	return out.Index, nil
}

// ScannerClearManualTune calls DELETE /api/v1/scanner/manual_tune/{index}.
func (c *Client) ScannerClearManualTune(ctx context.Context, index int) error {
	return c.do(ctx, http.MethodDelete, fmt.Sprintf("/api/v1/scanner/manual_tune/%d", index), nil, nil)
}

// ResetToneDevice calls POST /api/v1/devices/{serial}/tone-reset.
func (c *Client) ResetToneDevice(ctx context.Context, serial string) error {
	if serial == "" {
		return fmt.Errorf("client: serial required")
	}
	return c.do(ctx, http.MethodPost,
		"/api/v1/devices/"+serial+"/tone-reset",
		nil, nil)
}

// do is the generic JSON request/response helper for write methods.
// Responses with 2xx + a non-nil out get JSON-decoded; nil out
// discards the body. Non-2xx returns *HTTPError.
func (c *Client) do(ctx context.Context, method, path string, in any, out any) error {
	ctx, cancel := c.withTimeout(ctx)
	defer cancel()
	var bodyR *bytes.Reader
	if in != nil {
		buf, err := json.Marshal(in)
		if err != nil {
			return err
		}
		bodyR = bytes.NewReader(buf)
	}
	var req *http.Request
	var err error
	if bodyR != nil {
		req, err = http.NewRequestWithContext(ctx, method, c.base+path, bodyR)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, c.base+path, nil)
	}
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.authorize(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return c.httpErr(method, req.URL.String(), resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// SettingsPatch mirrors the daemon's PATCH /api/v1/settings body. All
// fields are pointers so the TUI can update one knob at a time.
type SettingsPatch struct {
	LogLevel  *string `json:"log_level,omitempty"`
	LogFormat *string `json:"log_format,omitempty"`

	APIHTTPAddr *string `json:"api_http_addr,omitempty"`
	APIGRPCAddr *string `json:"api_grpc_addr,omitempty"`
	APIAuthMode *string `json:"api_auth_mode,omitempty"`

	AudioEnabled  *bool    `json:"audio_enabled,omitempty"`
	AudioDevice   *string  `json:"audio_device,omitempty"`
	AudioVolume   *float32 `json:"audio_volume,omitempty"`
	AudioMuted    *bool    `json:"audio_muted,omitempty"`
	AudioBufferMs *int     `json:"audio_buffer_ms,omitempty"`

	RecordingsDir           *string `json:"recordings_dir,omitempty"`
	RecordingsSampleRate    *uint32 `json:"recordings_sample_rate,omitempty"`
	RecordingsWriteRaw      *bool   `json:"recordings_write_raw,omitempty"`
	RecordingsSkipEncrypted *bool   `json:"recordings_skip_encrypted,omitempty"`

	RetentionCallLogDays *int    `json:"retention_call_log_days,omitempty"`
	RetentionFilesDays   *int    `json:"retention_files_days,omitempty"`
	RetentionInterval    *string `json:"retention_interval,omitempty"`

	SDRSampleRate *uint32 `json:"sdr_sample_rate,omitempty"`

	ScannerScanMode          *string `json:"scanner_scan_mode,omitempty"`
	ScannerManualTuneEnabled *bool   `json:"scanner_manual_tune_enabled,omitempty"`
	ScannerCCHuntEnabled     *bool   `json:"scanner_cc_hunt_enabled,omitempty"`
	ScannerCCHuntDwellMs     *int    `json:"scanner_cc_hunt_dwell_ms,omitempty"`
	ScannerCCHuntBackoffMs   *int    `json:"scanner_cc_hunt_backoff_ms,omitempty"`
	ScannerCCHuntMaxBackoff  *int    `json:"scanner_cc_hunt_max_backoff_ms,omitempty"`

	StoragePath        *string `json:"storage_path,omitempty"`
	StorageCCCacheFile *string `json:"storage_cc_cache_file,omitempty"`

	MetricsEnabled *bool `json:"metrics_enabled,omitempty"`
}

// SettingsResponse mirrors the daemon's response.
type SettingsResponse struct {
	Applied         []string   `json:"applied"`
	RestartRequired []string   `json:"restart_required"`
	ConfigPath      string     `json:"config_path,omitempty"`
	Runtime         RuntimeDTO `json:"runtime"`
}

// UpdateSettings posts a SettingsPatch and returns the daemon's
// applied / restart-required classification.
func (c *Client) UpdateSettings(ctx context.Context, p SettingsPatch) (SettingsResponse, error) {
	var resp SettingsResponse
	if err := c.do(ctx, http.MethodPatch, "/api/v1/settings", p, &resp); err != nil {
		return SettingsResponse{}, err
	}
	return resp, nil
}

// ImportPreview mirrors the daemon's POST /api/v1/import response.
type ImportPreview struct {
	ID      string            `json:"id"`
	Systems []ParsedSystemDTO `json:"systems"`
}

// ParsedSystemDTO mirrors the daemon's preview row.
type ParsedSystemDTO struct {
	Name        string `json:"name"`
	Protocol    string `json:"protocol"`
	SiteCount   int    `json:"site_count"`
	TalkgroupCt int    `json:"talkgroup_count"`
	SourcePath  string `json:"source_path,omitempty"`
	Location    string `json:"location,omitempty"`
	County      string `json:"county,omitempty"`
	SysID       string `json:"sysid,omitempty"`
	WACN        string `json:"wacn,omitempty"`
	SystemType  string `json:"system_type,omitempty"`
}

// ImportResult mirrors the daemon's commit response.
type ImportResult struct {
	SystemsAdded    []string `json:"systems_added"`
	SystemsReplaced []string `json:"systems_replaced"`
	CSVPaths        []string `json:"csv_paths,omitempty"`
	ConfigPath      string   `json:"config_path,omitempty"`
}

// ImportUploadFile is one local file the operator wants to upload.
type ImportUploadFile struct {
	Filename string // basename used in the multipart Content-Disposition
	Data     []byte // raw file bytes
}

// ImportUpload performs the multipart POST and returns the staged
// preview. Reads each file path from disk; callers that already have
// the bytes can build their own multipart body via the lower-level
// http client.
func (c *Client) ImportUpload(ctx context.Context, files []ImportUploadFile) (ImportPreview, error) {
	if len(files) == 0 {
		return ImportPreview{}, fmt.Errorf("client: at least one file is required")
	}
	body, contentType, err := buildImportMultipart(files)
	if err != nil {
		return ImportPreview{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.base+"/api/v1/import", body)
	if err != nil {
		return ImportPreview{}, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	c.authorize(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return ImportPreview{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return ImportPreview{}, c.httpErr(http.MethodPost, req.URL.String(), resp)
	}
	var preview ImportPreview
	if err := json.NewDecoder(resp.Body).Decode(&preview); err != nil {
		return ImportPreview{}, err
	}
	return preview, nil
}

// ImportCommit finalises a previously-staged preview.
func (c *Client) ImportCommit(ctx context.Context, id string, force bool) (ImportResult, error) {
	path := "/api/v1/import/" + id + "/commit"
	if force {
		path += "?force=true"
	}
	var out ImportResult
	if err := c.do(ctx, http.MethodPost, path, nil, &out); err != nil {
		return ImportResult{}, err
	}
	return out, nil
}

// ImportDiscard drops a staged preview without committing it.
func (c *Client) ImportDiscard(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/import/"+id, nil, nil)
}

// buildImportMultipart constructs a multipart/form-data body with
// one `files` part per supplied source.
func buildImportMultipart(files []ImportUploadFile) (io.Reader, string, error) {
	buf := new(bytes.Buffer)
	w := multipart.NewWriter(buf)
	for _, f := range files {
		part, err := w.CreateFormFile("files", f.Filename)
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(f.Data); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	return buf, w.FormDataContentType(), nil
}

// asHTTPErr is a tiny wrapper around errors.As that avoids dragging
// the import into the call site.
func asHTTPErr(err error, target **HTTPError) bool {
	if err == nil {
		return false
	}
	if h, ok := err.(*HTTPError); ok {
		*target = h
		return true
	}
	return false
}
