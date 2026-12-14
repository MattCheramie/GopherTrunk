# v0.0.0 is excluded by name: release run #140 published the dispatch form's
# old placeholder and left that tag on the v1.4.2 commit. Two tags on one
# commit tie, git describe takes the first by name, and every source build
# from there on called itself v0.0.0-N-g<sha>. A tag that went public stays
# in the clones that fetched it, so deleting it upstream would not undo that.
# (--exclude needs git 2.13; an older git falls back to the plain describe.)
VERSION ?= $(shell git describe --tags --exclude v0.0.0 --dirty --always 2>/dev/null || git describe --tags --dirty --always 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "")
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
# RR_APP_KEY is the built-in RadioReference app key, injected at link time so it
# never lives in source. Supply it via the environment (CI secret / local env);
# when unset the binary ships with no built-in key and RR falls back to
# env/config, exactly as before. Never echo it.
RR_APP_KEY ?=
RR_LDFLAGS := $(if $(RR_APP_KEY),-X github.com/MattCheramie/GopherTrunk/internal/radioreference.DefaultAppKey=$(RR_APP_KEY),)
LDFLAGS := -X github.com/MattCheramie/GopherTrunk/internal/version.Version=$(VERSION) \
           -X github.com/MattCheramie/GopherTrunk/internal/version.Commit=$(COMMIT) \
           -X github.com/MattCheramie/GopherTrunk/internal/version.BuildTime=$(BUILD_TIME) \
           $(RR_LDFLAGS)
TAGS    ?=

GO      ?= go
PKGS    := ./...

.PHONY: all build dist test version-refs-check release-refs-test release-prep test-dvsi test-cryptolab test-airspy-real test-airspy-real-bias test-airspy-real-diag test-airspyhf-real test-airspyhf-real-bias test-airspyhf-real-diag test-hackrf-real test-hackrf-real-bias test-hackrf-real-diag test-integration integration integration-cc integration-cc-grant integration-cc-nxdn integration-cc-dmr integration-cc-dpmr integration-cc-edacs integration-cc-motorola integration-cc-tetra integration-cc-tetra-dmo integration-cc-p25p2 integration-cc-mpt1327 integration-cc-ltr integration-cc-ysf lint tidy vet vulncheck licenses clean run proto cross-build windows-resource termux-build release-archives release-dry-run web-build web-dev web-clean web-test siglab-web-build siglab-web-dev siglab-web-clean siglab-web-test rfscope-web-build rfscope-web-dev rfscope-web-clean rfscope-web-test cryptolab-web-build cryptolab-web-dev cryptolab-web-clean cryptolab-web-test

all: build

# build produces a Go-only daemon binary. The SPA embed
# (`//go:embed all:dist` in web/embed.go) only picks up an SPA bundle
# that's already on disk at compile time; running `make build` on a
# fresh checkout (or after `make web-clean`) produces a daemon that
# returns a "web console wasn't bundled" 404 at `/`. Use `make dist`
# to build a daemon that serves its own SPA at `/`.
build:
	$(GO) build -tags "$(TAGS)" -ldflags "$(LDFLAGS)" -o bin/gophertrunk ./cmd/gophertrunk

# dist is the operator-facing build: it rebuilds the SPA into web/dist
# first, then the Go binary, so the embedded console is always in sync
# with the daemon. Use this when you want a single binary that serves
# the web UI at `/`. Pure-Go contributors who don't need the UI can
# keep using `make build`.
dist: web-build siglab-web-build rfscope-web-build configbuilder-web-build build

test:
	$(GO) test -tags "$(TAGS)" -race -count=1 -timeout 25m $(PKGS)

# test-32bit runs the unit tests as a 32-bit build (GOARCH=386). The
# termux-armv7 release build is 32-bit ARM, where int is 32 bits and a 64-bit
# atomic on a struct field that is not 8-byte aligned panics (#1504); 386
# shares both rules and runs on any x86-64 Linux host. nolibasound links the
# test binaries statically, so the host needs no 32-bit C library. No -race:
# the race detector does not support 386.
test-32bit:
	GOARCH=386 $(GO) test -tags "nolibasound $(TAGS)" -count=1 -timeout 25m $(PKGS)

