import { m } from "motion/react";
import { useId } from "react";
import type { Library, Provider, RerankMode, RerankSettings, SearchHit, SearchResult } from "../api";
import { useCatalog } from "./Libraries";
import { useLibrarySearchText } from "./librarySearchStrings";
import { ModelPicker } from "./ModelPicker";
import "./library-search.css";

const MODES: RerankMode[] = ["off", "model", "llm"];
const DEFAULT_CANDIDATES = 20;

/** Rerank settings in a library's search defaults. */
export function RerankSettingsEditor(props: {
  orbitId: string;
  providers: Provider[];
  value?: RerankSettings;
  onChange: (r: RerankSettings) => void;
}) {
  const { orbitId, providers, onChange } = props;
  const st = useLibrarySearchText();
  const catalog = useCatalog();
  const listId = useId();
  const value: RerankSettings = props.value ?? { mode: "off" };
  const mode = value.mode ?? "off";
  const candidates = value.candidates || DEFAULT_CANDIDATES;
  const minScore = value.min_score ?? 0;
  const rerankers = providers.filter((p) => catalog.find((c) => c.kind === p.kind)?.rerank);
  const provider = providers.find((p) => p.id === value.credential_id);
  const suggestions = catalog.find((c) => c.kind === provider?.kind)?.rerank_models ?? [];
  const set = (p: Partial<RerankSettings>) => onChange({ ...value, candidates, min_score: minScore, ...p });

  function switchMode(next: RerankMode) {
    if (next === mode) return;
    // A rerank model and a chat model are different models: start the choice over.
    if (next === "model") {
      const p = rerankers.find((x) => x.id === value.credential_id) ?? rerankers[0];
      const model = catalog.find((c) => c.kind === p?.kind)?.rerank_models?.[0] ?? "";
      set({ mode: next, credential_id: p?.id ?? "", model });
    } else if (next === "llm") {
      set({ mode: next, credential_id: "", model: "" });
    } else {
      set({ mode: next });
    }
  }

  return (
    <div className="rerank-settings">
      <span className="field-label">{st.rerank}</span>
      <span className="field-hint">{st.rerankHint}</span>
      <div className="segmented" role="radiogroup" aria-label={st.rerank}>
        {MODES.map((md) => (
          <button key={md} type="button" role="radio" aria-checked={mode === md} onClick={() => switchMode(md)}>
            {st.rerankModes[md]}
          </button>
        ))}
      </div>
      {mode !== "off" && (
        <m.div
          className="rerank-body"
          key={mode}
          initial={{ opacity: 0, y: -4 }}
          animate={{ opacity: 1, y: 0 }}
          transition={{ duration: 0.18 }}
        >
          <span className="field-hint">{mode === "model" ? st.rerankModelHint : st.rerankLlmHint}</span>
          {mode === "model" ? (
            rerankers.length === 0 && !provider ? (
              <span className="field-hint nudge-text">{st.rerankNoProviders}</span>
            ) : (
              <div className="field-pair">
                <label className="field">
                  <span className="field-label">{st.rerankProvider}</span>
                  <select
                    value={value.credential_id ?? ""}
                    onChange={(e) => {
                      const p = providers.find((x) => x.id === e.target.value);
                      const model = catalog.find((c) => c.kind === p?.kind)?.rerank_models?.[0] ?? "";
                      set({ credential_id: e.target.value, model: value.model || model });
                    }}
                  >
                    <option value="">{st.rerankChooseProvider}</option>
                    {(provider && !rerankers.includes(provider) ? [provider, ...rerankers] : rerankers).map((p) => (
                      <option key={p.id} value={p.id}>
                        {p.name}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="field">
                  <span className="field-label">{st.rerankModel}</span>
                  <input
                    className="mono"
                    list={listId}
                    value={value.model ?? ""}
                    maxLength={200}
                    placeholder={st.rerankModelPlaceholder}
                    onChange={(e) => set({ model: e.target.value })}
                  />
                  <datalist id={listId}>
                    {suggestions.map((s) => (
                      <option key={s} value={s} />
                    ))}
                  </datalist>
                </label>
              </div>
            )
          ) : (
            <ModelPicker
              orbitId={orbitId}
              providers={providers}
              credentialId={value.credential_id ?? ""}
              model={value.model ?? ""}
              onChange={(credential_id, model) => set({ credential_id, model })}
            />
          )}
          <label className="field">
            <span className="field-label">{st.rerankCandidates(candidates)}</span>
            <input
              type="range"
              min={5}
              max={50}
              step={5}
              value={candidates}
              onChange={(e) => set({ candidates: Number(e.target.value) })}
            />
            <span className="field-hint">{st.rerankCandidatesHint}</span>
          </label>
          <label className="field">
            <span className="field-label">{st.rerankMinScore(minScore.toFixed(2))}</span>
            <input
              type="range"
              min={0}
              max={1}
              step={0.05}
              value={minScore}
              onChange={(e) => set({ min_score: Number(e.target.value) })}
            />
            <span className="field-hint">{st.rerankMinScoreHint}</span>
          </label>
        </m.div>
      )}
    </div>
  );
}

/** Whether a library reranks its searches. */
export function reranks(library: Library) {
  const r = library.search.rerank;
  return Boolean(r && r.mode !== "off" && r.credential_id && r.model);
}

/** A sandbox switch to compare results with and without reranking. */
export function RerankToggle(props: { library: Library; value: boolean; onChange: (v: boolean) => void }) {
  const st = useLibrarySearchText();
  if (!reranks(props.library)) return null;
  return (
    <label className="check rerank-toggle">
      <input type="checkbox" checked={props.value} onChange={(e) => props.onChange(e.target.checked)} />
      {st.rerankOn}
    </label>
  );
}

/** Under a sandbox hit: the rerank score, the first-pass score and how the place changed. */
export function RerankBadge({ hit, place }: { hit: SearchHit; place: number }) {
  const st = useLibrarySearchText();
  if (hit.rerank === undefined || hit.rerank === null) return null;
  const was = hit.first_rank ?? place;
  const moved = was - place;
  return (
    <span className="rerank-badge">
      <span>
        {st.rerankScore} <b>{hit.rerank.toFixed(2)}</b>
      </span>
      <span>
        {st.firstPass} {(hit.first_score ?? 0).toFixed(2)}
      </span>
      <span className="rerank-move" data-dir={moved > 0 ? "up" : moved < 0 ? "down" : "same"}>
        {moved > 0 ? "↑ " : moved < 0 ? "↓ " : ""}
        {moved === 0 ? st.samePlace : st.wasPlace(was)}
      </span>
    </span>
  );
}

/** Why reranking was skipped, when it was. */
export function RerankNote({ result }: { result: SearchResult }) {
  const st = useLibrarySearchText();
  if (!result.rerank_error) return null;
  const why = st.rerankErrors[result.rerank_error] ?? result.rerank_error;
  return (
    <p className="rerank-note" role="status">
      {st.rerankFailed}: {why}.
    </p>
  );
}
