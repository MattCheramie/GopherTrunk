import { describe, it, expect } from "vitest";
import { render, screen } from "@testing-library/react";
import {
  SignalQualityChip,
  SignalSummary,
  decodeQualityTone,
} from "./SignalHealth";

describe("SignalQualityChip numeric frame error", () => {
  it("shows P25 TSBK error percentage and attempts in the tooltip", () => {
    render(
      <SignalQualityChip
        quality="poor"
        offsetHz={68}
        errorRatePct={20.25}
        attempts={2548}
        protocol="p25"
        wideband
      />,
    );
    expect(screen.getByText("decode: poor")).toBeInTheDocument();
    const rate = screen.getByText("TSBK err 20.3%");
    expect(rate).toBeInTheDocument();
    const title = rate.closest("[title]")?.getAttribute("title") ?? "";
    expect(title).toContain("over 2,548 attempts");
    expect(title).toContain("rolling ~30 s");
    expect(title).toContain("Viterbi/CRC-failed frames");
    expect(title).toContain("offset +68 Hz");
  });

  it("labels TETRA BSCH and keeps a genuine clean 0.0%", () => {
    render(
      <SignalQualityChip
        quality="clean"
        errorRatePct={0}
        attempts={1200}
        protocol="tetra"
      />,
    );
    const rate = screen.getByText("BSCH err 0.0%");
    expect(rate).toBeInTheDocument();
    expect(rate.closest("[title]")?.getAttribute("title")).toContain("cumulative since this channel was tuned");
  });

  it("renders no numeric readout when the backend has no gated rate", () => {
    render(<SignalQualityChip quality="poor" />);
    expect(screen.getByText("decode: poor")).toBeInTheDocument();
    expect(screen.queryByText(/err .*%/)).not.toBeInTheDocument();
  });

  it("does not show a numeric rate when the decode-health gate is closed", () => {
    render(
      <SignalSummary
        decodeQuality={null}
        decodeErrorRatePct={12.3}
        decodeErrorAttempts={50}
        protocol="p25"
        symbolQuality={null}
      />,
    );
    expect(screen.getByText("decode: —")).toBeInTheDocument();
    expect(screen.queryByText(/TSBK err/)).not.toBeInTheDocument();
  });
});

describe("decode bucket tones (#1603)", () => {
  it("colours clean and fair healthy, marginal amber and poor red", () => {
    expect(decodeQualityTone("clean")).toBe("ok");
    expect(decodeQualityTone("fair")).toBe("ok");
    expect(decodeQualityTone("marginal")).toBe("warn");
    expect(decodeQualityTone("poor")).toBe("err");
  });

  it("leaves a bucket it does not know neutral rather than red", () => {
    expect(decodeQualityTone("excellent")).toBe("neutral");
  });

  it("renders a fair channel with the healthy pill, not the error pill", () => {
    render(
      <SignalQualityChip
        quality="fair"
        errorRatePct={6.2}
        attempts={900}
        protocol="p25"
        wideband
      />,
    );
    const pill = screen.getByText("decode: fair");
    expect(pill.className).toContain("pill-ok");
    expect(pill.className).not.toContain("pill-err");
    expect(screen.getByText("TSBK err 6.2%")).toBeInTheDocument();
  });
});