# test-dvsi runs the DVSI hardware-backend tests under the -tags dvsi
# build. The Vocoder + Transport + USB-enumeration codepath is gated
# behind the build tag (patent-encumbered AMBE+2 hardware backend
# documented in docs/vocoders.md). The tagged unit tests use a
# scripted mock Transport and a software-loopback Transport so the
# wire protocol + Vocoder state machine + voice.Vocoder interface
# conformance all exercise in CI without a real DVSI USB-3000.
test-dvsi:
	$(GO) test -tags "dvsi $(TAGS)" -race -count=1 ./internal/voice/dvsi/...

# test-cryptolab runs the optional cryptographic-research toolkit's tests,
# including the -tags cryptolab CLI dispatch wiring in cmd/gophertrunk. The
# toolkit's engine and subject packages carry no build tag (they always
# compile and are covered by `make test`); only the gophertrunk binary's
# cryptolab subcommand is gated, so the default install excludes it. Opt the
# toolkit into a build with `make build TAGS=cryptolab`. internal/api is
# included so the tagged daemon-mounted console (/cryptolab/) is exercised.
test-cryptolab:
	$(GO) test -tags "cryptolab $(TAGS)" -race -count=1 ./internal/cryptolab/... ./cmd/gophertrunk/ ./internal/api/

# test-airspy-real runs an opt-in real-hardware probe against an attached
# Airspy R2/Mini. The test package skips unless GOPHERTRUNK_AIRSPY_REAL=1 is
# set; this target sets it automatically so accidental invocations fail fast
# when no device is present.
test-airspy-real:
	GOPHERTRUNK_AIRSPY_REAL=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/airspy

# test-airspy-real-bias is the same real-hardware suite plus explicit
# bias-tee toggle validation. Use only when a safe load is connected.
test-airspy-real-bias:
	GOPHERTRUNK_AIRSPY_REAL=1 GOPHERTRUNK_AIRSPY_REAL_BIAS_TEE=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/airspy

# test-airspy-real-diag runs a lower-level raw WinUSB/USB control-transfer
# probe in addition to the driver-level real hardware tests, useful for
# isolating where open-time failures occur.
test-airspy-real-diag:
	GOPHERTRUNK_AIRSPY_REAL=1 GOPHERTRUNK_AIRSPY_REAL_DIAG=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/airspy

# test-airspyhf-real runs an opt-in real-hardware probe against an attached
# Airspy HF+ (Discovery / Dual Port / legacy). The test package skips unless
# GOPHERTRUNK_AIRSPYHF_REAL=1 is set; this target sets it automatically so
# accidental invocations fail fast when no device is present.
test-airspyhf-real:
	GOPHERTRUNK_AIRSPYHF_REAL=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/airspyhf

# test-airspyhf-real-bias is the same real-hardware suite plus explicit
# bias-tee toggle validation. Use only when a safe load is connected
# (Dual Port: bias rides the HF/SMA-1 port only).
test-airspyhf-real-bias:
	GOPHERTRUNK_AIRSPYHF_REAL=1 GOPHERTRUNK_AIRSPYHF_REAL_BIAS_TEE=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/airspyhf

# test-airspyhf-real-diag runs a lower-level raw USB control-transfer probe
# (version string, serial/board-id, samplerate table) in addition to the
# driver-level real hardware tests, useful for isolating where open-time
# failures occur.
test-airspyhf-real-diag:
	GOPHERTRUNK_AIRSPYHF_REAL=1 GOPHERTRUNK_AIRSPYHF_REAL_DIAG=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/airspyhf

# test-hackrf-real runs an opt-in real-hardware probe against an attached
# HackRF (One / Jawbreaker / Rad1o / Pro). The test package skips unless
# GOPHERTRUNK_HACKRF_REAL=1 is set; this target sets it automatically so
# accidental invocations fail fast when no device is present.
test-hackrf-real:
	GOPHERTRUNK_HACKRF_REAL=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/hackrf

