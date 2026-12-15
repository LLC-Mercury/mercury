import { AnimatePresence, m } from "motion/react";
import { useState, type FormEvent } from "react";
import {
  api,
  type AuthKind,
  type Connector,
  type ConnectorInput,
  type ConnectorKind,
  type ConnectorTool,
  type Orbit,
  type ToolOutput,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";

const canManage = (o: Orbit) => o.role === "owner" || o.role === "admin";

/** The orbit's tools: built-in ones and connected services. */
export function Connectors(props: {
  orbit: Orbit;
  connectors: Connector[];
  onChanged: () => void;
}) {
  const { orbit, connectors, onChanged } = props;
  const { t } = useI18n();
  const [open, setOpen] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const stored = connectors.filter((c) => c.kind !== "builtin");

  return (
    <>
      <p className="lead section-lead">{t.tools.lead}</p>
      <ul className="assistant-rows">
        <AnimatePresence initial={false}>
          {connectors.map((c) => (
            <m.li
              key={c.id}
              layout
              initial={{ opacity: 0 }}
              animate={{ opacity: 1 }}
              exit={{ opacity: 0 }}
            >
              <ConnectorRow
                orbit={orbit}
                c={c}
                open={open === c.id}
                onToggle={() => setOpen((o) => (o === c.id ? null : c.id))}
                onChanged={onChanged}
              />
            </m.li>
          ))}
        </AnimatePresence>
      </ul>
      {stored.length === 0 && <p className="muted empty-line">{t.tools.none}</p>}
      {canManage(orbit) &&
        (adding ? (
          <ConnectorForm
            orbit={orbit}
            onCancel={() => setAdding(false)}
            onSaved={(c) => {
              setAdding(false);
              setOpen(c.id);
              onChanged();
            }}
          />
        ) : (
          <button className="btn btn-primary" onClick={() => setAdding(true)}>
            {t.tools.add}
          </button>
        ))}
    </>
  );
}

/** A small badge that says what kind of connection this is. */
export function KindBadge({ kind }: { kind: ConnectorKind }) {
  const label = { builtin: "M", openapi: "API", mcp: "MCP", web_search: "WEB" }[kind];
  return (
    <span className="kind-badge" data-kind={kind} aria-hidden="true">
      {label}
    </span>
  );
}

function ConnectorRow(props: {
  orbit: Orbit;
  c: Connector;
  open: boolean;
  onToggle: () => void;
  onChanged: () => void;
}) {
  const { orbit, c, open, onToggle, onChanged } = props;
  const { t, lang } = useI18n();
  const builtin = c.kind === "builtin";
  const off = c.tools.filter((x) => x.off).length;
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const summary = [
    builtin ? t.tools.builtinHint : t.tools.kinds[c.kind],
    t.tools.count(c.tools.length),
    off > 0 ? t.tools.offCount(off) : "",
  ]
    .filter(Boolean)
    .join(", ");

  return (
    <>
      <button className="assistant-row connector-row" aria-expanded={open} onClick={onToggle}>
        <KindBadge kind={c.kind} />
        <span className="assistant-row-text">
          <span className="assistant-row-name">{builtin ? t.tools.builtinName : c.name}</span>
          <span className="muted">{summary}</span>
        </span>
        <span className="muted assistant-row-date">
          {c.error ? (
            <span className="connector-broken" title={t.tools.brokenTitle}>
              {t.tools.stepFailed}
            </span>
          ) : builtin ? (
            ""
          ) : (
            t.tools.checked(when.format(new Date(c.checked_at)))
          )}
        </span>
      </button>
      <AnimatePresence initial={false}>
        {open && (
          <m.div
            className="connector-detail"
            initial={{ opacity: 0, height: 0 }}
            animate={{ opacity: 1, height: "auto" }}
            exit={{ opacity: 0, height: 0 }}
            transition={{ duration: 0.2 }}
          >
            <ConnectorDetail orbit={orbit} c={c} onChanged={onChanged} />
          </m.div>
        )}
      </AnimatePresence>
    </>
  );
}

function ConnectorDetail({ orbit, c, onChanged }: { orbit: Orbit; c: Connector; onChanged: () => void }) {
  const { t } = useI18n();
  const [editing, setEditing] = useState(false);
  const [busy, setBusy] = useState<"" | "refresh" | "remove" | "toggle">("");
  const [error, setError] = useState<string | null>(null);
  const [trying, setTrying] = useState<string | null>(null);
  const builtin = c.kind === "builtin";
  const manage = canManage(orbit) && !builtin;
  const canTry = orbit.role !== "viewer";

  async function act(kind: "refresh" | "remove" | "toggle", fn: () => Promise<unknown>) {
    setBusy(kind);
    setError(null);
    try {
      await fn();
      onChanged();
    } catch (e) {
      setError(errorText(t, e));
      onChanged();
    } finally {
      setBusy("");
    }
  }

  const toggle = (name: string) => {
    const off = c.tools.filter((x) => (x.name === name ? !x.off : x.off)).map((x) => x.name);
    act("toggle", () => api.updateConnector(orbit.id, c.id, { name: c.name, description: c.description, config: c.config, off }));
  };

  if (editing)
    return (
      <ConnectorForm
        orbit={orbit}
        existing={c}
        onCancel={() => setEditing(false)}
        onSaved={() => {
          setEditing(false);
          onChanged();
        }}
      />
    );

  return (
    <div className="connector-body">
      {c.description && <p className="muted">{c.description}</p>}
      {c.error && (
        <p className="form-error" role="alert">
          {c.error}
        </p>
      )}
      <ul className="tool-list">
        {c.tools.map((tool) => (
          <li key={tool.name} className="tool-item" data-off={tool.off || undefined}>
            <div className="tool-head">
              {manage ? (
                <label className="tool-switch" title={t.tools.available}>
                  <input
                    type="checkbox"
                    checked={!tool.off}
                    disabled={busy !== ""}
                    onChange={() => toggle(tool.name)}
                    aria-label={`${t.tools.available}: ${tool.title || tool.name}`}
                  />
                </label>
              ) : (
                <span />
              )}
              <span className="tool-name">
                <code>{tool.name}</code>
                {tool.title && tool.title !== tool.name && <span className="muted"> {tool.title}</span>}
              </span>
              <span className="tool-tags">
                {tool.method && <span className="tool-tag">{tool.method}</span>}
                {tool.read_only && <span className="tool-tag">{t.tools.readOnly}</span>}
              </span>
              {canTry && !tool.off && (
                <button
                  className="btn btn-quiet btn-small"
                  aria-expanded={trying === tool.name}
                  onClick={() => setTrying((x) => (x === tool.name ? null : tool.name))}
                >
                  {t.tools.try}
                </button>
              )}
            </div>
            {tool.description && <p className="tool-desc muted">{tool.description}</p>}
            <AnimatePresence initial={false}>
              {trying === tool.name && (
                <m.div
                  initial={{ opacity: 0, height: 0 }}
                  animate={{ opacity: 1, height: "auto" }}
                  exit={{ opacity: 0, height: 0 }}
                  transition={{ duration: 0.18 }}
                  style={{ overflow: "hidden" }}
                >
                  <TryTool orbitId={orbit.id} connectorId={c.id} tool={tool} />
                </m.div>
              )}
            </AnimatePresence>
          </li>
        ))}
      </ul>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {manage && (
        <div className="row-actions">
          <button className="btn btn-quiet" disabled={busy !== ""} onClick={() => setEditing(true)}>
            {t.tools.edit}
          </button>
          <button
            className="btn btn-quiet"
            disabled={busy !== ""}
            onClick={() => act("refresh", () => api.refreshConnector(orbit.id, c.id))}
          >
            {busy === "refresh" ? t.tools.refreshing : t.tools.refresh}
          </button>
          <button
            className="btn btn-quiet danger-text"
            disabled={busy !== ""}
            onClick={() => {
              if (window.confirm(t.tools.confirmRemove)) act("remove", () => api.deleteConnector(orbit.id, c.id));
            }}
          >
            {t.tools.remove}
          </button>
        </div>
      )}
    </div>
  );
}

/** A skeleton of the arguments a tool takes, from its JSON Schema. */
function skeleton(schema: Record<string, unknown>): string {
  const props = (schema?.properties ?? {}) as Record<string, { type?: string | string[]; enum?: unknown[] }>;
  const out: Record<string, unknown> = {};
  for (const [k, p] of Object.entries(props)) {
    const type = Array.isArray(p.type) ? p.type[0] : p.type;
    out[k] = p.enum?.[0] ?? { integer: 0, number: 0, boolean: false, array: [], object: {} }[type ?? ""] ?? "";
  }
  return JSON.stringify(out, null, 2);
}

function TryTool({ orbitId, connectorId, tool }: { orbitId: string; connectorId: string; tool: ConnectorTool }) {
  const { t } = useI18n();
  const [args, setArgs] = useState(() => skeleton(tool.schema));
  const [busy, setBusy] = useState(false);
  const [out, setOut] = useState<ToolOutput | null>(null);
  const [error, setError] = useState<string | null>(null);

  async function run(e: FormEvent) {
    e.preventDefault();
    let parsed: unknown;
    try {
      parsed = JSON.parse(args || "{}");
      if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) throw new Error();
    } catch {
      setError(t.tools.badJson);
      return;
    }
    setBusy(true);
    setError(null);
    setOut(null);
    try {
      setOut(await api.tryTool(orbitId, connectorId, tool.name, parsed));
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="try-tool" onSubmit={run}>
      <label className="field">
        <span className="field-label">{t.tools.args}</span>
        <textarea
          className="mono-input"
          value={args}
          rows={Math.min(10, Math.max(3, args.split("\n").length))}
          spellCheck={false}
          onChange={(e) => setArgs(e.target.value)}
        />
      </label>
      <button className="btn btn-primary btn-small" disabled={busy}>
        {busy ? t.tools.running : t.tools.run}
      </button>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {out && (
        <div className="try-out" data-error={out.is_error || undefined}>
          <span className="step-label">{out.is_error ? t.tools.resultError : t.tools.result}</span>
          <pre>{out.text}</pre>
        </div>
      )}
    </form>
  );
}

type Draft = {
  kind: Exclude<ConnectorKind, "builtin">;
  name: string;
  description: string;
  url: string;
  spec_url: string;
  spec: string;
  auth: AuthKind;
  auth_name: string;
  username: string;
  secret: string;
  search: "tavily" | "brave";
};

function ConnectorForm(props: {
  orbit: Orbit;
  existing?: Connector;
  onCancel: () => void;
  onSaved: (c: Connector) => void;
}) {
  const { orbit, existing, onCancel, onSaved } = props;
  const { t } = useI18n();
  const [d, setD] = useState<Draft>(() => ({
    kind: (existing?.kind as Draft["kind"]) ?? "mcp",
    name: existing?.name ?? "",
    description: existing?.description ?? "",
    url: existing?.config.url ?? "",
    spec_url: existing?.config.spec_url ?? "",
    spec: "",
    auth: existing?.config.auth ?? "none",
    auth_name: existing?.config.auth_name ?? "",
    username: existing?.config.username ?? "",
    secret: "",
    search: existing?.config.search ?? "tavily",
  }));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const set = (p: Partial<Draft>) => setD((x) => ({ ...x, ...p }));
  const kinds: Draft["kind"][] = ["mcp", "openapi", "web_search"];
  const needsSecret = d.kind === "web_search" || d.auth !== "none";

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    const body: ConnectorInput = {
      kind: d.kind,
      name: d.name,
      description: d.description,
      config: {
        url: d.kind === "web_search" ? undefined : d.url,
        spec_url: d.kind === "openapi" ? d.spec_url : undefined,
        auth: d.kind === "web_search" ? "none" : d.auth,
        auth_name: d.auth === "header" || d.auth === "query" ? d.auth_name : undefined,
        username: d.auth === "basic" ? d.username : undefined,
        search: d.kind === "web_search" ? d.search : undefined,
      },
      spec: d.kind === "openapi" ? d.spec : undefined,
      // An empty field keeps the stored secret; with no auth, it is dropped.
      secret: d.secret ? d.secret : existing && !needsSecret ? "" : existing ? undefined : "",
      off: existing?.tools.filter((x) => x.off).map((x) => x.name),
    };
    try {
      onSaved(existing ? await api.updateConnector(orbit.id, existing.id, body) : await api.createConnector(orbit.id, body));
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="connector-form" onSubmit={submit}>
      {!existing && <h3>{t.tools.addTitle}</h3>}
      {!existing && (
        <fieldset className="field">
          <legend className="field-label">{t.tools.kind}</legend>
          <div className="kind-choice" role="radiogroup">
            {kinds.map((k) => (
              <label key={k} className="kind-option" data-on={d.kind === k || undefined}>
                <input type="radio" name="kind" checked={d.kind === k} onChange={() => set({ kind: k })} />
                <KindBadge kind={k} />
                <span>{t.tools.kinds[k]}</span>
              </label>
            ))}
          </div>
          <span className="field-hint">{t.tools.kindHints[d.kind]}</span>
        </fieldset>
      )}

      <label className="field">
        <span className="field-label">{t.tools.name}</span>
        <input
          value={d.name}
          required
          maxLength={80}
          placeholder={t.tools.namePlaceholder}
          onChange={(e) => set({ name: e.target.value })}
        />
      </label>

      {d.kind === "mcp" && (
        <label className="field">
          <span className="field-label">{t.tools.mcpUrl}</span>
          <input
            type="url"
            required
            value={d.url}
            placeholder="https://example.com/mcp"
            onChange={(e) => set({ url: e.target.value })}
          />
        </label>
      )}

      {d.kind === "openapi" && (
        <>
          <label className="field">
            <span className="field-label">{t.tools.specUrl}</span>
            <input
              type="url"
              value={d.spec_url}
              placeholder="https://example.com/openapi.json"
              onChange={(e) => set({ spec_url: e.target.value })}
            />
            <span className="field-hint">{t.tools.specUrlHint}</span>
          </label>
          <label className="field">
            <span className="field-label">{t.tools.spec}</span>
            <textarea
              className="mono-input"
              rows={6}
              spellCheck={false}
              value={d.spec}
              onChange={(e) => set({ spec: e.target.value })}
            />
            <span className="field-hint">{existing ? t.tools.specStored : t.tools.specHint}</span>
          </label>
          <label className="field">
            <span className="field-label">{t.tools.baseUrl}</span>
            <input
              type="url"
              value={d.url}
              placeholder="https://api.example.com/v1"
              onChange={(e) => set({ url: e.target.value })}
            />
            <span className="field-hint">{t.tools.baseUrlHint}</span>
          </label>
        </>
      )}

      {d.kind === "web_search" ? (
        <label className="field">
          <span className="field-label">{t.tools.searchService}</span>
          <select value={d.search} onChange={(e) => set({ search: e.target.value as Draft["search"] })}>
            <option value="tavily">Tavily</option>
            <option value="brave">Brave Search</option>
          </select>
        </label>
      ) : (
        <div className="field-pair">
          <label className="field">
            <span className="field-label">{t.tools.auth}</span>
            <select value={d.auth} onChange={(e) => set({ auth: e.target.value as AuthKind })}>
              {(["none", "bearer", "header", "query", "basic"] as AuthKind[]).map((a) => (
                <option key={a} value={a}>
                  {t.tools.authKinds[a]}
                </option>
              ))}
            </select>
          </label>
          {(d.auth === "header" || d.auth === "query") && (
            <label className="field">
              <span className="field-label">{t.tools.authName}</span>
              <input
                value={d.auth_name}
                required
                maxLength={100}
                placeholder={d.auth === "header" ? "X-API-Key" : "api_key"}
                onChange={(e) => set({ auth_name: e.target.value })}
              />
            </label>
          )}
          {d.auth === "basic" && (
            <label className="field">
              <span className="field-label">{t.tools.username}</span>
              <input value={d.username} autoComplete="off" onChange={(e) => set({ username: e.target.value })} />
            </label>
          )}
        </div>
      )}

      {needsSecret && (
        <label className="field">
          <span className="field-label">{t.tools.secret}</span>
          <input
            type="password"
            autoComplete="off"
            value={d.secret}
            required={!existing?.has_secret}
            onChange={(e) => set({ secret: e.target.value })}
          />
          {existing?.has_secret && <span className="field-hint">{t.tools.secretKeep(existing.secret_hint)}</span>}
        </label>
      )}

      <label className="field">
        <span className="field-label">{t.tools.description}</span>
        <input value={d.description} maxLength={500} onChange={(e) => set({ description: e.target.value })} />
        <span className="field-hint">{t.tools.descriptionHint}</span>
      </label>

      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="row-actions">
        <button className="btn btn-primary" disabled={busy}>
          {busy ? t.tools.connecting : existing ? t.tools.saveChanges : t.tools.connect}
        </button>
        <button type="button" className="btn btn-quiet" onClick={onCancel} disabled={busy}>
          {t.cancel}
        </button>
      </div>
    </form>
  );
}
