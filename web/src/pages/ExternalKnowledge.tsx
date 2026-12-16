import { useCallback, useEffect, useState, type FormEvent } from "react";
import { ApiError, request, type ExternalBinding, type Library, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { useExternalKnowledgeText } from "./externalKnowledgeStrings";
import "./knowledge.css";

// --- API (kept here so api.ts stays as it is) ---

export type ExternalApi = {
  id: string;
  name: string;
  endpoint: string;
  has_key: boolean;
  /** How many knowledge bases use it. */
  libraries: number;
  created_at: string;
  updated_at: string;
};
type ExternalApiInput = { name?: string; endpoint?: string; api_key?: string };
type CheckResult = { ok: boolean; status?: number; latency_ms: number; records: number; code?: string; message?: string };

const base = (orbitId: string) => `/api/v1/orbits/${orbitId}/external-knowledge-apis`;

export const externalApi = {
  list: (o: string) => request<{ data: ExternalApi[] }>("GET", base(o)).then((r) => r.data),
  create: (o: string, b: ExternalApiInput) => request<ExternalApi>("POST", base(o), b),
  update: (o: string, id: string, b: ExternalApiInput) => request<ExternalApi>("PATCH", `${base(o)}/${id}`, b),
  remove: (o: string, id: string) => request<void>("DELETE", `${base(o)}/${id}`),
  check: (o: string, b: { id?: string; endpoint?: string; api_key?: string; knowledge_id?: string }) =>
    request<CheckResult>("POST", `${base(o)}/check`, b),
};

function useErrorText() {
  const st = useExternalKnowledgeText();
  const { t } = useI18n();
  return (e: unknown): string => {
    if (e instanceof ApiError) {
      if (e.code === "validation" && e.reason === "in_use") return st.codes.in_use;
      if (e.code === "validation" && e.field) {
        const field = st.fields[e.field.split(".")[0]] ?? e.field;
        return `${field}: ${e.message}`;
      }
      if (st.codes[e.code]) return st.codes[e.code];
    }
    return errorText(t, e);
  };
}

const isAdmin = (o: Orbit) => o.role === "owner" || o.role === "admin";

// --- the list of APIs ---

/**
 * ExternalKnowledgeApis lists the orbit's external knowledge APIs. Admins add,
 * change and delete them and can check a connection; others read the list.
 */
export function ExternalKnowledgeApis({ orbit }: { orbit: Orbit }) {
  const st = useExternalKnowledgeText();
  const errText = useErrorText();
  const admin = isAdmin(orbit);
  const [list, setList] = useState<ExternalApi[] | null>(null);
  const [editing, setEditing] = useState<ExternalApi | "new" | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setList(await externalApi.list(orbit.id));
      setError(null);
    } catch (e) {
      setError(errText(e));
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id]);
  useEffect(() => {
    void load();
  }, [load]);

  async function remove(a: ExternalApi) {
    if (!window.confirm(st.removeConfirm(a.name))) return;
    try {
      await externalApi.remove(orbit.id, a.id);
      await load();
    } catch (e) {
      setError(errText(e));
    }
  }

  return (
    <section className="ek">
      <header className="kp-head">
        <div>
          <h3 className="kp-title">{st.title}</h3>
          <p className="field-hint">{st.lead}</p>
        </div>
        {admin && editing === null && (
          <button className="btn btn-quiet" onClick={() => setEditing("new")}>
            + {st.add}
          </button>
        )}
      </header>
      {!admin && <p className="field-hint">{st.adminOnly}</p>}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {editing !== null && (
        <ApiForm
          orbitId={orbit.id}
          api={editing === "new" ? null : editing}
          onDone={() => {
            setEditing(null);
            void load();
          }}
          onCancel={() => setEditing(null)}
        />
      )}
      {list && list.length === 0 && editing === null && <p className="muted">{st.empty}</p>}
      <ul className="ek-list">
        {(list ?? []).map((a) => (
          <li className="ek-item" key={a.id}>
            <div className="ek-main">
              <span className="ek-name">{a.name}</span>
              <span className="ek-endpoint">{a.endpoint}</span>
              <span className="field-hint">
                {a.has_key ? st.keyStored : st.noKey} · {st.usedBy(a.libraries)}
              </span>
            </div>
            {admin && (
              <div className="ek-actions">
                <button className="btn-text" onClick={() => setEditing(a)}>
                  {st.edit}
                </button>
                <button className="btn-text" onClick={() => remove(a)}>
                  {st.remove}
                </button>
              </div>
            )}
          </li>
        ))}
      </ul>
    </section>
  );
}