# test-hackrf-real-bias is the same real-hardware suite plus explicit
# bias-tee (+3.3 V ANTENNA_ENABLE) toggle validation. Use only when a safe
# load is connected.
test-hackrf-real-bias:
	GOPHERTRUNK_HACKRF_REAL=1 GOPHERTRUNK_HACKRF_REAL_BIAS_TEE=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/hackrf

# test-hackrf-real-diag runs a lower-level raw USB control-transfer probe
# (board-id, version string, transceiver-mode-off write) across every known
# HackRF PID in addition to the driver-level real hardware tests, useful
# for isolating where open-time failures occur.
test-hackrf-real-diag:
	GOPHERTRUNK_HACKRF_REAL=1 GOPHERTRUNK_HACKRF_REAL_DIAG=1 $(GO) test -tags "$(TAGS)" -race -count=1 -run TestRealHardware_ ./internal/sdr/hackrf

# integration boots the wired daemon (no real SDR) end-to-end and asserts
# the engine + recorder + call log + metrics + API agree on a synthetic
# call. Build-tagged so default `make test` stays a fast unit run.
integration:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -timeout 25m ./cmd/gophertrunk/...

# test-integration is the full-tree variant — runs every
# integration-tagged test across the codebase, not just the ones in
# cmd/gophertrunk/. Future-proofs against integration-tagged tests
# landing in other packages without an explicit CI / Makefile change.
# -timeout 25m for the same reason as `test`: this walks the whole tree
# under -race, and internal/radio/p25/phase1/receiver alone crosses go
# test's 10m per-package default on a slow hosted runner.
test-integration:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -timeout 25m $(PKGS)

# integration-cc is the focused "lights up live trunked reception" check:
# boots the daemon with a mock SDR + a stubbed P25 Phase 1 pipeline factory
# that injects synthesized dibits into the real phase1.ControlChannel, and
# asserts the full chain above the IQ→dibit demod (supervisor →
# ccdecoder → state machine → bus → API + metrics) recovers the lock. The
# sibling `make integration` target covers a wider engine+recorder loop;
# this one isolates the CC-decoder critical path.
integration-cc:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesP25Phase1 ./cmd/gophertrunk/...

# integration-cc-nxdn is the NXDN-specific sibling of integration-cc. Boots
# the daemon with synthesized C4FM IQ replaying a SITE_INFO RCCH message
# through the NXDN-TS-1-A §4.5.1.1 spec FEC chain (`nxdn_viterbi_mode: spec`)
# and asserts the production newNXDNPipeline + the supervisor + API + metrics
# all recover the lock.
integration-cc-nxdn:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesNXDN ./cmd/gophertrunk/...

# integration-cc-dmr boots the daemon with synthesized 4800-baud 4-FSK IQ
# carrying a 132-dibit DMR Tier III burst (Aloha CSBK through BPTC(196, 96)
# inside a BS-Data sync + slot-type Hamming(20, 8) frame) and asserts the
# production newDMRTier3Pipeline + supervisor + API + metrics chain recovers
# the lock.
integration-cc-dmr:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesDMRTier3 ./cmd/gophertrunk/...

# integration-cc-dpmr boots the daemon with synthesized 2400-baud 4-FSK IQ
# carrying a 24-dibit FS3 sync + 40-dibit StandingServiceStatus CSBK and
# asserts the production newDPMRPipeline + supervisor + API + metrics
# chain recovers the lock.
integration-cc-dpmr:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesDPMR ./cmd/gophertrunk/...

# integration-cc-edacs boots the daemon with synthesized 9600-baud 2-FSK
# GFSK IQ (BT = 0.3, ±2.4 kHz deviation) carrying a 24-bit outbound sync
# + 40-bit BCH(40, 28, 2)-encoded CmdSystemID CCW and asserts the
# production newEDACSPipeline + edacs_bch_mode: on + supervisor + API
# + metrics chain recovers the lock. First non-C4FM protocol integration
# test; exercises the new GFSKModulator primitive in internal/dsp/demod.
integration-cc-edacs:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesEDACS ./cmd/gophertrunk/...

