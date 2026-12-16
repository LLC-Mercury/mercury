import { AnimatePresence, m } from "motion/react";
import { useShellText } from "../shell/shellStrings";
import { CreateExternalLibrary, ExternalKnowledgeApis } from "./ExternalKnowledge";
import { KnowledgeApi } from "./KnowledgeApi";
import { setQuery, useSearch } from "../router";
import { useEffect, useState, type FormEvent } from "react";
import {
  api,
  type Library,
  type Orbit,
  type Provider,
  type ProviderInfo,
} from "../api";
import { errorText } from "../errors";
import { Link, knowledgePath } from "../router";
import { useI18n } from "../i18n";

/** The orbit's knowledge bases: a list and a form to create one. */
export function Libraries(props: {
  orbit: Orbit;
  libraries: Library[];
  providers: Provider[];
  onOpen: (id: string) => void;
  onChanged: () => void;
}) {
  const { orbit, libraries, providers, onOpen, onChanged } = props;
  const { t } = useI18n();
  const canEdit = orbit.role !== "viewer";
  const catalog = useCatalog();
  const [creating, setCreating] = useState<false | "local" | "external">(false);
  const st = useShellText();

  const search = useSearch();
  // External knowledge APIs are set up by editors; viewers see the bases and
  // how to reach them over the API.
  const asked = search.get("view");
  const view = (asked === "external" && canEdit) || asked === "api" ? asked : "bases";
  const views = [
    ["bases", st.libTabBases],
    ...(canEdit ? ([["external", st.libExternalApis]] as const) : []),
    ["api", st.libTabApi],
  ] as const;

  return (
    <>
      <div className="segmented knowledge-tabs" role="tablist">
        {views.map(([id, label]) => (
          <button key={id} type="button" role="tab" aria-selected={view === id} onClick={() => setQuery({ view: id === "bases" ? null : id })}>
            {label}
          </button>
        ))}
      </div>
      {view === "external" && <ExternalKnowledgeApis orbit={orbit} />}
      {view === "api" && <KnowledgeApi orbit={orbit} />}
      {view === "bases" && (
      <>
      <p className="lead section-lead">{t.lib.lead}</p>
      {libraries.length === 0 ? (
        <p className="muted empty-line">{t.lib.none}</p>
      ) : (
        <ul className="assistant-rows">
          <AnimatePresence initial={false}>
            {libraries.map((l) => (
              <m.li
                key={l.id}
                layout
                initial={{ opacity: 0 }}
                animate={{ opacity: 1 }}
                exit={{ opacity: 0 }}
              >
                <Link className="assistant-row" to={knowledgePath(orbit.id, l.id)}>
                  <LibraryMark busy={l.pending > 0} />
                  <span className="assistant-row-text">
                    <span className="assistant-row-name">{l.name}</span>
                    <span className="muted">
                      {librarySummary(t, l)}
                    </span>
                  </span>
                  <span className="muted assistant-row-date">
                    {l.pending > 0 ? t.lib.indexing(l.pending) : ""}
                  </span>
                </Link>
              </m.li>
            ))}
          </AnimatePresence>
        </ul>
      )}
      {canEdit &&
        (creating === "external" ? (
          <div className="lib-external-create">
            <CreateExternalLibrary
              orbit={orbit}
              onCreated={(l) => {
                setCreating(false);
                onChanged();
                onOpen(l.id);
              }}
            />
            <button className="btn btn-quiet" type="button" onClick={() => setCreating(false)}>
              {t.cancel}
            </button>
          </div>
        ) : creating ? (
          <CreateLibrary
            orbit={orbit}
            providers={providers}
            catalog={catalog}
            onCancel={() => setCreating(false)}
            onCreated={(l) => {
              setCreating(false);
              onChanged();
              onOpen(l.id);
            }}
          />
        ) : (
          <div className="row-actions">
            <button className="btn btn-primary" onClick={() => setCreating("local")}>
              {t.lib.create}
            </button>
            <button className="btn btn-quiet" onClick={() => setCreating("external")}>
              {st.libExternalCreate}
            </button>
          </div>
        ))}
      </>
      )}
    </>
  );
}

export function librarySummary(t: ReturnType<typeof useI18n>["t"], l: Library) {
  const parts = [t.lib.docs(l.documents)];
  if (l.passages > 0) parts.push(t.lib.passages(l.passages));
  parts.push(l.embedding_model || t.lib.byWords);
  return parts.join(", ");
}

/** A stack of pages: the library's mark. It shimmers while documents are processed. */
export function LibraryMark({ busy }: { busy?: boolean }) {
  return (
    <span className="library-mark" data-busy={busy || undefined} aria-hidden="true">
      <span />
      <span />
      <span />
    </span>
  );
}

export function useCatalog() {
  const [catalog, setCatalog] = useState<ProviderInfo[]>([]);
  useEffect(() => {
    api
      .providerCatalog()
      .then(setCatalog)
      .catch(() => setCatalog([]));
  }, []);
  return catalog;
}