function ApiForm(props: { orbitId: string; api: ExternalApi | null; onDone: () => void; onCancel: () => void }) {
  const { orbitId, api, onDone, onCancel } = props;
  const st = useExternalKnowledgeText();
  const errText = useErrorText();
  const [name, setName] = useState(api?.name ?? "");
  const [endpoint, setEndpoint] = useState(api?.endpoint ?? "");
  const [key, setKey] = useState("");
  const [dropKey, setDropKey] = useState(false);
  const [testId, setTestId] = useState("");
  const [busy, setBusy] = useState<"save" | "check" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [check, setCheck] = useState<CheckResult | null>(null);

  async function runCheck() {
    setBusy("check");
    setError(null);
    setCheck(null);
    try {
      setCheck(
        await externalApi.check(orbitId, {
          id: api?.id,
          endpoint: endpoint.trim(),
          api_key: dropKey ? "" : key.trim() || undefined,
          knowledge_id: testId.trim() || undefined,
        }),
      );
    } catch (e) {
      setError(errText(e));
    } finally {
      setBusy(null);
    }
  }

  async function save(e: FormEvent) {
    e.preventDefault();
    setBusy("save");
    setError(null);
    try {
      const body: ExternalApiInput = { name: name.trim(), endpoint: endpoint.trim() };
      if (dropKey) body.api_key = "";
      else if (key.trim()) body.api_key = key.trim();
      if (api) await externalApi.update(orbitId, api.id, body);
      else await externalApi.create(orbitId, body);
      onDone();
    } catch (err) {
      setError(errText(err));
      setBusy(null);
    }
  }

  return (
    <form className="ek-form" onSubmit={save} noValidate>
      <label className="field">
        <span className="field-label">{st.name}</span>
        <input type="text" autoFocus value={name} maxLength={80} onChange={(e) => setName(e.target.value)} />
      </label>
      <label className="field">
        <span className="field-label">{st.endpoint}</span>
        <input type="url" inputMode="url" placeholder="https://kb.example.com/retrieve" value={endpoint} maxLength={500} onChange={(e) => setEndpoint(e.target.value)} />
        <span className="field-hint">{st.endpointHint}</span>
      </label>
      <label className="field">
        <span className="field-label">{st.apiKey}</span>
        <input
          type="password"
          autoComplete="off"
          spellCheck={false}
          value={key}
          disabled={dropKey}
          placeholder={api?.has_key && !dropKey ? "••••••••" : ""}
          onChange={(e) => setKey(e.target.value)}
        />
        <span className="field-hint">{api?.has_key ? st.apiKeyKept : st.apiKeyHint}</span>
      </label>
      {api?.has_key && (
        <label className="check">
          <input type="checkbox" checked={dropKey} onChange={(e) => setDropKey(e.target.checked)} />
          {st.removeKey}
        </label>
      )}
      <label className="field">
        <span className="field-label">{st.knowledgeId}</span>
        <input type="text" spellCheck={false} value={testId} maxLength={200} onChange={(e) => setTestId(e.target.value)} />
        <span className="field-hint">{st.knowledgeIdHint}</span>
      </label>
      <div className="ek-check">
        <button type="button" className="btn btn-quiet" disabled={busy !== null || !endpoint.trim()} onClick={runCheck}>
          {busy === "check" ? st.checking : st.check}
        </button>
        {check && (
          <span className="ek-check-result" data-ok={check.ok} role="status">
            {check.ok ? st.checkOk(check.latency_ms, check.records) : `${st.checkFailed} ${st.codes[check.code ?? ""] ?? check.message ?? ""}`}
          </span>
        )}
      </div>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" disabled={busy !== null || !name.trim() || !endpoint.trim()}>
          {busy === "save" ? st.saving : st.save}
        </button>
        <button type="button" className="btn btn-quiet" onClick={onCancel}>
          {st.cancel}
        </button>
      </div>
    </form>
  );
}