# integration-cc-motorola boots the daemon with synthesized 3600-baud 2-FSK
# GFSK IQ (BT = 0.5) carrying a 24-bit outbound sync + 128-bit BCH(64, 16, 11)
# OSW pair encoding an OpSystemIDExtended announcement. Reuses the GFSKModulator
# from the EDACS PR; differences are framing + per-codeword BCH instead of
# whole-CCW BCH.
integration-cc-motorola:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesMotorola ./cmd/gophertrunk/...

# integration-cc-tetra boots the daemon with synthesized π/4-DQPSK IQ
# (18000 sym/s, α = 0.35) carrying a 38-dibit normal training sequence +
# 108-dibit SCH/HD burst encoding an MLE SYSINFO PDU through the full ETSI
# EN 300 392-2 §8.3.1 channel-coding chain. First integration test to
# exercise the π/4-DQPSK modulator primitive shipped alongside this PR.
integration-cc-tetra:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesTETRA ./cmd/gophertrunk/...

# integration-cc-tetra-dmo boots the daemon with synthesized TETRA DMO IQ (a DSB
# + DNB burst train at 18000 sym/s) and asserts the production tetra-dmo pipeline
# (protocol parse -> 144 kHz DDC -> newTETRADMOPipeline -> cchunt supervisor)
# locks on the DSB SCH/S. The voice/recording half is on-air A/B gated (#1003).
integration-cc-tetra-dmo:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonDecodesTETRADMO ./cmd/gophertrunk/...

# integration-cc-p25p2 boots the daemon with synthesized H-DQPSK IQ
# (6000 sym/s, α = 0.20, π/8 rotation) carrying a 20-dibit outbound sync
# + 146-dibit trellis-coded MAC PDU and asserts the production
# newP25Phase2Pipeline + p25_phase2_trellis_mode + supervisor + API +
# metrics chain recovers the lock. Reuses the π/4-DQPSK modulator from
# PR #154.
integration-cc-p25p2:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesP25Phase2 ./cmd/gophertrunk/...

# integration-cc-mpt1327 boots the daemon with synthesized FFSK IQ
# (audio-band CCIR FFSK at 1200 baud — mark = 1200 Hz, space = 1800 Hz —
# inside an FM channel) carrying a BCH(63, 38)-encoded ALH codeword and
# asserts the production newMPT1327Pipeline + mpt1327_bch_mode + supervisor
# + API + metrics chain recovers the lock. First integration test to
# exercise the FFSK modulator primitive shipped alongside this PR.
integration-cc-mpt1327:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesMPT1327 ./cmd/gophertrunk/...

# integration-cc-ltr boots the daemon with synthesized sub-audible NRZ IQ
# (300 baud below ~300 Hz, FM-modulated) carrying back-to-back LTR Status
# words and asserts the production newLTRPipeline + supervisor + API +
# metrics chain recovers the lock. Last item on the "lights up live
# trunked reception" punch list — closes per-protocol coverage of the
# trunked-radio families gophertrunk decodes.
integration-cc-ltr:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesLTR ./cmd/gophertrunk/...

# integration-cc-ysf boots the daemon with synthesized 4800-baud C4FM IQ
# carrying back-to-back YSF FSW-bearing frames and asserts the production
# newYSFPipeline + supervisor + API + metrics chain recovers the lock.
# Same C4FM modulator as P25 P1 / NXDN / DMR / dPMR (480-dibit YSF frame
# layout with FSWPattern at offset 0); closes per-protocol coverage of
# the trunked-radio families gophertrunk decodes.
integration-cc-ysf:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesYSF ./cmd/gophertrunk/...

