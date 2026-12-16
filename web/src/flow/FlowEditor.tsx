import "@xyflow/react/dist/base.css";
import "./flow.css";
import {
  Background,
  BackgroundVariant,
  ReactFlow,
  ReactFlowProvider,
  useReactFlow,
  type Connection,
  type Edge,
  type EdgeChange,
  type Node,
  type NodeChange,
} from "@xyflow/react";
import { AnimatePresence, m } from "motion/react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ApiError, api, type Flow, type FlowEdge, type FlowGraph, type FlowIssue, type FlowNode, type FlowVersion, type Orbit, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { autoLayoutAsync } from "./layout";
import { edgeId, handlesOf, KINDS, kindOf, LOOP_PAD, newNodeId, NODE_W, sortForCanvas } from "./model";
import { Glyph, nodeTypes, type NoteData, type RunMark, type StepData } from "./NodeCard";
import { NodePanel } from "./NodePanel";
import { VersionCompare } from "./VersionCompare";
import { ApiKeys, type KeyOps } from "../pages/Access";
import { RunPanel, type RunView } from "./RunPanel";
import { fieldLabel, useFlowText } from "./strings";
import { FlowShare } from "../launch/FlowShare";
import { useLaunchText } from "../launch/strings";
import { Triggers } from "./Triggers";
import { useTriggerText } from "./triggerStrings";

type Props = { orbit: Orbit; flowId: string; providers: Provider[]; onClose: () => void };
type SaveState = "idle" | "saving" | "saved" | "error" | "conflict";

export default function FlowEditor(props: Props) {
  return (
    <ReactFlowProvider>
      <Editor {...props} />
    </ReactFlowProvider>
  );
}

const emptyGraph: FlowGraph = { nodes: [], edges: [], notes: [] };

function normalize(g?: FlowGraph): FlowGraph {
  return { nodes: g?.nodes ?? [], edges: g?.edges ?? [], notes: g?.notes ?? [] };
}

