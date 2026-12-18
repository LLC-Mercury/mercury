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
import { EnvPanel } from "./EnvPanel";
import { useEnvText } from "./envStrings";
import type { EnvVar } from "./envModel";
import { ApiError, api, type Flow, type FlowEdge, type FlowGraph, type FlowIssue, type FlowNode, type FlowVersion, type Orbit, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { autoLayoutAsync } from "./layout";
import { edgeId, handlesOf, KINDS, kindOf, LOOP_PAD, newNodeId, NODE_W, sortForCanvas } from "./model";
import { markNodes } from "./runModel";
import { Glyph, nodeTypes, type NoteData, type StepData } from "./NodeCard";
import { NodePanel } from "./NodePanel";
import { VersionCompare } from "./VersionCompare";
import { RunPanel, type RunView } from "./RunPanel";
import type { Overrides } from "./varModel";
import { fieldLabel, useFlowText } from "./strings";
import { AccessPoint } from "../launch/AccessPoint";
import { AnnotationsPage } from "../launch/Annotations";
import { deepEq } from "./collab/doc";
import { saveDraft } from "./collab/net";
import { PeerBar, RemoteCursors } from "./collab/Presence";
import { CollabRoom, type PeerView, type RoomEvents } from "./collab/room";
import { useCollabText } from "./collab/strings";
import { appPath, navigate, orbitPath, setQuery, useSearch, useTitle } from "../router";
import { NotFound } from "../router/NotFound";
import { AppFrame, type AppNavProps, type AppSection } from "../shell/AppNav";
import { useShellText } from "../shell/shellStrings";
import { Icon } from "../shell/icons";
import { PublishMenu } from "../shell/PublishMenu";
import { useAppMenu } from "../shell/appActions";
import { AppLogsPage, AppMetricsPage } from "../launch/AppInsights";
import { placeSnippet } from "./snippets/place";
import { extractFragment, type Snippet } from "./snippets/snippetModel";
import { useSnippetText } from "./snippets/snippetStrings";
import { scopeVariables, SnippetDialogs, SnippetPaletteGroup, type SnippetDialog } from "./snippets/SnippetUI";

type Props = {
  orbit: Orbit;
  flowId: string;
  providers: Provider[];
  /** The section from the URL (access, logs, annotations, monitoring); absent: the editor. */
  view?: string;
  /** The orbit as the logs and metrics may see it; absent when the role has no access to them. */
  insights?: Orbit;
  onClose: () => void;
};
type SaveState = "idle" | "saving" | "saved" | "error" | "conflict";

export default function FlowEditor(props: Props) {
  return (
    <ReactFlowProvider>
      <Editor {...props} />
    </ReactFlowProvider>
  );
}

const emptyGraph: FlowGraph = { nodes: [], edges: [], notes: [] };

/** An outline in the color of each person who has the step selected. */
function peerRing(colors?: string[]): React.CSSProperties {
  if (!colors?.length) return {};
  return { borderRadius: 12, boxShadow: colors.map((c, i) => `0 0 0 ${3 + i * 3}px ${c}`).join(", ") };
}

function normalize(g?: FlowGraph): FlowGraph {
  return { nodes: g?.nodes ?? [], edges: g?.edges ?? [], notes: g?.notes ?? [] };
}

function Editor({ orbit, flowId, providers, view: section, insights, onClose }: Props) {
  const ft = useFlowText();
  const et = useEnvText();
  const ct = useCollabText();
  const st = useShellText();
  const { t } = useI18n();
  const rf = useReactFlow();
  const isEditor = orbit.role !== "viewer";
  // The shared document must be ready before anyone edits (a moment after opening).
  const [ready, setReady] = useState(false);
  const canEdit = isEditor && ready;

  const [flow, setFlow] = useState<Flow | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [graph, setGraph] = useState<FlowGraph>(emptyGraph);
  // The draft's environment variables (secrets masked). They are not part of the shared document: PUT /env changes them.
  const [env, setEnv] = useState<EnvVar[]>([]);
  const [name, setName] = useState("");
  // The canvas is the editor (the run history, variables and versions are panels of it);
  // every other section is a page.
  const sectionId = section ?? "editor";
  const onCanvas = sectionId === "editor";
  const base = appPath(orbit.id, flowId);
  const sections: AppSection[] = [
    { id: "editor", to: base, label: st.secOrchestrate, icon: "flows" },
    { id: "access", to: appPath(orbit.id, flowId, "access"), label: st.secAccessPoint, icon: "key" },
    ...(insights ? [{ id: "logs", to: appPath(orbit.id, flowId, "logs"), label: st.secJournal, icon: "chat" } as const] : []),
    ...(flow?.kind === "chat" ? [{ id: "annotations", to: appPath(orbit.id, flowId, "annotations"), label: st.secAnnotations, icon: "annotate" } as const] : []),
    ...(insights ? [{ id: "monitoring", to: appPath(orbit.id, flowId, "monitoring"), label: st.secMonitoring, icon: "pulse" } as const] : []),
  ];
  const current = sections.find((x) => x.id === sectionId);
  useTitle(name && current ? `${current.label} — ${name}` : name);
  // Keys and the canvas's own listeners must not act while another section is shown.
  const onCanvasRef = useRef(onCanvas);
  onCanvasRef.current = onCanvas;
  // fitView on a hidden canvas fits to nothing: remember to do it when the canvas shows.
  const fitPending = useRef(!onCanvas);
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
  const [menu, setMenu] = useState<"add" | "check" | "versions" | "env" | null>(null);
  const sn = useSnippetText();
  const [snippetDlg, setSnippetDlg] = useState<SnippetDialog>(null);
  // An old link to the versions asks for the panel; the history and the variables are read by the run panel.
  const search = useSearch();
  useEffect(() => {
    if (search.get("panel") === "versions") {
      setMenu("versions");
      setQuery({ panel: null }, { replace: true });
    }
  }, [search]);
  const [view, setView] = useState<RunView>({ nodes: [], live: false });
  // Values changed in the variable inspector: inputs for single-step runs only, never saved.
  const [overrides, setOverrides] = useState<Overrides>({});
  // Reopening the editor shows the values of the latest console test run of the draft.
  useEffect(() => {
    let live = true;
    api
      .flowDraftRun(orbit.id, flowId)
      .then((d) => {
        if (!live || !d) return;
        setView((v) => (v.live || v.result || v.nodes.length > 0 ? v : { nodes: d.nodes, result: d, live: false }));
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [orbit.id, flowId]);
  const [publishing, setPublishing] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const dragStart = useRef<FlowGraph | null>(null);

  // ---- live editing: the room, who is here ----
  const roomRef = useRef<CollabRoom | null>(null);
  const [room, setRoom] = useState<CollabRoom | null>(null);
  const [peers, setPeers] = useState<PeerView[]>([]);
  const [online, setOnline] = useState(true);
  const [roomFull, setRoomFull] = useState(false);
  const loadSeq = useRef(0);
  const wasLeader = useRef(true);
  // The draft as the server has it, as far as this tab knows: the base of a merge with outside writes.
  const baseGraph = useRef<FlowGraph>(emptyGraph);
  const evRef = useRef<RoomEvents>(null as unknown as RoomEvents);

  // ---- load ----
  const load = useCallback(() => {
    const my = ++loadSeq.current;
    roomRef.current?.stop();
    roomRef.current = null;
    setRoom(null);
    setReady(false);
    api.flow(orbit.id, flowId).then(
      (f) => {
        if (my !== loadSeq.current) return;
        setFlow(f);
        setName(f.name);
        setEnv(f.graph?.env ?? []);
        const g = normalize(f.graph);
        setGraph(g);
        latest.current.graph = g;
        latest.current.name = f.name;
        baseGraph.current = g;
        lastCommit.current = null;
        setSave("idle");
        dirty.current = false;
        if (onCanvasRef.current) requestAnimationFrame(() => rf.fitView({ padding: 0.2, maxZoom: 1 }));
        else fitPending.current = true;
        const r = new CollabRoom({
          orbitId: orbit.id,
          flowId,
          canEdit: orbit.role !== "viewer",
          initial: { graph: g, name: f.name, revision: f.revision },
          rev: () => latest.current.flow?.revision ?? f.revision,
          ev: {
            ready: (a, b) => evRef.current.ready(a, b),
            graph: (a, b) => evRef.current.graph(a, b),
            peers: (a, b) => evRef.current.peers(a, b),
            history: () => evRef.current.history(),
            saved: (a) => evRef.current.saved(a),
            external: (a) => evRef.current.external(a),
            online: (a) => evRef.current.online(a),
            fatal: (a) => evRef.current.fatal(a),
          },
        });
        roomRef.current = r;
        setRoom(r);
        r.start();
      },
      (e) => setLoadError(errorText(t, e)),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, orbit.role, flowId]);
  useEffect(load, [load]);
  useEffect(
    () => () => {
      loadSeq.current++;
      const r = roomRef.current;
      if (r) {
        void r.flushNow();
        r.stop();
      }
    },
    [],
  );

  // ---- saving ----
  // One person in the room (the leader: the editor with the lowest session) saves the draft;
  // the others only edit the shared document. Anyone saves when about to run or publish.
  const dirty = useRef(false);
  const changedAt = useRef(0);
  const saving = useRef<Promise<boolean> | null>(null);
  const latest = useRef({ graph, name, flow });
  latest.current = { graph, name, flow };
  const timer = useRef<number | undefined>(undefined);
  const saveRef = useRef<SaveState>(save);
  saveRef.current = save;
  const metaTimer = useRef(0);

  // Reads the draft again after someone else saved it, for the status, the checklist and the revision.
  const refreshMeta = useCallback(() => {
    if (metaTimer.current) return;
    metaTimer.current = window.setTimeout(() => {
      metaTimer.current = 0;
      api.flow(orbit.id, flowId).then(
        (f) => {
          if (f.revision < (latest.current.flow?.revision ?? 0)) return;
          latest.current.flow = { ...f, graph: undefined };
          setFlow({ ...f, graph: undefined });
          setEnv(f.graph?.env ?? []);
        },
        () => {},
      );
    }, 3000);
  }, [orbit.id, flowId]);

  // The draft was changed outside the room (the API, another tool): read it and merge it into the
  // shared document with a three-way merge, so nobody sees a conflict dialog.
  const reconcile = useCallback(async (): Promise<boolean> => {
    const r = roomRef.current;
    if (!r) return false;
    try {
      const theirs = await api.flow(orbit.id, flowId);
      const tg = normalize(theirs.graph);
      setEnv(theirs.graph?.env ?? []);
      r.mergeDraft(baseGraph.current, tg, theirs.name);
      baseGraph.current = tg;
      const meta = { ...theirs, graph: undefined };
      latest.current.flow = meta;
      setFlow(meta);
      await new Promise((res) => setTimeout(res, 0)); // let the merged graph reach the screen
      dirty.current = true;
      return true;
    } catch {
      return false;
    }
  }, [orbit.id, flowId]);

  const saveNow = useCallback(
    async (force = false, attempt = 0): Promise<boolean> => {
      if (saving.current) {
        await saving.current;
        if (!dirty.current) return true;
      }
      const f = latest.current.flow;
      const r = roomRef.current;
      if (!f || !isEditor || !dirty.current) return true;
      if (r && !r.leader && !force) return true;
      dirty.current = false;
      setSave("saving");
      const sent = latest.current.graph;
      let conflicted = false;
      const p = saveDraft<Flow>(orbit.id, f.id, r?.session ?? "", { revision: f.revision, graph: sent, name: latest.current.name })
        .then((next) => {
          setFlow((cur) => (cur ? { ...next, graph: undefined } : next));
          latest.current.flow = next;
          baseGraph.current = sent;
          setSave(dirty.current ? "saving" : "saved");
          return true;
        })
        .catch((e) => {
          if (e instanceof ApiError && e.code === "flow_conflict") conflicted = true;
          else setSave("error");
          dirty.current = true;
          return false;
        })
        .finally(() => {
          saving.current = null;
        });
      saving.current = p;
      const ok = await p;
      if (conflicted) {
        if (attempt < 3 && (await reconcile())) return saveNow(true, attempt + 1);
        setSave("conflict");
        return false;
      }
      if (ok && dirty.current) return saveNow(force, attempt);
      return ok;
    },
    [orbit.id, isEditor, reconcile],
  );

  const scheduleSave = useCallback(() => {
    if (!isEditor) return;
    dirty.current = true;
    changedAt.current = Date.now();
    if (!(roomRef.current?.leader ?? true)) return;
    setSave((s) => (s === "conflict" ? s : "saving"));
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => {
      if (latest.current.flow && saveRef.current !== "conflict") void saveNow();
    }, 700);
  }, [isEditor, saveNow]);

  // Save on leave.
  useEffect(() => {
    const onHide = () => {
      void roomRef.current?.flushNow(true);
      if (dirty.current) void saveNow();
    };
    window.addEventListener("pagehide", onHide);
    return () => window.removeEventListener("pagehide", onHide);
  }, [saveNow]);

  // Leaving the canvas for another section saves like leaving the page does; the editor stays
  // mounted (room, autosave, unsaved edits), so coming back finds everything as it was.
  useEffect(() => {
    if (onCanvas) {
      if (fitPending.current) {
        fitPending.current = false;
        requestAnimationFrame(() => rf.fitView({ padding: 0.2, maxZoom: 1 }));
      }
      return;
    }
    void roomRef.current?.flushNow();
    if (dirty.current) void saveNow();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [onCanvas]);

  // What the room tells us.
  const showRemote = (g: FlowGraph, n: string) => {
    latest.current.graph = g;
    setGraph(g);
    if (n !== latest.current.name) {
      latest.current.name = n;
      setName(n);
    }
    setHistoryTick((x) => x + 1);
  };
  evRef.current = {
    ready: (g, n) => {
      showRemote(g, n);
      setReady(true);
      if (!deepEq(g, baseGraph.current)) scheduleSave(); // a room with edits nobody saved yet
    },
    graph: (g, n) => {
      showRemote(g, n);
      scheduleSave();
    },
    peers: (list, isLeader) => {
      setPeers(list);
      // The last leader left: the draft may hold less than the shared document.
      if (isLeader && !wasLeader.current && !deepEq(latest.current.graph, baseGraph.current)) scheduleSave();
      wasLeader.current = isLeader;
    },
    history: () => setHistoryTick((x) => x + 1),
    saved: (rev) => {
      setFlow((cur) => (cur && cur.revision < rev ? { ...cur, revision: rev } : cur));
      if (latest.current.flow && latest.current.flow.revision < rev) latest.current.flow = { ...latest.current.flow, revision: rev };
      refreshMeta();
      // Someone else saved what we both see: nothing of ours is waiting, unless we kept editing.
      window.setTimeout(() => {
        if (!roomRef.current?.leader && Date.now() - changedAt.current > 1500) dirty.current = false;
      }, 1700);
    },
    external: () => {
      if (roomRef.current?.leader) void reconcile().then((ok) => ok && saveNow());
      else refreshMeta();
    },
    online: setOnline,
    fatal: (code) => {
      roomRef.current?.stop();
      if (code === "collab_room_full") setRoomFull(true);
    },
  };

  // ---- history ----
  // Writes the editor's graph to the screen and into the shared document.
  const put = useCallback((next: FlowGraph) => {
    latest.current.graph = next;
    setGraph(next);
    roomRef.current?.push(next, latest.current.name);
  }, []);

  // Undo and redo belong to this tab: they only take back what this person did.
  const commit = useCallback(
    (next: FlowGraph, key?: string) => {
      if (!canEdit) return;
      const now = Date.now();
      const coalesce = key && lastCommit.current?.key === key && now - lastCommit.current.at < 900;
      if (!coalesce) roomRef.current?.stopCapturing();
      lastCommit.current = key ? { key, at: now } : null;
      put(next);
      setHistoryTick((x) => x + 1);
      scheduleSave();
    },
    [canEdit, scheduleSave, put],
  );

  const undo = useCallback(() => {
    lastCommit.current = null;
    roomRef.current?.undo();
  }, []);

  const redo = useCallback(() => {
    lastCommit.current = null;
    roomRef.current?.redo();
  }, []);

  // Others see which steps this person has selected.
  useEffect(() => {
    room?.setAware({ selected: [...selected].filter((id) => !id.startsWith("note:")) });
  }, [selected, room]);

  const peerColors = useMemo(() => {
    const m = new Map<string, string[]>();
    for (const p of peers) if (!p.you) for (const id of p.selected) m.set(id, [...(m.get(id) ?? []), p.color]);
    return m;
  }, [peers]);

  // ---- derived ----
  const issues = useMemo(() => flow?.issues ?? [], [flow?.issues]);
  const errors = issues.filter((i) => i.severity === "error");
  const issuesByNode = useMemo(() => {
    const m = new Map<string, FlowIssue[]>();
    for (const i of issues) if (i.node) m.set(i.node, [...(m.get(i.node) ?? []), i]);
    return m;
  }, [issues]);

  const marks = useMemo(() => markNodes(view.nodes), [view.nodes]);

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
      const internal = rf.getInternalNode(n.id);
      const previous = internal?.internals.userNode.data as StepData | undefined;
      const before = previous?.node;
      // Position changes must retain the measured size and handles so React Flow keeps drawing the node.
      const sameContent = before && before.type === n.type && before.title === n.title
        && before.data === n.data && before.on_error === n.on_error && before.size === n.size
        && previous.run === data.run && previous.errors === data.errors && previous.warnings === data.warnings;
      return {
        id: n.id,
        type: isLoop ? "loop" : "step",
        position: n.position,
        parentId: n.parent || undefined,
        extent: n.parent ? ("parent" as const) : undefined,
        measured: sameContent ? internal?.measured : undefined,
        data,
        selected: selected.has(n.id),
        deletable: n.type !== "start" && canEdit,
        draggable: canEdit,
        style: { ...(isLoop ? { width: n.size?.w ?? 420, height: n.size?.h ?? 240 } : { width: NODE_W }), ...peerRing(peerColors.get(n.id)) },
        zIndex: isLoop ? 0 : 1,
      } satisfies Node;
    });
    for (const note of graph.notes) {
      const id = `note:${note.id}`;
      const internal = rf.getInternalNode(id);
      const previous = internal?.internals.userNode.data as NoteData | undefined;
      const data: NoteData = {
        note,
        readOnly: !canEdit,
        onText: (id, text) => {
          const g = latest.current.graph;
          commit({ ...g, notes: g.notes.map((x) => (x.id === id ? { ...x, text } : x)) }, `note:${id}`);
        },
      };
      out.unshift({
        id,
        type: "note",
        position: note.position,
        measured: previous?.note.size === note.size ? internal?.measured : undefined,
        data,
        selected: selected.has(id),
        style: { width: note.size.w, height: note.size.h },
        zIndex: -1,
        draggable: canEdit,
        deletable: canEdit,
      });
    }
    return out;
  }, [graph, marks, issuesByNode, selected, canEdit, commit, peerColors, rf]);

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
          if (c.dragging && !dragStart.current) {
            dragStart.current = g;
            roomRef.current?.stopCapturing();
          }
          moved = true;
          const pos = { x: Math.round(c.position.x), y: Math.round(c.position.y) };
          if (c.id.startsWith("note:")) {
            const id = c.id.slice(5);
            g = { ...g, notes: g.notes.map((n) => (n.id === id ? { ...n, position: pos } : n)) };
          } else g = { ...g, nodes: g.nodes.map((n) => (n.id === c.id ? { ...n, position: pos } : n)) };
        } else if (c.type === "dimensions" && c.resizing && c.dimensions) {
          if (!dragStart.current) {
            dragStart.current = g;
            roomRef.current?.stopCapturing();
          }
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
      if ((moved || resized) && canEdit) put(g);
    },
    [selected, canEdit, put],
  );

  const finishDrag = useCallback(() => {
    if (!dragStart.current) return;
    dragStart.current = null;
    roomRef.current?.stopCapturing();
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
          put({ ...g, nodes, edges });
        }
      }
      finishDrag();
    },
    [rf, finishDrag, put],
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
    if (!/^[A-Za-z][A-Za-z0-9_]{0,39}$/.test(to) || ["sys", "env", "loop", "item", "index"].includes(to) || g.nodes.some((n) => n.id === to)) return false;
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

  // ---- snippets: save the selected steps, insert a saved group ----
  const saveSnippetOpen = () => {
    const f = extractFragment(latest.current.graph, [...selected]);
    if (f.nodes.length === 0) setNotice(sn.noSteps);
    else setSnippetDlg({ kind: "save", ...f });
  };

  const pickSnippet = (s: Snippet) => {
    setMenu(null);
    if (s.inputs.length === 0) return insertSnippet(s, {});
    const g = latest.current.graph;
    const after = selected.size === 1 ? g.nodes.find((n) => selected.has(n.id)) : undefined;
    setSnippetDlg({ kind: "insert", snippet: s, variables: scopeVariables(g, latest.current.flow?.kind ?? "flow", after, ft.sys, env) });
  };

  const insertSnippet = (s: Snippet, mapping: Record<string, string>) => {
    setSnippetDlg(null);
    const g = latest.current.graph;
    const after = selected.size === 1 ? g.nodes.find((n) => selected.has(n.id)) : undefined;
    const r = placeSnippet(g, s, mapping, after, freeSpot(g, viewCenter()));
    commit(r.graph);
    setSelected(new Set(r.ids));
    setNotice(sn.inserted(s.name, r.unmapped));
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
      if (!onCanvasRef.current) return;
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
      if (!(await saveNow(true))) return;
      const f = await api.publishFlow(orbit.id, flowId);
      setFlow({ ...f, graph: undefined });
      latest.current.flow = f;
      setNotice(ft.published(f.live?.number ?? 1));
    } catch (e) {
      if (e instanceof ApiError && e.code === "flow_invalid") {
        setMenu("check");
        // The checklist is on the canvas.
        if (!onCanvasRef.current) navigate(base);
      }
      setNotice(errorText(t, e));
    } finally {
      setPublishing(false);
    }
  };

  const beforeRun = async () => {
    window.clearTimeout(timer.current);
    const ok = await saveNow(true);
    const f = latest.current.flow;
    if (!ok || !f) return false;
    return !(f.issues ?? []).some((i) => i.severity === "error");
  };

  const clearVars = () => {
    setView({ nodes: [], live: false });
    setOverrides({});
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

  const appMenu = useAppMenu({
    orbit,
    appId: flowId,
    kind: "flow",
    beforeDelete: () => {
      window.clearTimeout(timer.current);
      dirty.current = false;
    },
    onDeleted: onClose,
    onError: setNotice,
  });

  // The flow becomes a tool an assistant can use: a connection of kind "flow" to this flow.
  const addAsTool = async () => {
    setNotice(null);
    try {
      const existing = await api.connectors(orbit.id);
      if (existing.some((c) => c.kind === "flow" && c.config.flow_id === flowId)) return setNotice(st.pmToolExists);
      await api.createConnector(orbit.id, { kind: "flow", name: name.trim() || latest.current.name || flowId, config: { auth: "none", flow_id: flowId } });
      setNotice(st.pmToolAdded);
    } catch (e) {
      setNotice(errorText(t, e));
    }
  };

  const restoreVersion = (f: Flow) => {
    const g = normalize(f.graph);
    setEnv(f.graph?.env ?? []);
    roomRef.current?.stopCapturing();
    put(g);
    setFlow({ ...f, graph: undefined });
    latest.current.flow = f;
    baseGraph.current = g;
    dirty.current = false;
    setHistoryTick((x) => x + 1);
    setMenu(null);
  };

  const navFor = (f?: Flow | null): AppNavProps => ({
    // Save the draft, then leave: the same as the old back button did.
    back: { to: orbitPath(orbit.id, "studio"), label: st.backStudio, before: () => saveNow() },
    glyph: "flows",
    name: f ? name : undefined,
    kind: f?.kind === "chat" ? st.kindChatFlow : st.kindFlow,
    status: f ? { live: Boolean(f.live) && !f.changed, label: f.live ? (f.changed ? ft.liveChanged(f.live.number) : ft.live(f.live.number)) : ft.notLive } : undefined,
    sections,
    menu: f ? appMenu : undefined,
    activeId: current?.id ?? "editor",
    navLabel: st.appNavLabel,
  });

  if (loadError) {
    return (
      <AppFrame nav={navFor()}>
        <main className="studio">
          <p className="form-error studio-load-error">{loadError}</p>
          <button className="btn btn-quiet" onClick={onClose}>
            ← {ft.back}
          </button>
        </main>
      </AppFrame>
    );
  }
  if (!flow) {
    return (
      <AppFrame nav={navFor()}>
        <main className="studio" aria-busy="true" />
      </AppFrame>
    );
  }

  const one = selected.size === 1 ? graph.nodes.find((n) => selected.has(n.id)) : undefined;
  const status = flow.live ? (flow.changed ? ft.liveChanged(flow.live.number) : ft.live(flow.live.number)) : ft.notLive;
  const palette = KINDS.filter((k) => (flow.kind === "chat" ? !k.flowOnly : !k.chatOnly) && k.type !== "start" && (!k.needsPython || python));
  const groups = [...new Set(palette.map((k) => k.group))];

  return (
    <AppFrame nav={navFor(flow)}>
    <main className="studio flow-studio">
      <header className="studio-head">
        <input
          className="studio-name"
          aria-label={t.flows.name}
          value={name}
          maxLength={80}
          readOnly={!canEdit}
          onChange={(e) => {
            setName(e.target.value);
            latest.current.name = e.target.value;
            roomRef.current?.push(latest.current.graph, e.target.value);
            if (e.target.value.trim()) scheduleSave();
          }}
        />
        <span className={`save-state save-${save}`} role="status">
          {save === "saving" ? ft.saving : save === "saved" ? ft.saved : save === "error" ? ft.saveFailed : ""}
        </span>
        <div className="publish-box">
          <PeerBar peers={peers} leader={room?.leader ?? false} />
          <span className={`publish-status ${flow.live && !flow.changed ? "is-live" : ""}`}>
            <span className="publish-dot" aria-hidden="true" />
            {status}
          </span>
          <PublishMenu
            publish={
              canEdit
                ? {
                    label: publishing ? ft.publishing : ft.publish,
                    disabled: publishing || errors.length > 0 || save === "conflict" || (Boolean(flow.live) && !flow.changed),
                    onClick: publish,
                  }
                : undefined
            }
            items={[
              ...(canEdit
                ? [{ id: "publish", label: st.pmPublish, icon: "upload" as const, disabled: publishing || errors.length > 0 || save === "conflict" || (Boolean(flow.live) && !flow.changed), onClick: publish }]
                : []),
              ...(flow.public?.enabled && flow.public.code ? [{ id: "open", label: st.pmOpenWebApp, icon: "external" as const, href: `/c/${flow.public.code}` }] : []),
              { id: "access", label: st.pmAccess, icon: "key" as const, to: appPath(orbit.id, flowId, "access") },
              ...(canEdit && flow.kind === "flow" && flow.live ? [{ id: "tool", label: st.pmUseAsTool, icon: "tool" as const, onClick: addAsTool }] : []),
            ]}
          />
        </div>
      </header>

      {!online && ready && (
        <div className="flow-banner" role="status">
          <span>{ct.offline}</span>
        </div>
      )}
      {roomFull && (
        <div className="flow-banner" role="alert">
          <span>{ct.roomFull}</span>
        </div>
      )}
      {save === "conflict" && (
        <div className="flow-banner" role="alert">
          <span>{ft.conflict}</span>
          <button className="btn btn-quiet" onClick={load}>
            {ft.loadLatest}
          </button>
        </div>
      )}

      {!onCanvas && notice && (
        <div className="flow-banner" role="status">
          <span>{notice}</span>
        </div>
      )}

      {!onCanvas && (
        <div className="app-page flow-page">
          {!current || ((sectionId === "logs" || sectionId === "monitoring") && !insights) ? (
            <NotFound what="tab" back={base} />
          ) : (
            <>
              <h2 className="app-page-title">{current.label}</h2>
              {sectionId === "access" && (
                <AccessPoint
                  orbit={orbit}
                  canEdit={canEdit}
                  kind="flow"
                  flow={flow}
                  graph={graph}
                  onFlowPublic={(pub) => setFlow((cur) => (cur ? { ...cur, public: pub } : cur))}
                />
              )}
              {sectionId === "annotations" && <AnnotationsPage orbitId={orbit.id} appId={flow.id} canEdit={canEdit} />}
              {sectionId === "logs" && insights && <AppLogsPage orbit={insights} appId={flow.id} kind={flow.kind === "flow" ? "flow" : "chat_flow"} />}
              {sectionId === "monitoring" && insights && <AppMetricsPage orbit={insights} appId={flow.id} />}
            </>
          )}
        </div>
      )}

      {/* Kept mounted while another section is open: the shared document, autosave and the run state live here. */}
      <div className="flow-body" hidden={!onCanvas}>
        <section
          className="flow-canvas"
          onMouseMove={(e) => {
            if (!room) return;
            const p = rf.screenToFlowPosition({ x: e.clientX, y: e.clientY });
            room.setAware({ cursor: { x: Math.round(p.x), y: Math.round(p.y) } });
          }}
          onMouseLeave={() => room?.setAware({ cursor: null })}
        >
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
            deleteKeyCode={canEdit && onCanvas ? ["Delete", "Backspace"] : null}
            multiSelectionKeyCode="Shift"
            minZoom={0.2}
            maxZoom={1.8}
            snapToGrid
            snapGrid={[8, 8]}
            proOptions={{ hideAttribution: true }}
            fitView
          >
            <Background variant={BackgroundVariant.Dots} gap={24} size={1.4} />
            <RemoteCursors room={room} />
          </ReactFlow>

          <div className="flow-toolbar" role="toolbar">
            {canEdit && (
              <button className="btn btn-primary tool-add" aria-expanded={menu === "add"} onClick={() => setMenu(menu === "add" ? null : "add")}>
                + {ft.addStep}
              </button>
            )}
            {canEdit && (
              <>
                <button className="btn-icon" title={ft.undo} aria-label={ft.undo} disabled={!room?.canUndo} onClick={undo}>
                  <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                    <path d="M6 4 2.5 7.5 6 11M3 7.5h7.5a4 4 0 0 1 0 8H8" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" strokeLinejoin="round" />
                  </svg>
                </button>
                <button className="btn-icon" title={ft.redo} aria-label={ft.redo} disabled={!room?.canRedo} onClick={redo}>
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
                <button className="btn-icon" title={sn.saveButton} aria-label={sn.saveButton} disabled={![...selected].some((id) => graph.nodes.some((n) => n.id === id && n.type !== "start"))} onClick={saveSnippetOpen}>
                  <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                    <rect x="2.5" y="2.5" width="13" height="13" rx="2.5" fill="none" stroke="currentColor" strokeWidth="1.5" strokeDasharray="3 2" />
                    <path d="M9 6v6M6 9h6" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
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
              className="btn-icon"
              title={st.tbHistory}
              aria-label={st.tbHistory}
              onClick={() => {
                setPane("run");
                setQuery({ panel: "history", run: null }, { replace: true });
              }}
            >
              <Icon name="history" />
            </button>
            <button
              className="btn-icon"
              title={st.tbVars}
              aria-label={st.tbVars}
              onClick={() => {
                setPane("run");
                setQuery({ panel: "vars", run: null }, { replace: true });
              }}
            >
              <Icon name="code" />
            </button>
            <button className="btn-icon" title={et.button} aria-label={et.button} aria-expanded={menu === "env"} onClick={() => setMenu(menu === "env" ? null : "env")}>
              <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
                <path d="M6 3C4.5 3 4 4 4 5.2v1.3C4 7.5 3.5 8.5 2.5 9c1 .5 1.5 1.5 1.5 2.5v1.3C4 14 4.5 15 6 15M12 3c1.5 0 2 1 2 2.2v1.3c0 1 .5 2 1.5 2.5-1 .5-1.5 1.5-1.5 2.5v1.3c0 1.2-.5 2.2-2 2.2" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" strokeLinejoin="round" />
                <circle cx="9" cy="9" r="1.3" fill="currentColor" />
              </svg>
            </button>
            <button className="btn-icon" title={st.tbVersions} aria-label={st.tbVersions} aria-expanded={menu === "versions"} onClick={() => setMenu(menu === "versions" ? null : "versions")}>
              <Icon name="versions" />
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
                <div className="palette-cols">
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
                <SnippetPaletteGroup orbitId={orbit.id} onPick={pickSnippet} />
                </div>
              </m.div>
            )}
            {menu === "env" && (
              <m.div key="env" initial={{ opacity: 0, y: -6 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -6 }} transition={{ duration: 0.15 }}>
                <EnvPanel
                  orbitId={orbit.id}
                  flowId={flowId}
                  kind={flow.kind}
                  canEdit={canEdit}
                  env={env}
                  beforeSave={() => {
                    window.clearTimeout(timer.current);
                    return saveNow(true);
                  }}
                  onSaved={(next, rev) => {
                    setEnv(next);
                    setFlow((cur) => (cur ? { ...cur, revision: Math.max(cur.revision, rev) } : cur));
                    if (latest.current.flow) latest.current.flow = { ...latest.current.flow, revision: Math.max(latest.current.flow.revision, rev) };
                    refreshMeta();
                  }}
                  onClose={() => setMenu(null)}
                />
              </m.div>
            )}
            {menu === "versions" && <Versions key="versions" orbitId={orbit.id} flowId={flowId} canEdit={canEdit} draft={graph} onRestore={restoreVersion} />}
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
          </AnimatePresence>

          <SnippetDialogs
            orbitId={orbit.id}
            dialog={snippetDlg}
            onClose={() => setSnippetDlg(null)}
            onSaved={(s) => {
              setSnippetDlg(null);
              setNotice(sn.saved(s.name));
            }}
            onInsert={insertSnippet}
          />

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
                env={env}
                overrides={overrides}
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
                overrides={overrides}
                onOverrides={setOverrides}
                onClearVars={clearVars}
              />
            )}
          </div>
        </aside>
      </div>
    </main>
    </AppFrame>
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
