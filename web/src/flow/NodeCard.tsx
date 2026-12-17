import { Handle, NodeResizer, Position, type Node, type NodeProps } from "@xyflow/react";
import { memo } from "react";
import type { FlowNode, FlowNote } from "../api";
import { handlesOf, kindOf, summaryOf } from "./model";
import { isPartialFailure } from "./runModel";
import { useFlowText } from "./strings";

export type RunMark = { status: string; count: number; failed?: number; ms: number };

export type StepData = {
  node: FlowNode;
  run?: RunMark;
  errors: number;
  warnings: number;
  isLive?: boolean;
};
export type NoteData = { note: FlowNote; onText: (id: string, text: string) => void; readOnly: boolean };

export type StepNodeType = Node<StepData, "step">;
export type LoopNodeType = Node<StepData, "loop">;
export type NoteNodeType = Node<NoteData, "note">;

/** A small line drawing for each kind of step. */
export function Glyph({ type }: { type: string }) {
  const p = { fill: "none", stroke: "currentColor", strokeWidth: 1.6, strokeLinecap: "round" as const, strokeLinejoin: "round" as const };
  let body;
  switch (type) {
    case "start":
      body = (
        <>
          <circle cx="9" cy="9" r="5" fill="currentColor" />
        </>
      );
      break;
    case "end":
      body = (
        <>
          <circle cx="9" cy="9" r="5.5" {...p} />
          <circle cx="9" cy="9" r="2.2" fill="currentColor" />
        </>
      );
      break;
    case "answer":
      body = <path d="M3.5 4.5h11v7h-6l-3 3v-3h-2z" {...p} />;
      break;
    case "llm":
      body = <path d="M9 2.5c3 3.6 4.6 6 4.6 8.2a4.6 4.6 0 0 1-9.2 0c0-2.2 1.6-4.6 4.6-8.2z" {...p} />;
      break;
    case "agent":
      body = (
        <>
          <path d="M8 3.5c2.6 3.1 4 5.2 4 7.1a4 4 0 0 1-8 0c0-1.9 1.4-4 4-7.1z" {...p} />
          <path d="M14 2.5v3M12.5 4h3" {...p} />
        </>
      );
      break;
    case "agent_app":
      body = (
        <>
          <circle cx="9" cy="6" r="2.5" {...p} />
          <path d="M3.5 14.5c0-3 2.4-4.8 5.5-4.8s5.5 1.8 5.5 4.8" {...p} />
        </>
      );
      break;
    case "classifier":
      body = <path d="M3 9h4l4-4.5h4M7 9l4 4.5h4M7 9h8" {...p} />;
      break;
    case "extractor":
      body = <path d="M3 4h12l-4.5 5.5v4.5l-3 1.5v-6z" {...p} />;
      break;
    case "knowledge":
      body = <path d="M3.5 4.5h11M3.5 9h11M3.5 13.5h7" {...p} />;
      break;
    case "template":
      body = <path d="M6.5 3.5c-2 0-2 1.2-2 2.6 0 1.4-.5 2.9-1.5 2.9 1 0 1.5 1.5 1.5 2.9s0 2.6 2 2.6M11.5 3.5c2 0 2 1.2 2 2.6 0 1.4.5 2.9 1.5 2.9-1 0-1.5 1.5-1.5 2.9s0 2.6-2 2.6" {...p} />;
      break;
    case "code":
      body = <path d="M6.5 5 3 9l3.5 4M11.5 5 15 9l-3.5 4" {...p} />;
      break;
    case "python":
      body = <path d="M9 3.5c-2.6 0-2.5 1.1-2.5 2.2V7h3.2v.7H5.4C4 7.7 3.2 8.7 3.2 10.3s.7 2.6 2 2.6h1.2v-1.5c0-1.2 1-2.2 2.2-2.2h2.9c1 0 1.8-.8 1.8-1.8V5.7c0-1.4-1.4-2.2-3.8-2.2zM12.6 9.4v1.4c0 1.2-1 2.2-2.2 2.2H7.5c-1 0-1.8.8-1.8 1.8v.6c0 1.4 1.4 2.1 3.3 2.1s2.5-1.1 2.5-2.2V15H8.3v-.7h4.3c1.4 0 2.2-1 2.2-2.6s-.7-2.3-2.2-2.3z" {...p} />;
      break;
    case "variables":
      body = <path d="M3.5 5.5h4M3.5 9h4M3.5 12.5h4M10 7l4 4M14 7l-4 4" {...p} />;
      break;
    case "merge":
      body = <path d="M4 4c0 4 5 4 5 7v3.5M14 4c0 4-5 4-5 7" {...p} />;
      break;
    case "if_else":
      body = <path d="M9 2.8 15.2 9 9 15.2 2.8 9z" {...p} />;
      break;
    case "loop":
      body = <path d="M14.5 9a5.5 5.5 0 1 1-1.6-3.9M13.5 2.5v3h-3" {...p} />;
      break;
    case "http":
      body = (
        <>
          <circle cx="9" cy="9" r="6" {...p} />
          <path d="M3 9h12M9 3c2 2 2 10 0 12M9 3c-2 2-2 10 0 12" {...p} />
        </>
      );
      break;
    case "doc_extract":
      body = <path d="M4.5 2.5h6l3 3v10h-9zM10.5 2.5v3h3M7 9.5h4M7 12.5h4" {...p} />;
      break;
    case "list_op":
      body = <path d="M3 4.5h7.5M3 9h5M3 13.5h2.5M14 4v9.5M11.8 11.3l2.2 2.2 2.2-2.2" {...p} />;
      break;
    case "human":
      body = (
        <>
          <circle cx="6.5" cy="5" r="2.3" {...p} />
          <path d="M2.5 15c0-2.6 1.8-4.4 4-4.4 1 0 1.9.3 2.6.9" {...p} />
          <circle cx="13" cy="12" r="3.2" {...p} />
          <path d="M13 10.4V12l1.1.8" {...p} />
        </>
      );
      break;
    case "tool":
      body = <path d="M11.5 3.5a3.5 3.5 0 0 0-3.2 4.8L3.5 13a1.1 1.1 0 0 0 1.5 1.5l4.7-4.8a3.5 3.5 0 0 0 4.8-3.2l-2 2-2-.5-.5-2z" {...p} />;
      break;
    default:
      body = <circle cx="9" cy="9" r="5" {...p} />;
  }
  return (
    <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true" className="glyph">
      {body}
    </svg>
  );
}