# integration-cc-grant extends the cc.locked path with the full
# status → IdentifierUpdate → GroupVoiceChannelGrant TSBK chain on
# the P25 Phase 1 control channel. Uses ccdecoder.SetTestFactory to
# install a stub pipeline that pumps the synthesized dibit stream
# directly into a real phase1.ControlChannel (bypassing the
# Mueller-Müller clock loop, which reliably lands cc.locked but not
# every subsequent FSW + NID + 98-dibit TSBK trellis window in one
# streaming pass). Verifies the band-plan dispatch, KindGrant
# publication with resolved FrequencyHz, scanner state-locked
# transition, and the metrics handler's grant counter.
integration-cc-grant:
	$(GO) test -tags "integration $(TAGS)" -race -count=1 -run TestDaemonCCDecodesP25Phase1GrantChain ./cmd/gophertrunk/...

vet:
	$(GO) vet -tags "$(TAGS)" $(PKGS)

lint: vet
	@command -v staticcheck >/dev/null && staticcheck $(PKGS) || echo "staticcheck not installed; skipping"

tidy:
	$(GO) mod tidy

# vulncheck runs golang.org/x/vuln/cmd/govulncheck against the
# project's direct + transitive dependencies, gated by the documented
# risk acceptances in vulncheck-accepted.json (scripts/vulncheck.sh +
# internal/tools/vulngate). CI runs the same script on every PR; the
# binary lives at $(go env GOBIN)/govulncheck after
#   go install golang.org/x/vuln/cmd/govulncheck@latest
vulncheck:
	@command -v govulncheck >/dev/null || { \
	  echo "govulncheck not installed; run: go install golang.org/x/vuln/cmd/govulncheck@latest"; \
	  exit 1; \
	}
	./scripts/vulncheck.sh

# licenses regenerates the machine-readable transitive-deps inventory
# (THIRD_PARTY_LICENSES.csv) using google/go-licenses. The
# hand-curated direct-deps table in THIRD_PARTY_LICENSES.md stays in
# sync with go.mod; this target backstops it with the full graph.
# Requires:
#   go install github.com/google/go-licenses/v2@latest
licenses:
	@command -v go-licenses >/dev/null || { \
	  echo "go-licenses not installed; run: go install github.com/google/go-licenses/v2@latest"; \
	  exit 1; \
	}
	go-licenses csv ./... > THIRD_PARTY_LICENSES.csv 2>/dev/null || \
	  echo "go-licenses reported errors; review THIRD_PARTY_LICENSES.csv for what landed"

# cross-build produces a static, dependency-free binary for every
# common (OS, arch) pair the daemon supports. CGO_ENABLED=0 is safe:
# the project uses purego for every system FFI (ALSA / WASAPI /
# CoreAudio / IOKit / WinUSB) and modernc.org/sqlite for the call
# log, so no cgo is required. Each output lands under dist/.
#
# Depends on `web-build` so every shipped binary embeds the operator
# console; without that prerequisite the SPA `//go:embed` would
# snapshot an empty `web/dist/` and the daemon would 404 at `/`.
GOOSES   ?= linux darwin windows
GOARCHES ?= amd64 arm64

cross-build: web-build
	@mkdir -p dist
	@for os in $(GOOSES); do \
	    for arch in $(GOARCHES); do \
	        ext=""; [ "$$os" = "windows" ] && ext=".exe"; \
	        echo "  → CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch"; \
	        CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch \
	            $(GO) build -tags "$(TAGS)" -ldflags "$(LDFLAGS)" \
	            -o dist/gophertrunk-$$os-$$arch$$ext ./cmd/gophertrunk || exit 1; \
	    done; \
	done
	@ls -lh dist/

# windows-resource generates the version resource + manifest the Windows
# binaries are linked with (issue #1460): cmd/gophertrunk/rsrc_windows_*.syso,
# picked up by any later GOOS=windows build of ./cmd/gophertrunk. The release
# and PR-installer workflows run the script themselves; this target is for a
# local Windows cross-build. The objects carry $(VERSION), so remake them (or
# `make clean`) before building another version.
windows-resource:
	scripts/windows-resource.sh "$(VERSION)"