// --- creating an external base ---

/**
 * CreateExternalLibrary is the form that creates a knowledge base searched
 * through one of the orbit's external knowledge APIs.
 */
export function CreateExternalLibrary({ orbit, onCreated }: { orbit: Orbit; onCreated: (l: Library) => void }) {
  const st = useExternalKnowledgeText();
  const errText = useErrorText();
  const [apis, setApis] = useState<ExternalApi[] | null>(null);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [apiId, setApiId] = useState("");
  const [knowledgeId, setKnowledgeId] = useState("");
  const [topK, setTopK] = useState(5);
  const [threshold, setThreshold] = useState(0.3);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    externalApi.list(orbit.id).then(
      (l) => {
        setApis(l);
        setApiId((cur) => cur || l[0]?.id || "");
      },
      (e) => setError(errText(e)),
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id]);

  async function create(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    const external: ExternalBinding = { api_id: apiId, knowledge_id: knowledgeId.trim(), top_k: topK, score_threshold: threshold };
    try {
      const lib = await request<Library>("POST", `/api/v1/orbits/${orbit.id}/libraries`, {
        name: name.trim(),
        description: description.trim(),
        kind: "external",
        external,
      });
      onCreated(lib);
    } catch (err) {
      setError(errText(err));
      setBusy(false);
    }
  }

  const ready = name.trim() !== "" && apiId !== "" && knowledgeId.trim() !== "";
  return (
    <form className="ek-form" onSubmit={create} noValidate>
      <h3 className="kp-title">{st.createTitle}</h3>
      <p className="field-hint">{st.createLead}</p>
      {apis && apis.length === 0 ? (
        <p className="nudge-text">{st.noApis}</p>
      ) : (
        <>
          <label className="field">
            <span className="field-label">{st.libraryName}</span>
            <input type="text" autoFocus value={name} maxLength={80} onChange={(e) => setName(e.target.value)} />
          </label>
          <label className="field">
            <span className="field-label">{st.description}</span>
            <textarea rows={2} value={description} maxLength={500} onChange={(e) => setDescription(e.target.value)} />
          </label>
          <label className="field">
            <span className="field-label">{st.api}</span>
            <select value={apiId} onChange={(e) => setApiId(e.target.value)}>
              {!apiId && <option value="">{st.chooseApi}</option>}
              {(apis ?? []).map((a) => (
                <option key={a.id} value={a.id}>
                  {a.name}
                </option>
              ))}
            </select>
          </label>
          <label className="field">
            <span className="field-label">{st.remoteId}</span>
            <input type="text" spellCheck={false} value={knowledgeId} maxLength={200} onChange={(e) => setKnowledgeId(e.target.value)} />
            <span className="field-hint">{st.remoteIdHint}</span>
          </label>
          <div className="field-pair">
            <label className="field">
              <span className="field-label">{st.topK}</span>
              <input type="number" min={1} max={20} value={topK} onChange={(e) => setTopK(Number(e.target.value))} />
            </label>
            <label className="field">
              <span className="field-label">{st.threshold}</span>
              <input type="number" min={0} max={1} step={0.05} value={threshold} onChange={(e) => setThreshold(Number(e.target.value))} />
              <span className="field-hint">{st.thresholdHint}</span>
            </label>
          </div>
        </>
      )}
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" disabled={busy || !ready}>
          {busy ? st.creating : st.create}
        </button>
      </div>
    </form>
  );
}
