import type { FlowGraph } from "../api";
import { autoLayout } from "./model";

type Reply = { id: number; graph?: FlowGraph; error?: string };

let worker: Worker | null | undefined;
let seq = 0;
const waiting = new Map<number, { ok: (g: FlowGraph) => void; fail: () => void }>();

function drop() {
  worker?.terminate();
  worker = null;
  for (const w of waiting.values()) w.fail();
  waiting.clear();
}

function get(): Worker | null {
  if (worker !== undefined) return worker;
  try {
    if (typeof Worker === "undefined") return (worker = null);
    const w = new Worker(new URL("./layout.worker.ts", import.meta.url), { type: "module" });
    w.onmessage = (e: MessageEvent<Reply>) => {
      const job = waiting.get(e.data.id);
      if (!job) return;
      waiting.delete(e.data.id);
      if (e.data.graph) job.ok(e.data.graph);
      else job.fail();
    };
    // A worker that cannot start (blocked, no module workers) leaves layout on the main thread for good.
    w.onerror = () => drop();
    worker = w;
  } catch {
    worker = null;
  }
  return worker;
}

/** Lays the graph out in a Web Worker; without one, or if it fails, on the main thread. Same result either way. */
export function autoLayoutAsync(g: FlowGraph): Promise<FlowGraph> {
  const w = get();
  if (!w) return Promise.resolve(autoLayout(g));
  return new Promise<FlowGraph>((resolve) => {
    const id = ++seq;
    const timer = window.setTimeout(() => {
      waiting.delete(id);
      resolve(autoLayout(g));
    }, 5000);
    waiting.set(id, {
      ok: (graph) => {
        window.clearTimeout(timer);
        resolve(graph);
      },
      fail: () => {
        window.clearTimeout(timer);
        resolve(autoLayout(g));
      },
    });
    try {
      w.postMessage({ id, graph: g });
    } catch {
      waiting.delete(id);
      window.clearTimeout(timer);
      resolve(autoLayout(g));
    }
  });
}