# termux-build cross-compiles the Android / Termux binaries (#1230): arm64 for
# 64-bit Android, armv7 for 32-bit Android (most phones from before ~2017 run a
# 32-bit userland even on a 64-bit CPU). They are GOOS=android, built with cgo
# against the Android NDK (set ANDROID_NDK_HOME): a GOOS=linux binary is killed
# with SIGSYS by Android's seccomp filter on the first exec.LookPath of an
# installed program. scripts/build-android.sh has the details;
# scripts/check-android.sh fails the build if a binary is not an Android
# executable.
TERMUX_ARCHES ?= arm64 armv7

termux-build:
	@mkdir -p dist
	@for a in $(TERMUX_ARCHES); do \
	    GO="$(GO)" TAGS="$(TAGS)" scripts/build-android.sh $$a dist/gophertrunk-termux-$$a "$(LDFLAGS)" || exit 1; \
	done

# release-dry-run rehearses the release.yml linux job locally so an
# operator can validate ldflags wiring + version-string injection
# before pushing a tag. Skips the GitHub Release publish step; just
# produces the tarball + checksum under dist/. Run with
#   make release-dry-run VERSION=v0.99.0
# to exercise a prerelease build; default VERSION picks up the same
# git-describe value the release workflow would compute.
#
# Depends on `web-build` so the rehearsed binary embeds the operator
# console — matches what `cross-build` and the release workflow ship.
# Keep the hand-maintained version references (CHANGELOG.md heading,
# README Quick Start VERSION=, docs/_includes/latest-version.html fallback)
# in step with the git tag. `version-refs-check` is what CI runs; it fails
# when those files document an OLDER release than git's newest stable tag.
# `release-prep VERSION=vX.Y.Z` is step 1 of docs/release.md: promote
# [Unreleased] and point README/docs at the tag you are about to push.
# The release workflow runs the same bump after publishing as a safety net.
version-refs-check:
	python3 scripts/release-refs.py check

# The release-version guard's own tests (scripts/release-refs.py preflight,
# release.yml calling it before any build, and VERSION above), and the
# Windows portable ZIP's no-scripts check (#1460). CI runs this in the
# `version-refs` job.
release-refs-test:
	python3 scripts/release_refs_test.py
	python3 scripts/check_windows_zip_test.py

release-prep:
	@case "$(VERSION)" in v[0-9]*.[0-9]*.[0-9]*) ;; *) echo "usage: make release-prep VERSION=vX.Y.Z" >&2; exit 2 ;; esac
	python3 scripts/release-refs.py bump $(VERSION)

release-dry-run: web-build
	@echo "→ Rehearsing release build for version $(VERSION)"
	@echo "→ COMMIT=$(COMMIT) BUILD_TIME=$(BUILD_TIME)"
	@rm -rf dist/dry-run
	@mkdir -p dist/dry-run
	CGO_ENABLED=0 $(GO) build -trimpath \
	    -ldflags "$(LDFLAGS)" \
	    -o dist/dry-run/gophertrunk \
	    ./cmd/gophertrunk
	@echo "→ Built binary reports:"
	@dist/dry-run/gophertrunk version
	@cd dist/dry-run && sha256sum gophertrunk > SHA256SUMS && cat SHA256SUMS
	@echo "✓ Dry-run complete. Output: dist/dry-run/"

# release-archives wraps the cross-build outputs in per-target
# tarballs (linux/darwin) and zips (windows). Run `make cross-build`
# first, or chain: `make cross-build release-archives`.
release-archives:
	@command -v zip >/dev/null || { echo "zip not installed"; exit 1; }
	@cd dist && for f in gophertrunk-*; do \
	    case "$$f" in \
	        *windows*) zip -q $${f%.exe}.zip $$f ;; \
	        *) tar czf $$f.tar.gz $$f ;; \
	    esac; \
	done
	@ls -lh dist/

clean:
	rm -rf bin/ dist/
	rm -f cmd/gophertrunk/rsrc_windows_*.syso

