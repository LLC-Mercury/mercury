import { AnimatePresence, m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import {
  api,
  type AuthKind,
  type Connector,
  type ConnectorInput,
  type ConnectorKind,
  type ConnectorTool,
  type Flow,
  type PluginUpload,
  type StdioInfo,
  type Orbit,
  type ToolOutput,
} from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { usePluginsText } from "../plugins/pluginsStrings";
import "../plugins/plugins.css";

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
  const label = { builtin: "M", openapi: "API", mcp: "MCP", "mcp-stdio": "STDIO", web_search: "WEB", flow: "FLOW", plugin: "WASM" }[kind];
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

  const debugLabel = usePluginsText().dbg.debugBadge;

  return (
    <>
      <button className="assistant-row connector-row" aria-expanded={open} onClick={onToggle}>
        <KindBadge kind={c.kind} />
        <span className="assistant-row-text">
          <span className="assistant-row-name">{builtin ? t.tools.builtinName : c.name}</span>
          {c.debug && <span className="plg-badge plg-badge-debug">{debugLabel}</span>}
          <span className="muted">{summary}</span>
        </span>
        <span className="muted assistant-row-date">
          {c.oauth?.needs_sign_in ? (
            <span className="connector-broken">{t.tools.oauth.needsSignIn}</span>
          ) : c.error ? (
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
  const [busy, setBusy] = useState<"" | "refresh" | "remove" | "toggle" | "signin">("");
  const [error, setError] = useState<string | null>(null);
  const [trying, setTrying] = useState<string | null>(null);
  const builtin = c.kind === "builtin";
  const manage = canManage(orbit) && !builtin;
  const canTry = orbit.role !== "viewer";

  async function signIn() {
    setBusy("signin");
    setError(null);
    try {
      const { url } = await api.oauthStart(orbit.id, c.id);
      location.assign(url); // the server's page; the callback brings people back here
    } catch (e) {
      setError(errorText(t, e));
      setBusy("");
    }
  }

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
            {c.kind === "flow" && <FlowFields schema={tool.schema} />}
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
          {c.config.auth === "oauth" && (
            <button className={c.oauth?.needs_sign_in ? "btn btn-primary" : "btn btn-quiet"} disabled={busy !== ""} onClick={signIn}>
              {busy === "signin" ? t.tools.oauth.redirecting : c.oauth?.connected ? t.tools.oauth.signInAgain : t.tools.oauth.signIn}
            </button>
          )}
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
          {out.logs && (
            <>
              <span className="step-label">{t.tools.plugin.log}</span>
              <pre>{out.logs}</pre>
            </>
          )}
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
  flow_id: string;
  oauth_client_id: string;
  oauth_scope: string;
  command: string;
  args: string;
  env: string;
};

/** What the console needs of a plugin while a connection is made or edited. */
type PluginDraft = { sha: string; size: number; manifest: PluginUpload["manifest"] };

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
    flow_id: existing?.config.flow_id ?? "",
    oauth_client_id: existing?.config.oauth_client_id ?? "",
    oauth_scope: existing?.config.oauth_scope ?? "",
    command: existing?.config.command ?? "",
    args: (existing?.config.args ?? []).join("\n"),
    env: "",
  }));
  const [plugin, setPlugin] = useState<PluginDraft | null>(
    existing?.kind === "plugin" && existing.plugin
      ? { sha: existing.config.plugin_sha ?? "", size: existing.config.plugin_size ?? 0, manifest: existing.plugin }
      : null,
  );
  const [pluginVals, setPluginVals] = useState<Record<string, string>>({});
  const [uploading, setUploading] = useState(false);
  const [stdio, setStdio] = useState<StdioInfo | null>(null);
  useEffect(() => {
    api
      .stdioInfo(orbit.id)
      .then(setStdio)
      .catch(() => setStdio({ enabled: false, commands: [] }));
  }, [orbit.id]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const set = (p: Partial<Draft>) => setD((x) => ({ ...x, ...p }));
  const kinds: Draft["kind"][] = ["mcp", ...(stdio?.enabled || existing?.kind === "mcp-stdio" ? (["mcp-stdio"] as const) : []), "openapi", "web_search", "flow", "plugin"];
  const isFlow = d.kind === "flow";
  const isStdio = d.kind === "mcp-stdio";
  const isPlugin = d.kind === "plugin";
  const isOAuth = d.auth === "oauth" && d.kind === "mcp";
  const needsSecret = d.kind === "web_search" || (!isFlow && !isStdio && !isPlugin && d.auth !== "none" && d.auth !== "oauth");
  const [flowName, setFlowName] = useState("");

  // Choosing a flow names the connection after it, unless people named it.
  const pickFlow = (f: Flow) => {
    set({ flow_id: f.id, name: d.name === "" || d.name === flowName ? f.name : d.name });
    setFlowName(f.name);
  };

  async function pickPlugin(file: File | undefined) {
    if (!file) return;
    setUploading(true);
    setError(null);
    try {
      const up = await api.uploadPlugin(orbit.id, file);
      setPlugin({ sha: up.sha256, size: up.size, manifest: up.manifest });
      setPluginVals({});
      if (d.name === "") set({ name: up.manifest.name });
    } catch (err) {
      setError(errorText(t, err));
    } finally {
      setUploading(false);
    }
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    setError(null);
    const envLines = d.env
      .split("\n")
      .map((l) => l.trim())
      .filter(Boolean);
    const env: Record<string, string> = {};
    for (const l of envLines) {
      const i = l.indexOf("=");
      if (i < 1) {
        setError(t.tools.stdio.envHint);
        setBusy(false);
        return;
      }
      env[l.slice(0, i).trim()] = l.slice(i + 1);
    }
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
        oauth_client_id: isOAuth && d.oauth_client_id ? d.oauth_client_id : undefined,
        oauth_scope: isOAuth && d.oauth_scope ? d.oauth_scope : undefined,
      },
      spec: d.kind === "openapi" ? d.spec : undefined,
      // An empty field keeps the stored secret; with no auth, it is dropped.
      secret: d.secret ? d.secret : existing && !needsSecret ? "" : existing ? undefined : "",
      off: existing?.tools.filter((x) => x.off).map((x) => x.name),
    };
    if (isFlow) {
      // A flow runs inside Mercury: no address and no key.
      body.config = { auth: "none", flow_id: d.flow_id };
      body.secret = undefined;
    }
    if (isStdio) {
      body.config = { auth: "none", command: d.command, args: d.args.split("\n").filter((a) => a !== "") };
      body.secret = undefined;
      // Empty keeps the stored variables when editing.
      if (envLines.length > 0 || !existing) body.env = env;
    }
    if (isPlugin) {
      if (!plugin) {
        setError(t.tools.plugin.pickFirst);
        setBusy(false);
        return;
      }
      body.config = { auth: "none", plugin_sha: plugin.sha };
      body.spec = JSON.stringify(plugin.manifest);
      body.secret = undefined;
      // Only the settings that were typed: the others keep their stored values.
      const env = Object.fromEntries(Object.entries(pluginVals).filter(([, v]) => v !== ""));
      if (Object.keys(env).length > 0 || !existing) body.env = env;
    }
    if (isOAuth) body.secret = undefined; // tokens come from the sign-in, never from this form
    try {
      const saved = existing ? await api.updateConnector(orbit.id, existing.id, body) : await api.createConnector(orbit.id, body);
      if (isOAuth && saved.oauth?.needs_sign_in) {
        // Straight on to the server's sign-in page.
        const { url } = await api.oauthStart(orbit.id, saved.id);
        location.assign(url);
        return;
      }
      onSaved(saved);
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
          required={!isFlow}
          maxLength={80}
          placeholder={isFlow ? undefined : t.tools.namePlaceholder}
          onChange={(e) => set({ name: e.target.value })}
        />
        {isFlow && <span className="field-hint">{t.tools.flowNameHint}</span>}
      </label>

      {isPlugin && (
        <>
          <label className="field">
            <span className="field-label">{t.tools.plugin.file}</span>
            <input type="file" accept=".wasm,application/wasm" disabled={uploading} onChange={(e) => pickPlugin(e.target.files?.[0])} />
            <span className="field-hint">{uploading ? t.tools.running : existing ? t.tools.plugin.replaceHint : t.tools.plugin.fileHint}</span>
          </label>
          {plugin && <PluginCard plugin={plugin} values={pluginVals} onChange={setPluginVals} stored={existing?.config.plugin_sha === plugin.sha ? existing.config.config_keys ?? [] : []} />}
        </>
      )}

      {isFlow && (
        <>
          <FlowChoice orbitId={orbit.id} value={d.flow_id} onPick={pickFlow} />
          {existing && d.flow_id === existing.config.flow_id && existing.tools[0] ? (
            <FlowToolCard tool={existing.tools[0]} />
          ) : (
            d.flow_id && <FlowPreview orbitId={orbit.id} flowId={d.flow_id} />
          )}
        </>
      )}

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

      {isStdio && (
        <>
          {stdio && !stdio.enabled && existing?.kind !== "mcp-stdio" ? (
            <p className="muted">{t.tools.stdio.off}</p>
          ) : (
            <>
              <label className="field">
                <span className="field-label">{t.tools.stdio.command}</span>
                <select required value={d.command} onChange={(e) => set({ command: e.target.value })}>
                  <option value="" disabled>
                    {stdio && stdio.commands.length === 0 ? t.tools.stdio.noCommands : "—"}
                  </option>
                  {[...(stdio?.commands ?? []), ...(d.command && !stdio?.commands.includes(d.command) ? [d.command] : [])].map((c) => (
                    <option key={c} value={c}>
                      {c}
                    </option>
                  ))}
                </select>
                <span className="field-hint">{t.tools.stdio.commandHint}</span>
              </label>
              <label className="field">
                <span className="field-label">{t.tools.stdio.args}</span>
                <textarea
                  className="mono-input"
                  rows={3}
                  spellCheck={false}
                  value={d.args}
                  onChange={(e) => set({ args: e.target.value })}
                />
                <span className="field-hint">{t.tools.stdio.argsHint}</span>
              </label>
              <label className="field">
                <span className="field-label">{t.tools.stdio.env}</span>
                <textarea
                  className="mono-input"
                  rows={3}
                  spellCheck={false}
                  autoComplete="off"
                  placeholder="API_TOKEN=..."
                  value={d.env}
                  onChange={(e) => set({ env: e.target.value })}
                />
                <span className="field-hint">
                  {existing?.config.env_names?.length ? t.tools.stdio.envKeep(existing.config.env_names) : t.tools.stdio.envHint}
                </span>
              </label>
            </>
          )}
        </>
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

      {isFlow || isStdio || isPlugin ? null : d.kind === "web_search" ? (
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
              {(["none", "bearer", "header", "query", "basic", ...(d.kind === "mcp" ? ["oauth"] : [])] as AuthKind[]).map((a) => (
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

      {isOAuth && (
        <>
          <p className="field-hint">{t.tools.oauth.hint}</p>
          <label className="field">
            <span className="field-label">{t.tools.oauth.clientId}</span>
            <input
              value={d.oauth_client_id}
              maxLength={300}
              autoComplete="off"
              onChange={(e) => set({ oauth_client_id: e.target.value })}
            />
            <span className="field-hint">
              {t.tools.oauth.clientIdHint}
              <code>{location.origin}/api/v1/connectors/oauth/callback</code>
            </span>
          </label>
          <label className="field">
            <span className="field-label">{t.tools.oauth.scope}</span>
            <input value={d.oauth_scope} maxLength={500} autoComplete="off" onChange={(e) => set({ oauth_scope: e.target.value })} />
          </label>
          {!existing && <span className="field-hint">{t.tools.oauth.afterCreate}</span>}
        </>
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
          {busy ? t.tools.connecting : existing ? t.tools.saveChanges : isOAuth ? t.tools.oauth.signIn : t.tools.connect}
        </button>
        <button type="button" className="btn btn-quiet" onClick={onCancel} disabled={busy}>
          {t.cancel}
        </button>
      </div>
    </form>
  );
}

/** What a plugin offers and asks for, with fields for its settings. */
function PluginCard(props: {
  plugin: PluginDraft;
  values: Record<string, string>;
  onChange: (v: Record<string, string>) => void;
  stored: string[];
}) {
  const { plugin, values, onChange, stored } = props;
  const { t } = useI18n();
  const m = plugin.manifest;
  const p = m.permissions;
  return (
    <div className="flow-tool-card plugin-card">
      <span className="step-label">{t.tools.plugin.about}</span>
      <strong>
        {m.name}
        {m.version ? ` ${m.version}` : ""}
      </strong>
      {m.description && <p className="muted">{m.description}</p>}
      <span className="field-hint">
        sha256 <code>{plugin.sha.slice(0, 12)}</code> · {(plugin.size / 1048576).toFixed(1)} MB
      </span>
      <span className="step-label">{t.tools.plugin.tools}</span>
      <ul>
        {m.tools.map((x) => (
          <li key={x.name}>
            <code>{x.name}</code>
            {x.description && <span className="muted"> — {x.description}</span>}
          </li>
        ))}
      </ul>
      <span className="step-label">{t.tools.plugin.hosts}</span>
      {p.hosts && p.hosts.length > 0 ? (
        <p>
          {p.hosts.map((h) => (
            <code key={h} className="plugin-host">
              {h}
            </code>
          ))}
        </p>
      ) : (
        <p className="muted">{t.tools.plugin.noHosts}</p>
      )}
      <span className="field-hint">{t.tools.plugin.limits((p.max_memory_pages ?? 256) / 16, (p.timeout_ms ?? 10000) / 1000)}</span>
      {(p.config ?? []).map((k) => (
        <label className="field" key={k.key}>
          <span className="field-label">
            {k.label || k.key}
            {k.required ? " *" : ""}
          </span>
          <input
            type={k.secret ? "password" : "text"}
            autoComplete="off"
            required={k.required && !stored.includes(k.key)}
            value={values[k.key] ?? ""}
            onChange={(e) => onChange({ ...values, [k.key]: e.target.value })}
          />
          {stored.includes(k.key) && <span className="field-hint">{t.tools.plugin.keep}</span>}
        </label>
      ))}
    </div>
  );
}

/** Picks one of the orbit's flows; only published flows of kind flow can be tools. */
function FlowChoice({ orbitId, value, onPick }: { orbitId: string; value: string; onPick: (f: Flow) => void }) {
  const { t } = useI18n();
  const [flows, setFlows] = useState<Flow[] | null>(null);

  useEffect(() => {
    api
      .flows(orbitId)
      .then(setFlows)
      .catch(() => setFlows([]));
  }, [orbitId]);

  if (!flows) return <p className="muted">{t.tools.flowLoading}</p>;
  if (flows.length === 0) return <p className="muted empty-line">{t.tools.flowNone}</p>;
  const usable = (f: Flow) => f.kind === "flow" && !!f.live;
  const sorted = [...flows].sort((a, b) => Number(usable(b)) - Number(usable(a)));
  const drafts = flows.some((f) => f.kind === "flow" && !f.live);

  return (
    <label className="field">
      <span className="field-label">{t.tools.flowPick}</span>
      <select
        required
        value={value}
        onChange={(e) => {
          const f = flows.find((x) => x.id === e.target.value);
          if (f) onPick(f);
        }}
      >
        <option value="" disabled>
          {t.tools.flowChoose}
        </option>
        {sorted.map((f) => (
          <option key={f.id} value={f.id} disabled={!usable(f) && f.id !== value}>
            {f.name}
            {f.kind === "chat" ? ` (${t.tools.flowChat})` : !f.live ? ` (${t.tools.flowDraft})` : ""}
          </option>
        ))}
      </select>
      {drafts && <span className="field-hint">{t.tools.flowDraftHint}</span>}
    </label>
  );
}

/** Shows the tool a flow would give before it is connected. */
function FlowPreview({ orbitId, flowId }: { orbitId: string; flowId: string }) {
  const { t } = useI18n();
  const [preview, setPreview] = useState<{ flowId: string; tool?: ConnectorTool; error?: string } | null>(null);

  useEffect(() => {
    let live = true;
    api
      .previewConnector(orbitId, { kind: "flow", name: "", config: { auth: "none", flow_id: flowId } })
      .then((c) => live && setPreview({ flowId, tool: c.tools[0] }))
      .catch((e) => live && setPreview({ flowId, error: errorText(t, e) }));
    return () => {
      live = false;
    };
  }, [orbitId, flowId, t]);

  if (!preview || preview.flowId !== flowId) return <p className="muted">{t.tools.running}</p>;
  if (preview.error || !preview.tool)
    return (
      <p className="form-error" role="alert">
        {preview.error}
      </p>
    );
  return <FlowToolCard tool={preview.tool} />;
}

function FlowToolCard({ tool }: { tool: ConnectorTool }) {
  const { t } = useI18n();
  return (
    <div className="flow-tool-card">
      <span className="step-label">{t.tools.flowTool}</span>
      <code className="flow-tool-name">{tool.name}</code>
      {tool.description && <p className="muted">{tool.description}</p>}
      <FlowFields schema={tool.schema} />
      <span className="field-hint">{t.tools.flowFresh}</span>
    </div>
  );
}

/** The fields a flow tool takes, read from its JSON Schema. */
function FlowFields({ schema }: { schema: Record<string, unknown> }) {
  const { t } = useI18n();
  const props = (schema?.properties ?? {}) as Record<string, { type?: string | string[]; enum?: string[]; description?: string }>;
  const required = (schema?.required ?? []) as string[];
  const names = Object.keys(props);
  if (names.length === 0) return <p className="muted flow-fields-none">{t.tools.flowNoFields}</p>;
  return (
    <div className="flow-fields">
      <span className="step-label">{t.tools.flowFields}</span>
      <ul>
        {names.map((n) => {
          const p = props[n];
          const kind = p.enum ? "enum" : Array.isArray(p.type) ? "json" : (p.type ?? "json");
          const about = [
            t.tools.flowTypes[kind] ?? kind,
            p.enum ? p.enum.join(", ") : "",
            required.includes(n) ? t.tools.flowRequired : "",
          ]
            .filter(Boolean)
            .join(" · ");
          return (
            <li key={n}>
              <code>{n}</code>
              {p.description && <span> {p.description}</span>}
              <span className="muted"> — {about}</span>
            </li>
          );
        })}
      </ul>
    </div>
  );
}
