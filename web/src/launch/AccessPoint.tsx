import { useEffect, useMemo, useState, type ReactNode } from "react";
import { api, type Assistant, type Flow, type FlowGraph, type Orbit } from "../api";
import { errorText } from "../errors";
import { Triggers } from "../flow/Triggers";
import { useFlowText } from "../flow/strings";
import { useI18n } from "../i18n";
import { ApiKeys, assistantKeys, CopyField, PublicLink, Versions, type KeyOps, type Run } from "../pages/Access";
import { useShellText } from "../shell/shellStrings";
import { FlowShare } from "./FlowShare";
import { launchApi, type AppKind, type Site } from "./client";
import { Mcp, SitePanel } from "./SitePanel";
import { setQuery } from "../router";
import { textGenKeys } from "../textgen/textGenApi";
import { AppIpPolicyCard } from "../security/AppIpPolicyCard";
import { ModerationCard } from "../moderation/ModerationCard";
import { useModerationText } from "../moderation/moderationStrings";
import "../pages/console.css";

type Props = { orbit: Orbit; canEdit: boolean } & (
  | { kind: "assistant"; assistant: Assistant; onAssistant: (a: Assistant) => void; /** A text generator: a form page and the completion API instead of chat. */ textGen?: boolean }
  | { kind: "flow"; flow: Flow; graph: FlowGraph; onFlowPublic: (p: Flow["public"]) => void }
);

function Card({ id, title, children }: { id: string; title: string; children: ReactNode }) {
  return (
    <section className="ap-card" aria-labelledby={`ap-${id}`}>
      <h2 id={`ap-${id}`} className="ap-title">
        {title}
      </h2>
      {children}
    </section>
  );
}

/**
 * Access points: every way people use an app, stacked as cards: its web page,
 * the API with its keys, the MCP server and, for a flow, its triggers.
 */
export function AccessPoint(props: Props) {
  const { orbit, canEdit } = props;
  const { t } = useI18n();
  const st = useShellText();
  const modText = useModerationText();
  const [error, setError] = useState<string | null>(null);
  const app = props.kind === "assistant" ? props.assistant : props.flow;
  const appKind: AppKind = props.kind === "assistant" ? "assistant" : props.flow.kind === "chat" ? "chat_flow" : "flow";
  const pub = props.kind === "assistant" ? props.assistant.public : props.flow.public;
  const code = pub?.enabled ? pub.code : undefined;

  const run: Run = async (fn) => {
    setError(null);
    try {
      const a = await fn();
      if (a && props.kind === "assistant") props.onAssistant(a);
    } catch (e) {
      setError(errorText(t, e));
    }
  };

  return (
    <div className="access-point flow-page">
      <p className="lead section-lead">{st.apLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      <Card id="web" title={st.apWebApp}>
        {props.kind === "assistant" ? (
          <>
            <PublicLink assistant={props.assistant} canEdit={canEdit} run={run} orbitId={orbit.id} />
            <SitePanel orbitId={orbit.id} appId={app.id} kind="assistant" canEdit={canEdit} code={code} appName={app.name} omit={["annotations", "mcp"]} textGen={props.textGen} />
          </>
        ) : (
          <FlowShare orbitId={orbit.id} flow={props.flow} canEdit={canEdit} onChange={props.onFlowPublic} omit={["mcp"]} />
        )}
      </Card>

      <Card id="api" title={st.apApi}>
        {props.kind === "assistant" ? (
          <ApiKeys ops={props.textGen ? textGenKeys(orbit.id, props.assistant) : assistantKeys(orbit.id, props.assistant, t.apiExampleQuery)} canEdit={canEdit} onError={setError} />
        ) : (
          <FlowApi orbitId={orbit.id} flow={props.flow} graph={props.graph} canEdit={canEdit} onError={setError} />
        )}
      </Card>

      <Card id="mcp" title={st.apMcp}>
        <McpCard orbitId={orbit.id} appId={app.id} kind={appKind} code={code} />
      </Card>

      {props.kind === "flow" && props.flow.kind === "flow" && (
        <Card id="triggers" title={st.apTriggers}>
          <Triggers orbitId={orbit.id} flow={props.flow} graph={props.graph} canEdit={canEdit} />
        </Card>
      )}

      {(orbit.role === "owner" || orbit.role === "admin") && (
        <Card id="ip" title={st.apIp}>
          <AppIpPolicyCard orbitId={orbit.id} appId={app.id} onOpenPolicies={() => setQuery({ settings: "ip" })} />
        </Card>
      )}

      <Card id="moderation" title={modText.title}>
        <ModerationCard orbitId={orbit.id} appId={app.id} kind={props.kind} canEdit={canEdit} />
      </Card>

      {props.kind === "assistant" && (
        <Card id="versions" title={st.apVersions}>
          <Versions orbitId={orbit.id} assistant={props.assistant} canEdit={canEdit} run={run} />
        </Card>
      )}
    </div>
  );
}

/** The MCP server of the app: its address, how to connect, and the public endpoint when the link is on. */
function McpCard({ orbitId, appId, kind, code }: { orbitId: string; appId: string; kind: AppKind; code?: string }) {
  const st = useShellText();
  const [site, setSite] = useState<Site | null>(null);
  useEffect(() => {
    launchApi.site(orbitId, appId).then(setSite, () => setSite(null));
  }, [orbitId, appId]);
  const prefix = kind === "assistant" ? "mk-" : "mf-";
  return (
    <>
      <p className="muted">{st.apMcpHow}</p>
      <CopyField value={`${location.origin}/mcp`} label={st.apMcpUrl} />
      <p className="field-hint">
        {st.apMcpNeedKey} <code>{prefix}</code>
      </p>
      <Mcp kind={kind} code={code} open={site?.access === "link"} />
    </>
  );
}

/** The flow's API keys and a ready request; the request's body follows the start form. */
function FlowApi({ orbitId, flow, graph, canEdit, onError }: { orbitId: string; flow: Flow; graph: FlowGraph; canEdit: boolean; onError: (s: string | null) => void }) {
  const ft = useFlowText();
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
    <>
      {!flow.live && <p className="access-note">{ft.apiNeedsPublish}</p>}
      <ApiKeys ops={ops} canEdit={canEdit} onError={onError} />
    </>
  );
}