run: dist
	./bin/gophertrunk

# --- Web UI -----------------------------------------------------------------
# The browser-side operator console lives in web/. It's a Vite + React + Tailwind
# SPA whose build output is plain HTML/JS/CSS — no Node.js runtime, no
# server-side rendering. The release pipeline ships web/dist/ alongside the
# daemon binary as a sibling `gophertrunk-web/` folder; operators open
# `index.html` in any browser and point it at their daemon.
#
# `make web-build` is the only target the release pipeline needs. Targets
# require a local Node.js (npm 9+ recommended); see web/README.md for the
# tested versions.

# web-build produces the shippable static bundle in web/dist/. Idempotent —
# re-running it without source changes is a no-op after the npm cache is warm.
web-build:
	@command -v npm >/dev/null || { echo "npm not installed; see web/README.md"; exit 1; }
	cd web && npm ci --no-audit --no-fund
	cd web && npm run build

# web-dev runs the Vite dev server with HMR. The dev server proxies
# /api/* and /metrics to a daemon listening on 127.0.0.1:8080 so the SPA
# can talk to a live backend without manual CORS config.
web-dev:
	@command -v npm >/dev/null || { echo "npm not installed; see web/README.md"; exit 1; }
	cd web && npm install --no-audit --no-fund
	cd web && npm run dev

web-clean:
	rm -rf web/dist web/node_modules web/dev-dist

# web-test runs Vitest in CI mode against the SPA panels. Uses
# `npm install` (not `npm ci`) so devs that already ran web-dev
# don't pay the full reinstall cost.
web-test:
	@command -v npm >/dev/null || { echo "npm not installed; see web/README.md"; exit 1; }
	cd web && npm install --no-audit --no-fund
	cd web && npm test

# --- Signal Lab standalone SPA (web/siglab) -------------------------------
# The offline signal-analysis console. Built into web/siglab/dist and embedded
# via web/siglab/embed.go; served by `gophertrunk siglab serve` and the daemon.
# Heavy viz libs (Plotly, TensorFlow.js) are code-split and lazy-loaded.

# siglab-web-build produces the shippable bundle in web/siglab/dist/.
siglab-web-build:
	@command -v npm >/dev/null || { echo "npm not installed; see web/siglab/README.md"; exit 1; }
	cd web/siglab && npm ci --no-audit --no-fund
	cd web/siglab && npm run build

# siglab-web-dev runs the Vite dev server (proxies /api to 127.0.0.1:8099,
# the default `siglab serve` address).
siglab-web-dev:
	@command -v npm >/dev/null || { echo "npm not installed; see web/siglab/README.md"; exit 1; }
	cd web/siglab && npm install --no-audit --no-fund
	cd web/siglab && npm run dev

siglab-web-clean:
	rm -rf web/siglab/dist web/siglab/node_modules web/siglab/dev-dist

siglab-web-test:
	@command -v npm >/dev/null || { echo "npm not installed; see web/siglab/README.md"; exit 1; }
	cd web/siglab && npm install --no-audit --no-fund
	cd web/siglab && npm test

# --- RF Scope standalone SPA (web/rfscope) --------------------------------
# The RF Scope console. Built into web/rfscope/dist and embedded via
# web/rfscope/embed.go; served by `gophertrunk rfscope serve`.

# rfscope-web-build produces the shippable bundle in web/rfscope/dist/.
rfscope-web-build:
	@command -v npm >/dev/null || { echo "npm not installed; see web/rfscope/README.md"; exit 1; }
	cd web/rfscope && npm ci --no-audit --no-fund
	cd web/rfscope && npm run build

# rfscope-web-dev runs the Vite dev server (proxies /api to 127.0.0.1:8098,
# the default `rfscope serve` address).
rfscope-web-dev:
	@command -v npm >/dev/null || { echo "npm not installed; see web/rfscope/README.md"; exit 1; }
	cd web/rfscope && npm install --no-audit --no-fund
	cd web/rfscope && npm run dev

