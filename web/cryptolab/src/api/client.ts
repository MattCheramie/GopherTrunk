import type { JobDTO, ModeSchema, OpSpec, RecipeResult, UploadDTO } from "./types";
import { daemonPath } from "../mount";

// Same-origin API. The standalone `cryptolab serve` binds loopback with no
// token; a remote bind can pass one via #token=… (see main.tsx).
//
// Every path below is the server's own ("/api/v1/…"); `at` puts it under the
// server's root, which is the origin root unless a reverse proxy serves the
// server under a path prefix (#1472, see ../mount.ts).
const at = (path: string) => daemonPath("cryptolab", path);
let token: string | null = null;
export function setToken(t: string): void {
  token = t;
}

function authHeaders(): Record<string, string> {
  return token ? { Authorization: `Bearer ${token}` } : {};
}

async function reqJSON<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json", ...authHeaders() };
  if (body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(at(path), {
    method,
    headers,
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await res.text();
  if (!res.ok) {
    let msg = text;
    try {
      const j = JSON.parse(text) as { error?: string };
      if (j.error) msg = j.error;
    } catch {
      /* keep raw text */
    }
    throw new Error(msg || `${res.status} ${res.statusText}`);
  }
  return (text ? JSON.parse(text) : {}) as T;
}

export interface RunBody {
  tool: string;
  mode: string;
  params: Record<string, string>;
  files: Record<string, string>;
}

export const api = {
  tools: () => reqJSON<ModeSchema[]>("GET", "/api/v1/cryptolab/tools"),

  upload: async (file: File): Promise<UploadDTO> => {
    const fd = new FormData();
    fd.append("file", file);
    const res = await fetch(at("/api/v1/cryptolab/files"), {
      method: "POST",
      headers: authHeaders(),
      body: fd,
    });
    if (!res.ok) throw new Error(await res.text());
    return (await res.json()) as UploadDTO;
  },

  run: (body: RunBody) => reqJSON<{ job_id: string }>("POST", "/api/v1/cryptolab/run", body),

  job: (id: string) => reqJSON<JobDTO>("GET", `/api/v1/cryptolab/jobs/${id}`),

  eventsURL: (id: string) => at(`/api/v1/cryptolab/jobs/${id}/events`),

  artifactURL: (id: string, name: string) =>
    at(`/api/v1/cryptolab/jobs/${id}/artifacts/${encodeURIComponent(name)}`),

  recipeOps: () => reqJSON<OpSpec[]>("GET", "/api/v1/cryptolab/recipe/ops"),

  recipe: (body: { input_id: string; steps: { op: string; params: Record<string, unknown> }[] }) =>
    reqJSON<RecipeResult>("POST", "/api/v1/cryptolab/recipe", body),
};