function RunBadge({ run }: { run?: RunMark }) {
  const ft = useFlowText();
  if (!run) return null;
  const partial = isPartialFailure({ count: run.count, failed: run.failed ?? 0 });
  return (
    <span className="node-run" data-status={run.status}>
      {run.status === "running" ? <span className="node-run-spin" aria-hidden="true" /> : null}
      {run.status === "waiting" ? <span className="wait-dot" aria-hidden="true" /> : null}
      {partial ? ft.failedOf(run.failed!, run.count) : (ft.status[run.status] ?? run.status)}
      {!partial && run.count > 1 ? ` ×${run.count}` : ""}
      {run.status !== "running" && run.status !== "skipped" && run.status !== "waiting" && run.ms > 0 ? `, ${fmtMs(run.ms)}` : ""}
    </span>
  );
}

export function fmtMs(ms: number) {
  return ms < 1000 ? `${ms} ms` : `${(ms / 1000).toFixed(ms < 10000 ? 1 : 0)} s`;
}

export const StepNode = memo(function StepNode({ data, selected }: NodeProps<StepNodeType>) {
  const ft = useFlowText();
  const n = data.node;
  const kind = kindOf(n.type);
  const handles = handlesOf(n);
  const multi = handles.length > 1 || (handles.length === 1 && handles[0].id !== "");
  const summary = summaryOf(n, ft.humanWords);
  const label = (id: string, lbl?: string) =>
    lbl ?? (id === "error" || id === "else" || id === "timeout" ? ft.handles[id] : n.type === "if_else" ? `${ft.caseN(handles.findIndex((h) => h.id === id))}` : id);
  return (
    <div
      className="node-card"
      data-group={kind?.group ?? "data"}
      data-type={n.type}
      data-selected={selected || undefined}
      data-status={data.run?.status}
      data-issues={data.errors > 0 ? "error" : data.warnings > 0 ? "warning" : undefined}
    >
      {n.type !== "start" && <Handle type="target" position={Position.Left} className="port port-in" />}
      <div className="node-head">
        <span className="node-glyph">
          <Glyph type={n.type} />
        </span>
        <span className="node-title">{n.title || ft.kinds[n.type]?.[0]}</span>
        {data.errors > 0 && <span className="node-flag" aria-label={ft.checklist} />}
      </div>
      <div className="node-meta">
        <span className="node-ref">{n.id}</span>
        {summary && <span className="node-summary">{summary}</span>}
      </div>
      <RunBadge run={data.run} />
      {multi ? (
        <ul className="node-branches">
          {handles.map((h) => (
            <li key={h.id || "out"} data-handle={h.id}>
              <span>{label(h.id, h.label)}</span>
              <Handle type="source" position={Position.Right} id={h.id || "out"} className="port port-out" />
            </li>
          ))}
        </ul>
      ) : (
        handles.length === 1 && <Handle type="source" position={Position.Right} id="out" className="port port-out" />
      )}
    </div>
  );
});

export const LoopNode = memo(function LoopNode({ data, selected }: NodeProps<LoopNodeType>) {
  const ft = useFlowText();
  const n = data.node;
  const handles = handlesOf(n);
  return (
    <div
      className="loop-card"
      data-selected={selected || undefined}
      data-status={data.run?.status}
      data-issues={data.errors > 0 ? "error" : data.warnings > 0 ? "warning" : undefined}
    >
      <NodeResizer isVisible={selected} minWidth={320} minHeight={200} lineClassName="loop-resize-line" handleClassName="loop-resize-handle" />
      <Handle type="target" position={Position.Left} className="port port-in" />
      <div className="loop-head">
        <span className="node-glyph">
          <Glyph type="loop" />
        </span>
        <span className="node-title">{n.title || ft.kinds.loop[0]}</span>
        <span className="node-ref">{n.id}</span>
        {summaryOf(n) && <span className="node-summary">{summaryOf(n)}</span>}
        <RunBadge run={data.run} />
      </div>
      {handles.map((h, i) => (
        <Handle
          key={h.id || "out"}
          type="source"
          position={Position.Right}
          id={h.id || "out"}
          className={`port port-out ${h.id === "error" ? "is-error" : ""}`}
          style={{ top: 30 + i * 24 }}
        />
      ))}
    </div>
  );
});

export const NoteNode = memo(function NoteNode({ id, data, selected }: NodeProps<NoteNodeType>) {
  const ft = useFlowText();
  return (
    <div className="note-card" data-color={data.note.color || undefined} data-selected={selected || undefined}>
      <NodeResizer isVisible={selected && !data.readOnly} minWidth={160} minHeight={80} lineClassName="loop-resize-line" handleClassName="loop-resize-handle" />
      <textarea
        className="nodrag nowheel"
        aria-label={ft.noteText}
        value={data.note.text}
        readOnly={data.readOnly}
        placeholder={ft.noteText}
        onChange={(e) => data.onText(id.slice(5), e.target.value)}
      />
    </div>
  );
});

export const nodeTypes = { step: StepNode, loop: LoopNode, note: NoteNode };
