import { useEffect, useMemo, useState } from "react";
import { api, type FlowGraph, type FlowVersion } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { Glyph } from "./NodeCard";
import { diffGraphs, type FieldChange } from "./diff";
import { fieldLabel, useFlowText, type FlowText } from "./strings";

const DRAFT = "draft";

function show(v: unknown, ft: FlowText): string {
  if (v === undefined || v === null || v === "") return ft.compareEmptyValue;
  const s = typeof v === "string" ? v : JSON.stringify(v);
  return s.length > 600 ? `${s.slice(0, 600)}…` : s;
}

function Change({ c, ft }: { c: FieldChange; ft: FlowText }) {
  const head = c.path.split(".")[0];
  const label = c.own ? [ft.compareFields[head] ?? head, ...c.path.split(".").slice(1)].join(".") : c.path;
  return (
    <li className="cmp-change">
      <span className="cmp-path mono" title={c.own ? undefined : fieldLabel(ft, c.path)}>
        {label}
      </span>
      <span className="cmp-vals">
        <span className="cmp-was" aria-label={ft.compareWas}>
          {show(c.before, ft)}
        </span>
        <span className="cmp-arrow" aria-hidden="true">
          →
        </span>
        <span className="cmp-now" aria-label={ft.compareNow}>
          {show(c.after, ft)}
        </span>
      </span>
    </li>
  );
}

/** Two versions (or a version and the draft) side by side: steps added, removed and changed, and connections. */
export function VersionCompare(props: {
  orbitId: string;
  flowId: string;
  versions: FlowVersion[];
  draft: FlowGraph;
  initialFrom: string;
  onBack: () => void;
}) {
  const { orbitId, flowId, versions, draft, initialFrom, onBack } = props;
  const ft = useFlowText();
  const { t } = useI18n();
  const [from, setFrom] = useState(initialFrom);
  const [to, setTo] = useState(DRAFT);
  const [graphs, setGraphs] = useState<Record<string, FlowGraph>>({});
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let live = true;
    for (const id of [from, to]) {
      if (id === DRAFT || graphs[id]) continue;
      api.flowVersion(orbitId, flowId, id).then(
        (v) => live && setGraphs((g) => ({ ...g, [id]: v.graph })),
        (e) => live && setError(errorText(t, e)),
      );
    }
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [from, to, orbitId, flowId]);

  const a = from === DRAFT ? draft : graphs[from];
  const b = to === DRAFT ? draft : graphs[to];
  const diff = useMemo(() => (a && b ? diffGraphs(a, b) : null), [a, b]);
  const options = (
    <>
      <option value={DRAFT}>{ft.draftLabel}</option>
      {versions.map((v) => (
        <option key={v.id} value={v.id}>
          {ft.versionLabel(v.number)}
        </option>
      ))}
    </>
  );
  const counts = (k: string) => diff?.steps.filter((s) => s.kind === k).length ?? 0;
  const kindText: Record<string, string> = { added: ft.compareAdded, removed: ft.compareRemoved, changed: ft.compareChanged };

  return (
    <div className="cmp">
      <button type="button" className="btn-text cmp-back" onClick={onBack}>
        ← {ft.compareBack}
      </button>
      <div className="cmp-pick">
        <label className="field">
          <span className="field-label">{ft.compareFrom}</span>
          <select value={from} onChange={(e) => setFrom(e.target.value)}>
            {options}
          </select>
        </label>
        <label className="field">
          <span className="field-label">{ft.compareTo}</span>
          <select value={to} onChange={(e) => setTo(e.target.value)}>
            {options}
          </select>
        </label>
      </div>
      {error && <p className="form-error">{error}</p>}
      {!diff && !error && <p className="muted" aria-busy="true">{ft.compareLoading}</p>}
      {diff && diff.steps.length === 0 && diff.edges.length === 0 && <p className="muted">{ft.compareSame}</p>}
      {diff && (diff.steps.length > 0 || diff.edges.length > 0) && (
        <>
          <p className="muted cmp-summary">{ft.compareSummary(counts("added"), counts("removed"), counts("changed"), diff.edges.length)}</p>
          {diff.steps.length > 0 && (
            <>
              <h4>{ft.compareSteps}</h4>
              <ul className="cmp-steps">
                {diff.steps.map((s) => (
                  <li key={s.id} className="cmp-step" data-kind={s.kind}>
                    <details open={s.kind === "changed" && s.changes.length <= 6}>
                      <summary>
                        <span className="trace-glyph">
                          <Glyph type={s.type} />
                        </span>
                        <span className="cmp-title">{s.title || s.id}</span>
                        <span className="muted mono">{s.id}</span>
                        <span className="cmp-kind" data-kind={s.kind}>
                          {kindText[s.kind]}
                        </span>
                      </summary>
                      {s.changes.length > 0 && (
                        <ul className="cmp-changes">
                          {s.changes.map((c) => (
                            <Change key={c.path} c={c} ft={ft} />
                          ))}
                        </ul>
                      )}
                    </details>
                  </li>
                ))}
              </ul>
            </>
          )}
          {diff.edges.length > 0 && (
            <>
              <h4>{ft.compareEdges}</h4>
              <ul className="cmp-steps">
                {diff.edges.map((e) => (
                  <li key={`${e.kind}${e.source}${e.handle}${e.target}`} className="cmp-step cmp-edge" data-kind={e.kind}>
                    <span className="cmp-kind" data-kind={e.kind}>
                      {e.kind === "added" ? ft.compareEdgeAdded : ft.compareEdgeRemoved}
                    </span>
                    <span>
                      {e.sourceTitle || e.source}
                      {e.handle ? ` (${e.handle})` : ""} → {e.targetTitle || e.target}
                    </span>
                  </li>
                ))}
              </ul>
            </>
          )}
        </>
      )}
    </div>
  );
}
