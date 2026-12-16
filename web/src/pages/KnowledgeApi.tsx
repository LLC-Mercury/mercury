import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react";
import { ApiError, api, request, type Library, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { AppIpPolicyCard } from "../security/AppIpPolicyCard";
import { CopyField } from "./Access";
import {
  canCreate,
  emptyForm,
  endpointBase,
  exampleRequest,
  expiryState,
  formProblem,
  keyBody,
  MAX_KEYS,
  MAX_NAME,
  scopeNames,
  type KeyForm,
  type KnowledgeKey,
} from "./knowledgeApiModel";
import { useKnowledgeApiText } from "./knowledgeApiStrings";
import "./knowledge-api.css";

// --- API (kept here so api.ts stays as it is) ---

const keysPath = (orbitId: string) => `/api/v1/orbits/${orbitId}/knowledge-keys`;

export const knowledgeKeysApi = {
  list: (o: string) => request<{ data: KnowledgeKey[]; max: number }>("GET", keysPath(o)),
  create: (o: string, b: ReturnType<typeof keyBody>) => request<{ key: KnowledgeKey; secret: string }>("POST", keysPath(o), b),
  update: (o: string, id: string, b: Partial<ReturnType<typeof keyBody>> & { expires_at?: string }) =>
    request<KnowledgeKey>("PATCH", `${keysPath(o)}/${id}`, b),
  remove: (o: string, id: string) => request<void>("DELETE", `${keysPath(o)}/${id}`),
};

const isAdmin = (o: Orbit) => o.role === "owner" || o.role === "admin";

/**
 * KnowledgeApi is the "Knowledge API" tab of the Knowledge section: the API
 * address, the orbit's knowledge keys (admins create, change and revoke them,
 * and set IP restrictions per key) and an example request.
 */
export function KnowledgeApi({ orbit }: { orbit: Orbit }) {
  const st = useKnowledgeApiText();
  const { t, lang } = useI18n();
  const admin = isAdmin(orbit);
  const [keys, setKeys] = useState<KnowledgeKey[]>([]);
  const [libraries, setLibraries] = useState<Library[]>([]);
  const [editing, setEditing] = useState<KnowledgeKey | "new" | null>(null);
  const [ipFor, setIpFor] = useState<string | null>(null);
  const [secret, setSecret] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const when = useMemo(() => new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", year: "numeric" }), [lang]);
  const whenTime = useMemo(
    () => new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }),
    [lang],
  );

  const fail = useCallback(
    (e: unknown) => setError(e instanceof ApiError && st.codes[e.code] ? st.codes[e.code] : errorText(t, e)),
    [st, t],
  );

  const load = useCallback(async () => {
    try {
      const [l, k] = await Promise.all([api.libraries(orbit.id), admin ? knowledgeKeysApi.list(orbit.id) : Promise.resolve(null)]);
      setLibraries(l);
      if (k) setKeys(k.data);
      setError(null);
    } catch (e) {
      fail(e);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, admin]);
  useEffect(() => {
    void load();
  }, [load]);

  const names = useMemo(() => Object.fromEntries(libraries.map((l) => [l.id, l.name])), [libraries]);

  async function revoke(k: KnowledgeKey) {
    if (!window.confirm(st.revokeConfirm(k.name))) return;
    try {
      await knowledgeKeysApi.remove(orbit.id, k.id);
      setSecret(null);
      if (ipFor === k.id) setIpFor(null);
      await load();
    } catch (e) {
      fail(e);
    }
  }

  const base = endpointBase(location.origin);
  const example = exampleRequest(location.origin, secret ?? (keys[0] ? `${keys[0].prefix}…` : st.exampleKey), libraries[0]?.id ?? st.exampleBase, st.exampleQuery);

  return (
    <section className="kapi">
      <header className="kp-head">
        <div>
          <h3 className="kp-title">{st.title}</h3>
          <p className="field-hint">{st.lead}</p>
        </div>
      </header>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      <div className="field">
        <span className="field-label">{st.endpoint}</span>
        <CopyField value={base} label={st.endpoint} />
        <span className="field-hint">{st.endpointHint}</span>
      </div>

      <div className="kapi-keys">
        <div className="kapi-keys-head">
          <h4 className="kp-subtitle">
            {st.keys}
            {admin && <span className="muted"> · {st.count(keys.length, MAX_KEYS)}</span>}
          </h4>
          {admin && editing === null && (
            <button className="btn btn-quiet" disabled={!canCreate(keys)} onClick={() => setEditing("new")}>
              + {st.add}
            </button>
          )}
        </div>
        {!admin && <p className="field-hint">{st.adminOnly}</p>}
        {admin && !canCreate(keys) && <p className="field-hint">{st.limitReached(MAX_KEYS)}</p>}

        {secret && (
          <div className="key-reveal">
            <p className="key-reveal-note">{st.shownOnce}</p>
            <CopyField value={secret} label={st.newKey} />
          </div>
        )}

        {editing !== null && (
          <KeyEditor
            orbitId={orbit.id}
            libraries={libraries}
            key={editing === "new" ? "new" : editing.id}
            current={editing === "new" ? null : editing}
            onCancel={() => setEditing(null)}
            onSaved={(s) => {
              setSecret(s);
              setEditing(null);
              void load();
            }}
            onError={fail}
          />
        )}

        {admin && keys.length === 0 && editing === null && <p className="muted">{st.noKeys}</p>}
        {admin && keys.length > 0 && (
          <ul className="kapi-list">
            {keys.map((k) => {
              const exp = expiryState(k);
              const scope = scopeNames(k, names);
              return (
                <li key={k.id} className="kapi-item">
                  <div className="kapi-row">
                    <div className="kapi-main">
                      <span className="kapi-name">{k.name}</span>
                      <code>{k.prefix}…</code>
                      <span className="kapi-meta">
                        <span className="kapi-badge" data-access={k.access}>
                          {k.access === "write" ? st.accessWrite : st.accessRead}
                        </span>
                        <span className="muted">
                          {k.all_bases ? st.scopeAllShort : scope.length > 0 ? scope.join(", ") : st.scopeDeleted}
                        </span>
                      </span>
                      <span className="kapi-meta muted">
                        <span data-expiry={exp}>
                          {k.expires_at
                            ? exp === "expired"
                              ? st.expiredOn(when.format(new Date(k.expires_at)))
                              : st.expiresOn(when.format(new Date(k.expires_at)))
                            : st.neverExpires}
                        </span>
                        <span>{k.last_used_at ? st.used(whenTime.format(new Date(k.last_used_at))) : st.unused}</span>
                        <span>{st.calls(k.calls)}</span>
                      </span>
                    </div>
                    <div className="kapi-actions">
                      <button className="btn-text" onClick={() => setEditing(k)}>
                        {st.edit}
                      </button>
                      <button className="btn-text" aria-expanded={ipFor === k.id} onClick={() => setIpFor(ipFor === k.id ? null : k.id)}>
                        {ipFor === k.id ? st.ipClose : st.ipOpen}
                      </button>
                      <button className="btn-text danger-text" onClick={() => void revoke(k)}>
                        {st.revoke}
                      </button>
                    </div>
                  </div>
                  {ipFor === k.id && <AppIpPolicyCard orbitId={orbit.id} appId={k.id} />}
                </li>
              );
            })}
          </ul>
        )}
      </div>

      <details className="api-example" open>
        <summary>{st.exampleTitle}</summary>
        <p className="field-hint">{st.exampleLead}</p>
        <pre>{example}</pre>
      </details>
    </section>
  );
}

function KeyEditor(props: {
  orbitId: string;
  libraries: Library[];
  current: KnowledgeKey | null;
  onCancel: () => void;
  onSaved: (secret: string | null) => void;
  onError: (e: unknown) => void;
}) {
  const { orbitId, libraries, current, onCancel, onSaved, onError } = props;
  const st = useKnowledgeApiText();
  const [form, setForm] = useState<KeyForm>(() =>
    current
      ? {
          name: current.name,
          access: current.access,
          allBases: current.all_bases,
          libraryIds: current.library_ids,
          expires: current.expires_at ? current.expires_at.slice(0, 10) : "",
        }
      : emptyForm(),
  );
  const [busy, setBusy] = useState(false);
  const [shown, setShown] = useState(false);
  const problem = formProblem(form);
  // An existing key keeps its expiry as is unless the date is changed.
  const expiryKept = current !== null && current.expires_at !== undefined && form.expires === current.expires_at.slice(0, 10);
  const set = (p: Partial<KeyForm>) => setForm((f) => ({ ...f, ...p }));
  const toggle = (id: string) =>
    set({ libraryIds: form.libraryIds.includes(id) ? form.libraryIds.filter((x) => x !== id) : [...form.libraryIds, id] });

  async function submit(e: FormEvent) {
    e.preventDefault();
    setShown(true);
    if (problem && !(current && problem === "expiry" && expiryKept)) return;
    setBusy(true);
    try {
      if (current) {
        const body = keyBody(form);
        const patch: Parameters<typeof knowledgeKeysApi.update>[2] = { ...body };
        if (expiryKept) delete patch.expires_at;
        // An empty value removes the expiry.
        else if (!form.expires) patch.expires_at = "";
        await knowledgeKeysApi.update(orbitId, current.id, patch);
        onSaved(null);
      } else {
        const r = await knowledgeKeysApi.create(orbitId, keyBody(form));
        onSaved(r.secret);
      }
    } catch (err) {
      onError(err);
      setBusy(false);
    }
  }

  return (
    <form className="kapi-form" onSubmit={submit}>
      <label className="field">
        <span className="field-label">{st.name}</span>
        <input value={form.name} maxLength={MAX_NAME} placeholder={st.nameExample} onChange={(e) => set({ name: e.target.value })} />
      </label>
      <div className="field">
        <span className="field-label">{st.access}</span>
        <div className="segmented" role="radiogroup" aria-label={st.access}>
          {(["read", "write"] as const).map((a) => (
            <button key={a} type="button" role="radio" aria-checked={form.access === a} onClick={() => set({ access: a })}>
              {a === "read" ? st.accessRead : st.accessWrite}
            </button>
          ))}
        </div>
        <span className="field-hint">{form.access === "read" ? st.accessHintRead : st.accessHintWrite}</span>
      </div>
      <div className="field">
        <span className="field-label">{st.scope}</span>
        <div className="segmented" role="radiogroup" aria-label={st.scope}>
          <button type="button" role="radio" aria-checked={form.allBases} onClick={() => set({ allBases: true })}>
            {st.scopeAll}
          </button>
          <button type="button" role="radio" aria-checked={!form.allBases} onClick={() => set({ allBases: false })}>
            {st.scopeList}
          </button>
        </div>
        {!form.allBases &&
          (libraries.length === 0 ? (
            <span className="field-hint">{st.scopeNone}</span>
          ) : (
            <ul className="kapi-bases">
              {libraries.map((l) => (
                <li key={l.id}>
                  <label>
                    <input type="checkbox" checked={form.libraryIds.includes(l.id)} onChange={() => toggle(l.id)} /> {l.name}
                    {l.kind === "external" && <span className="muted"> · API</span>}
                  </label>
                </li>
              ))}
            </ul>
          ))}
      </div>
      <label className="field">
        <span className="field-label">{st.expiry}</span>
        <input type="date" value={form.expires} onChange={(e) => set({ expires: e.target.value })} />
        <span className="field-hint">{st.expiryHint}</span>
      </label>
      {shown && problem && !(current && problem === "expiry" && expiryKept) && (
        <p className="form-error" role="alert">
          {st.problems[problem]}
        </p>
      )}
      <div className="kapi-form-actions">
        <button className="btn btn-primary" disabled={busy}>
          {current ? (busy ? st.saving : st.save) : busy ? st.creating : st.create}
        </button>
        <button type="button" className="btn btn-quiet" onClick={onCancel}>
          {st.cancel}
        </button>
      </div>
    </form>
  );
}
