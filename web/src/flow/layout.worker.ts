// Auto-layout off the main thread: the same autoLayout the editor would run itself.
import type { FlowGraph } from "../api";
import { autoLayout } from "./model";

type Job = { id: number; graph: FlowGraph };

self.onmessage = (e: MessageEvent<Job>) => {
  const { id, graph } = e.data;
  try {
    (self as unknown as Worker).postMessage({ id, graph: autoLayout(graph) });
  } catch (err) {
    (self as unknown as Worker).postMessage({ id, error: String(err) });
  }
};