function Editor({ orbit, flowId, providers, onClose }: Props) {
  const ft = useFlowText();
  const lt = useLaunchText();
  const tt = useTriggerText();
  const { t } = useI18n();
  const rf = useReactFlow();
  const canEdit = orbit.role !== "viewer";

  const [flow, setFlow] = useState<Flow | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [graph, setGraph] = useState<FlowGraph>(emptyGraph);
  const [name, setName] = useState("");
  const past = useRef<FlowGraph[]>([]);
  const future = useRef<FlowGraph[]>([]);
  const lastCommit = useRef<{ key: string; at: number } | null>(null);
  const [, setHistoryTick] = useState(0);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [selectedEdges, setSelectedEdges] = useState<Set<string>>(new Set());
  const [pane, setPane] = useState<"step" | "run">("run");
  const [save, setSave] = useState<SaveState>("idle");
  // The Python step is offered only when the server has a Python sidecar.
  const [python, setPython] = useState(false);
  useEffect(() => {
    api.meta().then((m) => setPython(!!m.python), () => {});
  }, []);
  const [menu, setMenu] = useState<"add" | "check" | "versions" | "api" | "share" | "triggers" | null>(null);
  const [view, setView] = useState<RunView>({ nodes: [], live: false });
  const [publishing, setPublishing] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const dragStart = useRef<FlowGraph | null>(null);

  // ---- load ----
  const load = useCallback(() => {
    api.flow(orbit.id, flowId).then(
      (f) => {
        setFlow(f);
        setName(f.name);
        const g = normalize(f.graph);
        setGraph(g);
        past.current = [];
        future.current = [];
        setSave("idle");
        dirty.current = false;
        requestAnimationFrame(() => rf.fitView({ padding: 0.2, maxZoom: 1 }));
      },
      (e) => setLoadError(errorText(t, e)),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, flowId]);
  useEffect(load, [load]);

  // ---- saving ----
  const dirty = useRef(false);
  const saving = useRef<Promise<boolean> | null>(null);
  const latest = useRef({ graph, name, flow });
  latest.current = { graph, name, flow };
  const timer = useRef<number | undefined>(undefined);

  const saveNow = useCallback(async (): Promise<boolean> => {
    if (saving.current) {
      await saving.current;
      if (!dirty.current) return true;
    }
    const f = latest.current.flow;
    if (!f || !canEdit) return true;
    if (!dirty.current) return true;
    dirty.current = false;
    setSave("saving");
    const p = api
      .saveFlow(orbit.id, f.id, { revision: f.revision, graph: latest.current.graph, name: latest.current.name })
      .then((next) => {
        setFlow((cur) => (cur ? { ...next, graph: undefined } : next));
        latest.current.flow = next;
        setSave(dirty.current ? "saving" : "saved");
        return true;
      })
      .catch((e) => {
        if (e instanceof ApiError && e.code === "flow_conflict") setSave("conflict");
        else {
          setSave("error");
          dirty.current = true;
        }
        return false;
      })
      .finally(() => {
        saving.current = null;
      });
    saving.current = p;
    const ok = await p;
    if (ok && dirty.current) return saveNow();
    return ok;
  }, [orbit.id, canEdit]);

  const scheduleSave = useCallback(() => {
    if (!canEdit) return;
    dirty.current = true;
    setSave((s) => (s === "conflict" ? s : "saving"));
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => {
      if (latest.current.flow && save !== "conflict") saveNow();
    }, 700);
  }, [canEdit, saveNow, save]);

  // Save on leave.
  useEffect(() => {
    const onHide = () => dirty.current && saveNow();
    window.addEventListener("pagehide", onHide);
    return () => window.removeEventListener("pagehide", onHide);
  }, [saveNow]);

  // ---- history ----
  const commit = useCallback(
    (next: FlowGraph, key?: string) => {
      if (!canEdit) return;
      const now = Date.now();
      const coalesce = key && lastCommit.current?.key === key && now - lastCommit.current.at < 900;
      if (!coalesce) {
        past.current = [...past.current.slice(-99), latest.current.graph];
        future.current = [];
      }
      lastCommit.current = key ? { key, at: now } : null;
      setGraph(next);
      setHistoryTick((x) => x + 1);
      scheduleSave();
    },
    [canEdit, scheduleSave],
  );

  const undo = useCallback(() => {
    const prev = past.current.pop();
    if (!prev) return;
    future.current.push(latest.current.graph);
    lastCommit.current = null;
    setGraph(prev);
    setHistoryTick((x) => x + 1);
    scheduleSave();
  }, [scheduleSave]);

  const redo = useCallback(() => {
    const next = future.current.pop();
    if (!next) return;
    past.current.push(latest.current.graph);
    lastCommit.current = null;
    setGraph(next);
    setHistoryTick((x) => x + 1);
    scheduleSave();
  }, [scheduleSave]);

  // ---- derived ----
  const issues = useMemo(() => flow?.issues ?? [], [flow?.issues]);
  const errors = issues.filter((i) => i.severity === "error");
  const issuesByNode = useMemo(() => {
    const m = new Map<string, FlowIssue[]>();
    for (const i of issues) if (i.node) m.set(i.node, [...(m.get(i.node) ?? []), i]);
    return m;
  }, [issues]);

  const marks = useMemo(() => {
    const out = new Map<string, RunMark & { handle?: string }>();
    for (const n of view.nodes) {
      const cur = out.get(n.node_id);
      const status = cur?.status === "running" || n.status === "running" ? (n.status === "running" ? "running" : cur!.status) : n.status;
      const count = (cur?.count ?? 0) + (n.status === "succeeded" || n.status === "failed" ? 1 : 0);
      out.set(n.node_id, {
        status: cur && cur.status === "failed" ? "failed" : status,
        count,
        ms: (cur?.ms ?? 0) + (n.ms || 0),
        handle: n.handle ?? cur?.handle,
      });
    }
    return out;
  }, [view.nodes]);

  const nodes: Node[] = useMemo(() => {
    const out: Node[] = sortForCanvas(graph.nodes).map((n) => {
      const mark = marks.get(n.id);
      const iss = issuesByNode.get(n.id) ?? [];
      const data: StepData = {
        node: n,
        run: mark,
        errors: iss.filter((i) => i.severity === "error").length,
        warnings: iss.filter((i) => i.severity === "warning").length,
      };
      const isLoop = n.type === "loop";
      return {
        id: n.id,
        type: isLoop ? "loop" : "step",
        position: n.position,
        parentId: n.parent || undefined,
        extent: n.parent ? ("parent" as const) : undefined,
        data,
        selected: selected.has(n.id),
        deletable: n.type !== "start" && canEdit,
        draggable: canEdit,
        style: isLoop ? { width: n.size?.w ?? 420, height: n.size?.h ?? 240 } : { width: NODE_W },
        zIndex: isLoop ? 0 : 1,
      } satisfies Node;
    });
    for (const note of graph.notes) {
      const data: NoteData = {
        note,
        readOnly: !canEdit,
        onText: (id, text) => {
          const g = latest.current.graph;
          commit({ ...g, notes: g.notes.map((x) => (x.id === id ? { ...x, text } : x)) }, `note:${id}`);
        },
      };
      out.unshift({
        id: `note:${note.id}`,
        type: "note",
        position: note.position,
        data,
        selected: selected.has(`note:${note.id}`),
        style: { width: note.size.w, height: note.size.h },
        zIndex: -1,
        draggable: canEdit,
        deletable: canEdit,
      });
    }
    return out;
  }, [graph, marks, issuesByNode, selected, canEdit, commit]);

  const edges: Edge[] = useMemo(
    () =>
      graph.edges.map((e) => {
        const src = marks.get(e.source);
        const dst = marks.get(e.target);
        const taken = src && src.status === "succeeded" && (src.handle ?? "") === (e.source_handle ?? "") && dst && dst.status !== "skipped";
        const failed = e.source_handle === "error";
        return {
          id: e.id,
          source: e.source,
          sourceHandle: e.source_handle || "out",
          target: e.target,
          selected: selectedEdges.has(e.id),
          className: `${taken ? "is-taken" : ""} ${dst?.status === "running" ? "is-flowing" : ""} ${failed ? "is-error" : ""}`,
          deletable: canEdit,
        };
      }),
    [graph.edges, marks, selectedEdges, canEdit],
  );

  // ---- canvas events ----
  const onNodesChange = useCallback(
    (changes: NodeChange[]) => {
      let g = latest.current.graph;
      let moved = false;
      let resized = false;
      let sel: Set<string> | null = null;
      for (const c of changes) {
        if (c.type === "select") {
          sel ??= new Set(selected);
          if (c.selected) sel.add(c.id);
          else sel.delete(c.id);
        } else if (c.type === "position" && c.position) {
          if (c.dragging && !dragStart.current) dragStart.current = g;
          moved = true;
          const pos = { x: Math.round(c.position.x), y: Math.round(c.position.y) };
          if (c.id.startsWith("note:")) {
            const id = c.id.slice(5);
            g = { ...g, notes: g.notes.map((n) => (n.id === id ? { ...n, position: pos } : n)) };
          } else g = { ...g, nodes: g.nodes.map((n) => (n.id === c.id ? { ...n, position: pos } : n)) };
        } else if (c.type === "dimensions" && c.resizing && c.dimensions) {
          if (!dragStart.current) dragStart.current = g;
          resized = true;
          const size = { w: Math.round(c.dimensions.width), h: Math.round(c.dimensions.height) };
          if (c.id.startsWith("note:")) {
            const id = c.id.slice(5);
            g = { ...g, notes: g.notes.map((n) => (n.id === id ? { ...n, size } : n)) };
          } else g = { ...g, nodes: g.nodes.map((n) => (n.id === c.id && n.type === "loop" ? { ...n, size } : n)) };
        }
      }
      if (sel) {
        setSelected(sel);
        if (sel.size === 1 && !([...sel][0] ?? "").startsWith("note:")) setPane("step");
      }
      if ((moved || resized) && canEdit) setGraph(g);
    },
    [selected, canEdit],
  );

  const finishDrag = useCallback(() => {
    if (!dragStart.current) return;
    const before = dragStart.current;
    dragStart.current = null;
    past.current = [...past.current.slice(-99), before];
    future.current = [];
    lastCommit.current = null;
    setHistoryTick((x) => x + 1);
    scheduleSave();
  }, [scheduleSave]);

  const onNodeDragStop = useCallback(
    (_: unknown, node: Node) => {
      // Dropping a step onto a loop moves it inside; dragging it out takes it out.
      const g = latest.current.graph;
      const n = g.nodes.find((x) => x.id === node.id);
      if (n && n.type !== "loop" && n.type !== "start" && n.type !== "end" && n.type !== "answer") {
        const abs = rf.getInternalNode(n.id)?.internals.positionAbsolute ?? n.position;
        const center = { x: abs.x + NODE_W / 2, y: abs.y + 40 };
        const loop = g.nodes.find((l) => {
          if (l.type !== "loop" || l.parent) return false;
          const p = rf.getInternalNode(l.id)?.internals.positionAbsolute ?? l.position;
          const s = l.size ?? { w: 420, h: 240 };
          return center.x > p.x && center.x < p.x + s.w && center.y > p.y && center.y < p.y + s.h;
        });
        const target = loop?.id ?? "";
        if ((n.parent ?? "") !== target) {
          const base = loop ? (rf.getInternalNode(loop.id)?.internals.positionAbsolute ?? loop.position) : { x: 0, y: 0 };
          const moved: FlowNode = { ...n, parent: target || undefined, position: { x: Math.round(abs.x - base.x), y: Math.round(abs.y - base.y) } };
          const nodes = g.nodes.map((x) => (x.id === n.id ? moved : x));
          const parentOf = new Map(nodes.map((x) => [x.id, x.parent ?? ""]));
          const edges = g.edges.filter((e) => parentOf.get(e.source) === parentOf.get(e.target));
          setGraph({ ...g, nodes, edges });
          latest.current.graph = { ...g, nodes, edges };
        }
      }
      finishDrag();
    },
    [rf, finishDrag],
  );

  const onEdgesChange = useCallback((changes: EdgeChange[]) => {
    setSelectedEdges((cur) => {
      let next: Set<string> | null = null;
      for (const c of changes) {
        if (c.type !== "select") continue;
        next ??= new Set(cur);
        if (c.selected) next.add(c.id);
        else next.delete(c.id);
      }
      return next ?? cur;
    });
  }, []);

  const isValidConnection = useCallback((c: Connection | Edge) => {
    const g = latest.current.graph;
    const s = g.nodes.find((n) => n.id === c.source);
    const d = g.nodes.find((n) => n.id === c.target);
    if (!s || !d || s.id === d.id || d.type === "start") return false;
    return (s.parent ?? "") === (d.parent ?? "");
  }, []);

  const onConnect = useCallback(
    (c: Connection) => {
      if (!isValidConnection(c)) return;
      const g = latest.current.graph;
      const handle = c.sourceHandle && c.sourceHandle !== "out" ? c.sourceHandle : "";
      const e: FlowEdge = { id: "", source: c.source, source_handle: handle || undefined, target: c.target };
      e.id = edgeId(e);
      if (g.edges.some((x) => x.id === e.id)) return;
      commit({ ...g, edges: [...g.edges, e] });
    },
    [commit, isValidConnection],
  );

  const removeItems = useCallback(
    (nodeIds: string[], edgeIds: string[]) => {
      const g = latest.current.graph;
      const notes = new Set(nodeIds.filter((id) => id.startsWith("note:")).map((id) => id.slice(5)));
      const gone = new Set(nodeIds.filter((id) => !id.startsWith("note:") && g.nodes.find((n) => n.id === id)?.type !== "start"));
      // A loop takes its steps with it.
      for (const n of g.nodes) if (n.parent && gone.has(n.parent)) gone.add(n.id);
      const edgeGone = new Set(edgeIds);
      if (!gone.size && !notes.size && !edgeGone.size) return;
      commit({
        nodes: g.nodes.filter((n) => !gone.has(n.id)),
        edges: g.edges.filter((e) => !edgeGone.has(e.id) && !gone.has(e.source) && !gone.has(e.target)),
        notes: g.notes.filter((n) => !notes.has(n.id)),
      });
      setSelected(new Set());
      setSelectedEdges(new Set());
    },
    [commit],
  );

  // ---- editing ----
  const viewCenter = () => {
    const box = document.querySelector(".flow-canvas")?.getBoundingClientRect();
    const p = rf.screenToFlowPosition({ x: (box?.left ?? 0) + (box?.width ?? 800) / 2, y: (box?.top ?? 0) + (box?.height ?? 600) / 2 });
    return { x: Math.round(p.x - NODE_W / 2), y: Math.round(p.y - 40) };
  };

  // Moves a new top-level step down until it no longer covers another one.
  const freeSpot = (g: FlowGraph, p: { x: number; y: number }) => {
    const covers = (y: number) =>
      g.nodes.some((n) => {
        if (n.parent) return false;
        const w = n.size?.w ?? NODE_W;
        const h = n.size?.h ?? 90;
        return p.x < n.position.x + w && p.x + NODE_W > n.position.x && y < n.position.y + h && y + 90 > n.position.y;
      });
    let y = p.y;
    for (let i = 0; i < 40 && covers(y); i++) y += 40;
    return { x: p.x, y };
  };

  const addNode = (type: string) => {
    setMenu(null);
    const g = latest.current.graph;
    const kind = kindOf(type)!;
    const id = newNodeId(g, type);
    const sel = selected.size === 1 ? g.nodes.find((n) => selected.has(n.id)) : undefined;
    const node: FlowNode = { id, type, title: ft.kinds[type]?.[0] ?? type, position: freeSpot(g, viewCenter()), data: kind.data() };
    if (type === "loop") node.size = { w: 460, h: 260 };
    if (type === "human") node.data = { ...node.data, title: ft.humanDefaultTitle, fields: [{ name: "comment", label: ft.humanDefaultComment, type: "paragraph", required: false }] };
    const edges = [...g.edges];
    // A person's answer cannot be awaited inside a loop, so that step goes after it.
    if (sel && sel.type === "loop" && type !== "loop" && type !== "start" && type !== "end" && type !== "answer" && type !== "human") {
      node.parent = sel.id;
      const inside = g.nodes.filter((n) => n.parent === sel.id);
      node.position = { x: LOOP_PAD + inside.length * 40, y: LOOP_PAD + 40 + inside.length * 30 };
    } else if (sel && sel.type !== "end" && !(sel.type === "loop" && false)) {
      node.parent = sel.parent;
      const below = g.nodes.filter((n) => (n.parent ?? "") === (sel.parent ?? "") && Math.abs(n.position.x - (sel.position.x + NODE_W + 72)) < 40).length;
      const w = sel.type === "loop" ? (sel.size?.w ?? 420) : NODE_W;
      node.position = { x: sel.position.x + w + 72, y: sel.position.y + below * 120 };
      const h = handlesOf(sel)[0];
      if (h && type !== "start") {
        const e: FlowEdge = { id: "", source: sel.id, source_handle: h.id || undefined, target: id };
        e.id = edgeId(e);
        edges.push(e);
      }
    }
    commit({ ...g, nodes: [...g.nodes, node], edges });
    setSelected(new Set([id]));
    setPane("step");
  };

  const addNote = () => {
    setMenu(null);
    const g = latest.current.graph;
    let k = g.notes.length + 1;
    while (g.notes.some((n) => n.id === `n${k}`)) k++;
    const c = viewCenter();
    commit({ ...g, notes: [...g.notes, { id: `n${k}`, text: "", position: { x: c.x, y: c.y - 120 }, size: { w: 220, h: 120 } }] });
  };

  const updateNode = (n: FlowNode) => {
    const g = latest.current.graph;
    commit({ ...g, nodes: g.nodes.map((x) => (x.id === n.id ? n : x)) }, `node:${n.id}`);
  };

  const renameNode = (from: string, to: string): boolean => {
    const g = latest.current.graph;
    if (!/^[A-Za-z][A-Za-z0-9_]{0,39}$/.test(to) || ["sys", "loop", "item", "index"].includes(to) || g.nodes.some((n) => n.id === to)) return false;
    const re = new RegExp(`\\{\\{(\\s*)${from}(?=[.\\s}])`, "g");
    const fix = (v: unknown) => JSON.parse(JSON.stringify(v).replace(re, (_m, sp) => `{{${sp}${to}`));
    const nodes = g.nodes.map((n) => ({
      ...n,
      id: n.id === from ? to : n.id,
      parent: n.parent === from ? to : n.parent,
      data: fix(n.data),
    }));
    const edges = g.edges.map((e) => {
      const x = { ...e, source: e.source === from ? to : e.source, target: e.target === from ? to : e.target };
      return { ...x, id: edgeId(x) };
    });
    commit({ ...g, nodes, edges });
    setSelected(new Set([to]));
    return true;
  };

  const duplicate = () => {
    const g = latest.current.graph;
    const n = g.nodes.find((x) => selected.has(x.id));
    if (!n || n.type === "start" || n.type === "loop") return;
    const id = newNodeId(g, n.type);
    const copy: FlowNode = { ...structuredClone(n), id, title: `${n.title} 2`, position: { x: n.position.x + 40, y: n.position.y + 60 } };
    commit({ ...g, nodes: [...g.nodes, copy] });
    setSelected(new Set([id]));
  };

  const tidy = async () => {
    const before = latest.current.graph;
    const laid = await autoLayoutAsync(before);
    // Someone edited while the worker was busy: the layout is of an older graph, leave it.
    if (latest.current.graph !== before) return;
    commit(laid);
    requestAnimationFrame(() => rf.fitView({ padding: 0.2, maxZoom: 1, duration: 300 }));
  };

  // ---- keys ----
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const el = e.target as HTMLElement;
      if (el.closest("input, textarea, select, [contenteditable]")) return;
      const mod = e.ctrlKey || e.metaKey;
      if (mod && e.key.toLowerCase() === "z" && !e.shiftKey) {
        e.preventDefault();
        undo();
      } else if (mod && (e.key.toLowerCase() === "y" || (e.key.toLowerCase() === "z" && e.shiftKey))) {
        e.preventDefault();
        redo();
      } else if (mod && e.key.toLowerCase() === "d") {
        e.preventDefault();
        duplicate();
      } else if (e.shiftKey && e.key.toLowerCase() === "l" && canEdit) {
        e.preventDefault();
        tidy();
      } else if (e.key === "Escape") {
        setMenu(null);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  // ---- publish ----
  const publish = async () => {
    setPublishing(true);
    setNotice(null);
    try {
      window.clearTimeout(timer.current);
      if (!(await saveNow())) return;
      const f = await api.publishFlow(orbit.id, flowId);
      setFlow({ ...f, graph: undefined });
      latest.current.flow = f;
      setNotice(ft.published(f.live?.number ?? 1));
    } catch (e) {
      if (e instanceof ApiError && e.code === "flow_invalid") setMenu("check");
      setNotice(errorText(t, e));
    } finally {
      setPublishing(false);
    }
  };

  const beforeRun = async () => {
    window.clearTimeout(timer.current);
    const ok = await saveNow();
    const f = latest.current.flow;
    if (!ok || !f) return false;
    return !(f.issues ?? []).some((i) => i.severity === "error");
  };

  const focusNode = (id: string) => {
    const n = rf.getInternalNode(id);
    if (!n) return;
    setSelected(new Set([id]));
    const p = n.internals.positionAbsolute;
    rf.setCenter(p.x + (n.measured.width ?? NODE_W) / 2, p.y + (n.measured.height ?? 80) / 2, { zoom: Math.max(rf.getZoom(), 0.9), duration: 300 });
  };

  useEffect(() => {
    if (!notice) return;
    const id = window.setTimeout(() => setNotice(null), 4000);
    return () => window.clearTimeout(id);
  }, [notice]);

  if (loadError) {
    return (
      <main className="studio">
        <p className="form-error studio-load-error">{loadError}</p>
        <button className="btn btn-quiet" onClick={onClose}>
          ← {ft.back}
        </button>
      </main>
    );
  }
  if (!flow) return <main className="studio" aria-busy="true" />;

  const one = selected.size === 1 ? graph.nodes.find((n) => selected.has(n.id)) : undefined;
  const status = flow.live ? (flow.changed ? ft.liveChanged(flow.live.number) : ft.live(flow.live.number)) : ft.notLive;
  const palette = KINDS.filter((k) => (flow.kind === "chat" ? !k.flowOnly : !k.chatOnly) && k.type !== "start" && (!k.needsPython || python));
  const groups = [...new Set(palette.map((k) => k.group))];

  return (
    <main className="studio flow-studio">
      <header className="studio-head">
        <button className="btn-text studio-back" onClick={() => saveNow().finally(onClose)}>
          ← {ft.back}
        </button>
        <input
          className="studio-name"
          aria-label={t.flows.name}
          value={name}
          maxLength={80}
          readOnly={!canEdit}
          onChange={(e) => {
            setName(e.target.value);
            latest.current.name = e.target.value;
            if (e.target.value.trim()) scheduleSave();
          }}
        />
        <span className={`save-state save-${save}`} role="status">
          {save === "saving" ? ft.saving : save === "saved" ? ft.saved : save === "error" ? ft.saveFailed : ""}
        </span>
        <div className="publish-box">
          <button className="btn-text" onClick={() => setMenu(menu === "share" ? null : "share")} aria-expanded={menu === "share"}>
            {lt.share}
          </button>
          <button className="btn-text" onClick={() => setMenu(menu === "triggers" ? null : "triggers")} aria-expanded={menu === "triggers"}>
            {tt.button}
          </button>
          <button className="btn-text" onClick={() => setMenu(menu === "api" ? null : "api")} aria-expanded={menu === "api"}>
            {ft.apiButton}
          </button>
          <button className="btn-text" onClick={() => setMenu(menu === "versions" ? null : "versions")} aria-expanded={menu === "versions"}>
            {ft.versions}
          </button>
          <span className={`publish-status ${flow.live && !flow.changed ? "is-live" : ""}`}>
            <span className="publish-dot" aria-hidden="true" />
            {status}
          </span>
          {canEdit && (
            <button className="btn btn-primary" disabled={publishing || errors.length > 0 || save === "conflict" || (Boolean(flow.live) && !flow.changed)} onClick={publish}>
              {publishing ? ft.publishing : ft.publish}
            </button>
          )}
        </div>
      </header>

      {save === "conflict" && (
        <div className="flow-banner" role="alert">
          <span>{ft.conflict}</span>
          <button className="btn btn-quiet" onClick={load}>
            {ft.loadLatest}
          </button>
        </div>
      )}

      <div className="flow-body">
        <section className="flow-canvas">
          <ReactFlow
            nodes={nodes}
            edges={edges}
            nodeTypes={nodeTypes}
            onNodesChange={onNodesChange}
            onEdgesChange={onEdgesChange}
            onNodeDragStop={onNodeDragStop}
            onSelectionDragStop={finishDrag}
            onConnect={onConnect}
            isValidConnection={isValidConnection}
            onDelete={({ nodes: ns, edges: es }) => removeItems(ns.map((n) => n.id), es.map((e) => e.id))}
            onPaneClick={() => {
              setMenu(null);
              setSelected(new Set());
            }}
            nodesConnectable={canEdit}
            elementsSelectable
            deleteKeyCode={canEdit ? ["Delete", "Backspace"] : null}
            multiSelectionKeyCode="Shift"
            minZoom={0.2}
            maxZoom={1.8}
            snapToGrid
            snapGrid={[8, 8]}
            proOptions={{ hideAttribution: true }}
            fitView
          >
            <Background variant={BackgroundVariant.Dots} gap={24} size={1.4} />
          </ReactFlow>

          <div className="flow-toolbar" role="toolbar">
            {canEdit && (
              <button className="btn btn-primary tool-add" aria-expanded={menu === "add"} onClick={() => setMenu(menu === "add" ? null : "add")}>
                + {ft.addStep}
              </button>
            )}
            {canEdit && (
              <>
                <button className="btn-icon" title={ft.undo} aria-label={ft.undo} disabled={!past.current.length} onClick={undo}>
                  <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                    <path d="M6 4 2.5 7.5 6 11M3 7.5h7.5a4 4 0 0 1 0 8H8" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
                  </svg>
                </button>
                <button className="btn-icon" title={ft.redo} aria-label={ft.redo} disabled={!future.current.length} onClick={redo}>
                  <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                    <path d="M12 4l3.5 3.5L12 11M15 7.5H7.5a4 4 0 0 0 0 8H10" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
                  </svg>
                </button>
                <button className="btn-icon" title={ft.layout} aria-label={ft.layout} onClick={tidy}>
                  <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                    <rect x="2" y="3" width="5" height="4" rx="1" fill="none" stroke="currentColor" strokeWidth="1.5" />
                    <rect x="11" y="3" width="5" height="4" rx="1" fill="none" stroke="currentColor" strokeWidth="1.5" />
                    <rect x="11" y="11" width="5" height="4" rx="1" fill="none" stroke="currentColor" strokeWidth="1.5" />
                    <path d="M7 5h4M9 5v8h2" fill="none" stroke="currentColor" strokeWidth="1.5" />
                  </svg>
                </button>
                <button className="btn-icon" title={ft.addNote} aria-label={ft.addNote} onClick={addNote}>
                  <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                    <path d="M3 3h12v8l-4 4H3z M11 15v-4h4" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinejoin="round" />
                  </svg>
                </button>
              </>
            )}
            <button className="btn-icon" title={ft.fit} aria-label={ft.fit} onClick={() => rf.fitView({ padding: 0.2, maxZoom: 1, duration: 300 })}>
              <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                <path d="M2.5 6.5v-4h4M11.5 2.5h4v4M15.5 11.5v4h-4M6.5 15.5h-4v-4" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
              </svg>
            </button>
            <button
              className="check-button"
              data-state={errors.length ? "error" : issues.length ? "warning" : "ok"}
              aria-expanded={menu === "check"}
              onClick={() => setMenu(menu === "check" ? null : "check")}
            >
              <span className="check-dot" aria-hidden="true" />
              {ft.checklist}
              {issues.length > 0 && <span className="tab-count">{issues.length}</span>}
            </button>
          </div>

          <AnimatePresence>
            {menu === "add" && (
              <m.div className="flow-pop palette" initial={{ opacity: 0, y: -6 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -6 }} transition={{ duration: 0.15 }}>
                {groups.map((gname) => (
                  <div key={gname} className="palette-group">
                    <p className="palette-title">{ft.groups[gname]}</p>
                    {palette
                      .filter((k) => k.group === gname)
                      .map((k) => (
                        <button key={k.type} className="palette-item" data-group={k.group} onClick={() => addNode(k.type)}>
                          <span className="node-glyph">
                            <Glyph type={k.type} />
                          </span>
                          <span>
                            <span className="palette-name">{ft.kinds[k.type][0]}</span>
                            <span className="muted">{ft.kinds[k.type][1]}</span>
                          </span>
                        </button>
                      ))}
                  </div>
                ))}
              </m.div>
            )}
            {menu === "check" && (
              <m.div className="flow-pop checklist" initial={{ opacity: 0, y: -6 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -6 }} transition={{ duration: 0.15 }}>
                {issues.length === 0 ? (
                  <p className="muted">{ft.allGood}</p>
                ) : (
                  <ul>
                    {issues.map((i, k) => {
                      const n = graph.nodes.find((x) => x.id === i.node);
                      return (
                        <li key={k} data-severity={i.severity}>
                          <button
                            onClick={() => {
                              if (n) {
                                focusNode(n.id);
                                setPane("step");
                              }
                              setMenu(null);
                            }}
                          >
                            <span className="issue-node">{n ? n.title : ft.checklist}</span>
                            <span>
                              {ft.issue[i.code] ?? i.message}
                              {i.ref ? ` (${i.ref})` : i.field ? `: ${fieldLabel(ft, i.field)}` : ""}
                            </span>
                          </button>
                        </li>
                      );
                    })}
                  </ul>
                )}
              </m.div>
            )}
            {menu === "share" && (
              <FlowShare orbitId={orbit.id} flow={flow} canEdit={canEdit} onChange={(pub) => setFlow((cur) => (cur ? { ...cur, public: pub } : cur))} />
            )}
            {menu === "triggers" && <Triggers orbitId={orbit.id} flow={flow} graph={graph} canEdit={canEdit} />}
            {menu === "api" && <FlowApi orbitId={orbit.id} flow={flow} graph={graph} canEdit={canEdit} />}
            {menu === "versions" && <Versions orbitId={orbit.id} flowId={flowId} canEdit={canEdit} draft={graph} onRestore={(f) => {
              setMenu(null);
              past.current = [...past.current, latest.current.graph];
              setGraph(normalize(f.graph));
              setFlow({ ...f, graph: undefined });
              latest.current.flow = f;
            }} />}
          </AnimatePresence>

          <AnimatePresence>
            {notice && (
              <m.p className="flow-toast" role="status" initial={{ opacity: 0, y: 8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }}>
                {notice}
              </m.p>
            )}
          </AnimatePresence>
        </section>

        <aside className="flow-side" aria-label={pane === "step" ? ft.stepTab : ft.runTab}>
          <div className="tabs studio-tabs" role="tablist">
            <button role="tab" aria-selected={pane === "step"} onClick={() => setPane("step")} disabled={!one}>
              {ft.stepTab}
              {pane === "step" && <m.span className="tab-rule" layoutId="flow-side-rule" />}
            </button>
            <button role="tab" aria-selected={pane === "run"} onClick={() => setPane("run")}>
              {ft.runTab}
              {view.live && <span className="node-run-spin" aria-hidden="true" />}
              {pane === "run" && <m.span className="tab-rule" layoutId="flow-side-rule" />}
            </button>
          </div>
          <div className="flow-side-body">
            {pane === "step" && one ? (
              <NodePanel
                key={one.id}
                orbitId={orbit.id}
                providers={providers}
                graph={graph}
                kind={flow.kind}
                node={one}
                issues={issuesByNode.get(one.id) ?? []}
                readOnly={!canEdit}
                onChange={updateNode}
                onRename={renameNode}
                onDelete={() => removeItems([one.id], [])}
                onDuplicate={duplicate}
                flowId={flowId}
                view={view}
                beforeRun={beforeRun}
              />
            ) : (
              <RunPanel
                orbitId={orbit.id}
                flow={flow}
                graph={graph}
                blocked={errors.length > 0 || save === "conflict"}
                beforeRun={beforeRun}
                view={view}
                onView={setView}
                onFocusNode={focusNode}
                canRespond={canEdit}
              />
            )}
          </div>
        </aside>
      </div>
    </main>
  );
}

function Versions({ orbitId, flowId, canEdit, draft, onRestore }: { orbitId: string; flowId: string; canEdit: boolean; draft: FlowGraph; onRestore: (f: Flow) => void }) {
  const ft = useFlowText();
  const { t, lang } = useI18n();
  const [list, setList] = useState<FlowVersion[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [compare, setCompare] = useState<string | null>(null);
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  useEffect(() => {
    api.flowVersions(orbitId, flowId).then(setList, (e) => setError(errorText(t, e)));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbitId, flowId]);
  return (
    <m.div className="flow-pop versions" data-compare={compare !== null || undefined} initial={{ opacity: 0, y: -6 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -6 }} transition={{ duration: 0.15 }}>
      {error && <p className="form-error">{error}</p>}
      {compare !== null && list ? (
        <VersionCompare orbitId={orbitId} flowId={flowId} versions={list} draft={draft} initialFrom={compare} onBack={() => setCompare(null)} />
      ) : (
        <>
          {list && list.length === 0 && <p className="muted">{ft.noVersions}</p>}
          <ul>
            {list?.map((v) => (
              <li key={v.id}>
                <span>
                  <strong>v{v.number}</strong> <span className="muted">{when.format(new Date(v.published_at))}</span>
                </span>
                <span className="versions-actions">
                  <button className="btn-text" onClick={() => setCompare(v.id)}>
                    {ft.compare}
                  </button>
                  {canEdit && (
                    <button className="btn-text" onClick={() => api.restoreFlow(orbitId, flowId, v.id).then(onRestore, (e) => setError(errorText(t, e)))}>
                      {ft.restore}
                    </button>
                  )}
                </span>
              </li>
            ))}
          </ul>
        </>
      )}
    </m.div>
  );
}

function FlowApi({ orbitId, flow, graph, canEdit }: { orbitId: string; flow: Flow; graph: FlowGraph; canEdit: boolean }) {
  const ft = useFlowText();
  const [error, setError] = useState<string | null>(null);
  const ops = useMemo<KeyOps>(() => {
    const start = graph.nodes.find((n) => n.type === "start" && !n.parent);
    const fields = (Array.isArray(start?.data.inputs) ? start!.data.inputs : []) as { name: string; type: string }[];
    const inputs = Object.fromEntries(fields.map((f) => [f.name, f.type === "number" ? 1 : f.type === "checkbox" ? true : "…"]));
    const body =
      flow.kind === "chat"
        ? { query: ft.apiQuery, user: "client-42", ...(fields.length ? { inputs } : {}), stream: false }
        : { inputs, stream: false };
    return {
      id: flow.id,
      list: () => api.flowKeys(orbitId, flow.id),
      create: (name) => api.createFlowKey(orbitId, flow.id, name),
      remove: (keyId) => api.deleteFlowKey(orbitId, flow.id, keyId),
      placeholder: "mf-…",
      example: (key) =>
        [
          `curl ${location.origin}/api/v1/service/flows/run \\`,
          `  -H "Authorization: Bearer ${key}" \\`,
          `  -H "Content-Type: application/json" \\`,
          `  -d '${JSON.stringify(body).replace(/'/g, "'\\''")}'`,
        ].join("\n"),
    };
  }, [orbitId, flow.id, flow.kind, graph.nodes, ft]);
  return (
    <m.div className="flow-pop flow-api" initial={{ opacity: 0, y: -6 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -6 }} transition={{ duration: 0.15 }}>
      {!flow.live && <p className="access-note">{ft.apiNeedsPublish}</p>}
      <ApiKeys ops={ops} canEdit={canEdit} onError={setError} />
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </m.div>
  );
}
