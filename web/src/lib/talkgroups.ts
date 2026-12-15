import type { TalkgroupDTO } from "../api/types";

// TalkgroupLookup finds the talkgroup record a call on `system` uses for
// `id`, the same way the daemon does (trunking.TalkgroupDB.Lookup, issue
// #1510): two systems can use one number for two talkgroups.
export type TalkgroupLookup = (system: string, id: number) => TalkgroupDTO | undefined;

// talkgroupLookup indexes the catalogue rows from /api/v1/talkgroups. A
// lookup returns, in order: the system's own record; a record that applies
// to every system (no system); and, only for a system with no catalogue of
// its own (no record that is not auto-discovered), the one record any other
// system has for the id. An empty system asks for the shared record, else
// the one record any system has.
export function talkgroupLookup(rows: TalkgroupDTO[]): TalkgroupLookup {
  const byKey = new Map<string, TalkgroupDTO>();
  const bySystemlessID = new Map<number, TalkgroupDTO[]>();
  const catalogued = new Set<string>();
  for (const tg of rows) {
    const system = tg.system ?? "";
    byKey.set(`${system}\u0000${tg.id}`, tg);
    if (system === "") continue;
    if (!tg.discovered) catalogued.add(system);
    const list = bySystemlessID.get(tg.id);
    if (list) list.push(tg);
    else bySystemlessID.set(tg.id, [tg]);
  }
  return (system, id) => {
    const own = byKey.get(`${system}\u0000${id}`);
    if (own) return own;
    if (system !== "") {
      const shared = byKey.get(`\u0000${id}`);
      if (shared) return shared;
      if (catalogued.has(system)) return undefined;
    }
    const others = bySystemlessID.get(id);
    return others && others.length === 1 ? others[0] : undefined;
  };
}
