import { describe, it, expect, vi, beforeEach } from "vitest";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

vi.mock("../api/client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../api/client")>();
  return {
    ...actual,
    api: { ...actual.api, talkgroups: vi.fn() },
  };
});

vi.mock("../api/write", () => ({
  writes: {
    updateTalkgroup: vi.fn(),
    holdTalkgroup: vi.fn(),
    avoidTalkgroup: vi.fn(),
  },
}));

import { api } from "../api/client";
import { writes } from "../api/write";
import { useShared } from "../store/shared";
import type { TalkgroupDTO } from "../api/types";
import { Talkgroups } from "./Talkgroups";

const tg: TalkgroupDTO = {
  id: 1020545,
  alpha_tag: "OLD-NAME",
  scan: true,
};

function resetStore(canMutate: boolean, talkgroups: TalkgroupDTO[] = [tg]) {
  useShared.setState({
    serverURL: "http://localhost:8080",
    token: null,
    connected: true,
    wsStatus: "idle",
    // selectCanMutate requires BOTH the daemon's capability and the
    // browser's write-mode toggle.
    writeMode: canMutate,
    mutations: canMutate ? { allow_mutations: true } : null,
    lastError: null,
    events: [],
    activeCalls: [],
    devices: [],
    systems: [],
    talkgroups,
    health: null,
    audio: null,
    scanner: null,
  });
}

function renderPanel() {
  return render(
    <MemoryRouter>
      <Talkgroups />
    </MemoryRouter>,
  );
}

describe("Talkgroups panel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.talkgroups).mockResolvedValue([tg]);
  });

  // Naming a talkgroup was impossible from the UI: the PATCH body had no
  // field for it and the panel rendered no input.
  it("patches alpha_tag from the detail modal", async () => {
    resetStore(true);
    vi.mocked(writes.updateTalkgroup).mockResolvedValue({
      ...tg,
      alpha_tag: "TAC-1",
    });
    const user = userEvent.setup();
    renderPanel();

    await user.click(await screen.findByText("OLD-NAME"));
    // role-scoped: the DataTable's column-visibility control also exposes a
    // checkbox named "Alpha tag".
    const input = await screen.findByRole("textbox", { name: "Alpha tag" });
    await user.clear(input);
    await user.type(input, "TAC-1{Enter}"); // commit on Enter, not per keystroke

    await waitFor(() => {
      expect(writes.updateTalkgroup).toHaveBeenCalled();
    });
    const [, id, patch] = vi.mocked(writes.updateTalkgroup).mock.calls[0];
    expect(id).toBe(1020545);
    expect(patch).toMatchObject({ alpha_tag: "TAC-1" });
  });

  it("commits once per edit, not once per keystroke", async () => {
    resetStore(true);
    vi.mocked(writes.updateTalkgroup).mockResolvedValue(tg);
    const user = userEvent.setup();
    renderPanel();

    await user.click(await screen.findByText("OLD-NAME"));
    // role-scoped: the DataTable's column-visibility control also exposes a
    // checkbox named "Alpha tag".
    const input = await screen.findByRole("textbox", { name: "Alpha tag" });
    await user.clear(input);
    await user.type(input, "ABCDE{Enter}");

    await waitFor(() => {
      expect(writes.updateTalkgroup).toHaveBeenCalledTimes(1);
    });
  });

  // Blur is the path an operator hits most: type, then click elsewhere.
  it("commits a name on blur", async () => {
    resetStore(true);
    vi.mocked(writes.updateTalkgroup).mockResolvedValue(tg);
    const user = userEvent.setup();
    renderPanel();

    await user.click(await screen.findByText("OLD-NAME"));
    const input = await screen.findByRole("textbox", { name: "Alpha tag" });
    await user.clear(input);
    await user.type(input, "BLURRED");
    fireEvent.blur(input);

    await waitFor(() => {
      expect(writes.updateTalkgroup).toHaveBeenCalledTimes(1);
    });
    expect(vi.mocked(writes.updateTalkgroup).mock.calls[0][2]).toMatchObject({
      alpha_tag: "BLURRED",
    });
  });

  it("hides the name inputs when write mode is off", async () => {
    resetStore(false);
    const user = userEvent.setup();
    renderPanel();

    await user.click(await screen.findByText("OLD-NAME"));
    expect(screen.queryByRole("textbox", { name: "Alpha tag" })).toBeNull();
    expect(
      await screen.findByText(/Enable write mode in Settings/),
    ).toBeInTheDocument();
  });

  // Issue #1510: two systems that use one number are two talkgroups. Both
  // rows show, and an edit or a hold on one names its system.
  it("keeps two systems' talkgroups with one number apart", async () => {
    const kg: TalkgroupDTO = { id: 100, system: "King George County", alpha_tag: "KGFR Main", scan: true };
    const stars: TalkgroupDTO = { id: 100, system: "Virginia STARS", alpha_tag: "VSP App 3", scan: false };
    const shared: TalkgroupDTO = { id: 900, alpha_tag: "EVERY SYSTEM", scan: true };
    resetStore(true, [kg, stars, shared]);
    vi.mocked(api.talkgroups).mockResolvedValue([kg, stars, shared]);
    vi.mocked(writes.updateTalkgroup).mockResolvedValue({ ...stars, scan: true });
    vi.mocked(writes.holdTalkgroup).mockResolvedValue(undefined);
    const user = userEvent.setup();
    renderPanel();

    const starsRow = (await screen.findByText("VSP App 3")).closest("tr")!;
    expect(screen.getByText("KGFR Main")).toBeInTheDocument();

    await user.click(within(starsRow).getByTitle("Toggle scan"));
    await waitFor(() => expect(writes.updateTalkgroup).toHaveBeenCalledTimes(1));
    const [, id, patch, system] = vi.mocked(writes.updateTalkgroup).mock.calls[0];
    expect([id, patch, system]).toEqual([100, { scan: true }, "Virginia STARS"]);
    // Only STARS' row took the reply.
    await waitFor(() => {
      const rows = useShared.getState().talkgroups;
      expect(rows.find((r) => r.system === "Virginia STARS")?.scan).toBe(true);
    });
    expect(useShared.getState().talkgroups.find((r) => r.system === "King George County")?.alpha_tag)
      .toBe("KGFR Main");

    await user.click(within(starsRow).getByTitle(/^Hold/));
    await waitFor(() => expect(writes.holdTalkgroup).toHaveBeenCalledTimes(1));
    expect(vi.mocked(writes.holdTalkgroup).mock.calls[0].slice(1)).toEqual([100, "Virginia STARS"]);

    // The shared row is named by an empty system.
    const sharedRow = screen.getByText("EVERY SYSTEM").closest("tr")!;
    await user.click(within(sharedRow).getByTitle("Toggle scan"));
    await waitFor(() => expect(writes.updateTalkgroup).toHaveBeenCalledTimes(2));
    expect(vi.mocked(writes.updateTalkgroup).mock.calls[1][3]).toBe("");
  });

  it("offers a CSV export of the names", async () => {
    resetStore(true);
    renderPanel();
    const link = await screen.findByText(/Export names/);
    expect(link.getAttribute("href")).toContain("/api/v1/labels/export");
    expect(link.getAttribute("href")).toContain("kind=talkgroup");
  });
});