/** Providers that can embed, by the catalog's capabilities. */
export function embedders(providers: Provider[], catalog: ProviderInfo[]) {
  return providers.filter((p) =>
    catalog.find((c) => c.kind === p.kind)?.capabilities.includes("embeddings"),
  );
}

/** Providers that can chat (and so may see pictures), by the catalog's capabilities. */
export function chatProviders(providers: Provider[], catalog: ProviderInfo[]) {
  return providers.filter((p) =>
    catalog.find((c) => c.kind === p.kind)?.capabilities.includes("chat"),
  );
}

function CreateLibrary(props: {
  orbit: Orbit;
  providers: Provider[];
  catalog: ProviderInfo[];
  onCancel: () => void;
  onCreated: (l: Library) => void;
}) {
  const { orbit, providers, catalog, onCancel, onCreated } = props;
  const { t } = useI18n();
  const [name, setName] = useState("");
  const [emb, setEmb] = useState({ credential_id: "", embedding_model: "" });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const capable = embedders(providers, catalog);

  // Offer meaning search by default when a provider can do it.
  useEffect(() => {
    if (emb.credential_id || capable.length === 0) return;
    const p = capable[0];
    const model = catalog.find((c) => c.kind === p.kind)?.embedding_models?.[0] ?? "";
    if (model) setEmb({ credential_id: p.id, embedding_model: model });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [capable.length, catalog.length]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    try {
      onCreated(await api.createLibrary(orbit.id, { name, ...emb }));
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <m.form
      className="library-create"
      onSubmit={submit}
      noValidate
      initial={{ opacity: 0, y: 6 }}
      animate={{ opacity: 1, y: 0 }}
    >
      <label className="field">
        <span className="field-label">{t.lib.name}</span>
        <input
          autoFocus
          value={name}
          maxLength={80}
          onChange={(e) => setName(e.target.value)}
          placeholder={t.lib.namePlaceholder}
        />
      </label>
      <EmbeddingPicker
        providers={capable}
        catalog={catalog}
        value={emb}
        onChange={setEmb}
      />
      <div className="row-actions">
        <button
          className="btn btn-primary"
          type="submit"
          disabled={busy || !name.trim()}
        >
          {t.create}
        </button>
        <button className="btn btn-quiet" type="button" onClick={onCancel}>
          {t.cancel}
        </button>
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
    </m.form>
  );
}

type Emb = { credential_id: string; embedding_model: string };

/** Chooses how a library searches: by words only, or by meaning with an embedding model. */
export function EmbeddingPicker(props: {
  providers: Provider[];
  catalog: ProviderInfo[];
  value: Emb;
  onChange: (v: Emb) => void;
}) {
  const { providers, catalog, value, onChange } = props;
  const { t } = useI18n();
  const provider = providers.find((p) => p.id === value.credential_id);
  const suggestions =
    catalog.find((c) => c.kind === provider?.kind)?.embedding_models ?? [];
  const custom =
    value.embedding_model !== "" && !suggestions.includes(value.embedding_model);
  const [typing, setTyping] = useState(custom);

  return (
    <fieldset className="embedding-picker">
      <legend className="field-label">{t.lib.meaning}</legend>
      <p className="field-hint">{t.lib.meaningHint}</p>
      {providers.length === 0 ? (
        <p className="field-hint">{t.lib.noEmbedders}</p>
      ) : (
        <div className="field-pair">
          <label className="field">
            <span className="field-label">{t.provider}</span>
            <select
              value={value.credential_id}
              onChange={(e) => {
                const p = providers.find((x) => x.id === e.target.value);
                const first =
                  catalog.find((c) => c.kind === p?.kind)?.embedding_models?.[0] ?? "";
                setTyping(false);
                onChange({ credential_id: p?.id ?? "", embedding_model: p ? first : "" });
              }}
            >
              <option value="">{t.lib.wordsOnly}</option>
              {providers.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
          </label>
          {provider && (
            <label className="field">
              <span className="field-label">{t.lib.embeddingModel}</span>
              {typing || suggestions.length === 0 ? (
                <input
                  value={value.embedding_model}
                  maxLength={200}
                  onChange={(e) =>
                    onChange({ ...value, embedding_model: e.target.value })
                  }
                />
              ) : (
                <select
                  value={value.embedding_model}
                  onChange={(e) => {
                    if (e.target.value === "\u0000") {
                      setTyping(true);
                      onChange({ ...value, embedding_model: "" });
                    } else onChange({ ...value, embedding_model: e.target.value });
                  }}
                >
                  {suggestions.map((s) => (
                    <option key={s} value={s}>
                      {s}
                    </option>
                  ))}
                  <option value={"\u0000"}>{t.lib.embeddingCustom}</option>
                </select>
              )}
            </label>
          )}
        </div>
      )}
    </fieldset>
  );
}