rfscope-web-clean:
	rm -rf web/rfscope/dist web/rfscope/node_modules

rfscope-web-test:
	@command -v npm >/dev/null || { echo "npm not installed; see web/rfscope/README.md"; exit 1; }
	cd web/rfscope && npm install --no-audit --no-fund
	cd web/rfscope && npm run typecheck

# --- Config Builder standalone SPA (web/configbuilder) --------------------
# The web Config Builder/Editor. Built into web/configbuilder/dist and
# embedded via web/configbuilder/embed.go; served by `gophertrunk config
# serve` and the daemon at /config/.

# configbuilder-web-build produces the shippable bundle in
# web/configbuilder/dist/.
configbuilder-web-build:
	@command -v npm >/dev/null || { echo "npm not installed; see web/configbuilder/README.md"; exit 1; }
	cd web/configbuilder && npm ci --no-audit --no-fund
	cd web/configbuilder && npm run build

# configbuilder-web-dev runs the Vite dev server (proxies /api to
# 127.0.0.1:8077, the default `config serve` address).
configbuilder-web-dev:
	@command -v npm >/dev/null || { echo "npm not installed; see web/configbuilder/README.md"; exit 1; }
	cd web/configbuilder && npm install --no-audit --no-fund
	cd web/configbuilder && npm run dev

configbuilder-web-clean:
	rm -rf web/configbuilder/dist web/configbuilder/node_modules web/configbuilder/dev-dist

configbuilder-web-test:
	@command -v npm >/dev/null || { echo "npm not installed; see web/configbuilder/README.md"; exit 1; }
	cd web/configbuilder && npm install --no-audit --no-fund
	cd web/configbuilder && npm test

# cryptolab-web-build produces the shippable bundle in web/cryptolab/dist/.
# It is the SPA for the optional `gophertrunk cryptolab serve` console; build
# it (and `make build TAGS=cryptolab`) only when you want the toolkit linked in.
cryptolab-web-build:
	@command -v npm >/dev/null || { echo "npm not installed; see web/cryptolab/README.md"; exit 1; }
	cd web/cryptolab && npm ci --no-audit --no-fund
	cd web/cryptolab && npm run build

# cryptolab-web-dev runs the Vite dev server (proxies /api to 127.0.0.1:8096,
# the default `cryptolab serve` address).
cryptolab-web-dev:
	@command -v npm >/dev/null || { echo "npm not installed; see web/cryptolab/README.md"; exit 1; }
	cd web/cryptolab && npm install --no-audit --no-fund
	cd web/cryptolab && npm run dev

cryptolab-web-clean:
	rm -rf web/cryptolab/dist web/cryptolab/node_modules web/cryptolab/dev-dist

cryptolab-web-test:
	@command -v npm >/dev/null || { echo "npm not installed; see web/cryptolab/README.md"; exit 1; }
	cd web/cryptolab && npm install --no-audit --no-fund
	cd web/cryptolab && npm test


# Regenerate Go bindings under internal/api/pb/v1 from proto/*.proto.
# Requires:
#   apt-get install -y protobuf-compiler           # /usr/bin/protoc
#   go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
#   go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
# Both go-installed binaries land under $$(go env GOBIN) (default
# $$HOME/go/bin); ensure that's on $$PATH for protoc to find them.
PROTO_OUT := internal/api/pb/v1

proto:
	@command -v protoc >/dev/null || { echo "protoc not installed"; exit 1; }
	@command -v protoc-gen-go >/dev/null || { echo "protoc-gen-go missing; run: go install google.golang.org/protobuf/cmd/protoc-gen-go@latest"; exit 1; }
	@command -v protoc-gen-go-grpc >/dev/null || { echo "protoc-gen-go-grpc missing; run: go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest"; exit 1; }
	mkdir -p $(PROTO_OUT)
	protoc -I proto \
	    --go_out=$(PROTO_OUT) --go_opt=paths=source_relative \
	    --go-grpc_out=$(PROTO_OUT) --go-grpc_opt=paths=source_relative \
	    proto/*.proto
