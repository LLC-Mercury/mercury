import { AnimatePresence, m } from "motion/react";
import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { api, type Assistant, type Flow, type FlowKind, type Orbit, type Provider } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { ImportBlueprint } from "../launch/ImportBlueprint";
import { Link, appPath, navigate, orbitPath } from "../router";
import { createTextGenerator, textGenPath } from "../textgen/textGenApi";
import { Icon } from "../shell/icons";
import { Menu } from "../shell/Menu";
import { useShellText } from "../shell/shellStrings";
import { TemplateGallery } from "../templates/Templates";
import { FirstRun } from "./FirstRun";
import "./console.css";

type Kind = "assistant" | "textgen" | "flow" | "chat";
type Row = { id: string; kind: Kind; name: string; sub: string; updated: string };

/** Three linked beads: a flow; a speech tail on the last one for a chat flow. */
export function FlowMark({ kind }: { kind: FlowKind }) {
  return (
    <svg className="flow-mark" width="28" height="28" viewBox="0 0 28 28" aria-hidden="true">
      <path d="M6 8c6 0 6 12 12 12" fill="none" stroke="currentColor" strokeWidth="1.5" opacity="0.5" />
      <path d="M6 8h16" fill="none" stroke="currentColor" strokeWidth="1.5" opacity="0.5" />
      <circle cx="6" cy="8" r="3.2" className="flow-mark-bead" />
      <circle cx="22" cy="8" r="2.6" className="flow-mark-bead" />
      <circle cx="18" cy="20" r="3.2" className="flow-mark-bead is-end" />
      {kind === "chat" && <path d="M19.5 23l2.5 3v-4" fill="currentColor" opacity="0.6" />}
    </svg>
  );
}

/**
 * Studio: every app of the orbit, assistants and flows (chat flows too), in one
 * list with a type filter and a search; the Create menu starts a new one from
 * scratch, from a template or from a blueprint file.
 */
export function Studio(props: {
  orbit: Orbit;
  assistants: Assistant[];
  flows: Flow[];
  /** What the person's role allows to see and make: a custom role can take either away. */
  showAssistants: boolean;
  showFlows: boolean;
  providers: Provider[];
  /** False until the provider list has loaded, so the first-run card does not flash. */
  loaded: boolean;
  onOpen: (id: string) => void;
  /** A new app was made: the lists add it before the page opens. */
  onAdded: (app: { kind: "assistant"; value: Assistant } | { kind: "flow"; value: Flow }) => void;
  /** Something was made or imported in a way that needs the lists to be loaded again. */
  onChanged: () => void;
  onGoProviders: () => void;
  onProvidersChanged: () => void;
}) {
  const { orbit, assistants, flows, showAssistants, showFlows, providers, loaded, onOpen, onAdded, onChanged, onGoProviders, onProvidersChanged } = props;
  const { t, lang } = useI18n();
  const st = useShellText();
  const [filter, setFilter] = useState<"all" | Kind>("all");
  const [query, setQuery] = useState("");
  const [creating, setCreating] = useState(false);
  const [gallery, setGallery] = useState(false);
  const [firstRun, setFirstRun] = useState(false);
  const importInput = useRef<HTMLInputElement>(null);
  const canEdit = orbit.role !== "viewer";
  const canManage = orbit.role === "owner" || orbit.role === "admin";
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short" });

  const rows = useMemo<Row[]>(() => {
    const list: Row[] = [];
    if (showAssistants)
      // Agents have a section of their own.
      for (const a of assistants) {
        const k = (a.config as { kind?: string }).kind;
        if (k === "agent") continue;
        list.push({ id: a.id, kind: k === "completion" ? "textgen" : "assistant", name: a.name, sub: a.config.model || t.notConfigured, updated: a.updated_at });
      }
    if (showFlows)
      for (const f of flows) {
        const live = f.live ? (f.changed ? `${t.flows.live(f.live.number)}, ${t.flows.changed}` : t.flows.live(f.live.number)) : t.flows.draft;
        list.push({ id: f.id, kind: f.kind === "chat" ? "chat" : "flow", name: f.name, sub: `${t.flows.steps(f.nodes)}, ${live}`, updated: f.updated_at });
      }
    return list.sort((a, b) => b.updated.localeCompare(a.updated));
  }, [assistants, flows, showAssistants, showFlows, t]);

  const q = query.trim().toLowerCase();
  const shown = rows.filter((r) => (filter === "all" || r.kind === filter) && (!q || r.name.toLowerCase().includes(q)));
  const kindName: Record<Kind, string> = { assistant: st.kindAssistant, textgen: st.kindTextGen, flow: st.kindFlow, chat: st.kindChatFlow };

  const showFirstRun = canManage && showAssistants && (firstRun || (loaded && providers.length === 0 && assistants.length === 0 && flows.length === 0));
  if (showFirstRun) {
    return (
      <FirstRun
        orbit={orbit}
        onConnected={() => {
          setFirstRun(true);
          onProvidersChanged();
        }}
        onDone={onOpen}
      />
    );
  }

  return (
    <>
      <p className="lead section-lead">{st.studioLead}</p>
      {loaded && showAssistants && providers.length === 0 && (
        <div className="nudge">
          <p>{st.studioNeedProvider}</p>
          <button className="btn btn-quiet" onClick={onGoProviders}>
            {st.studioGoProviders}
          </button>
        </div>
      )}

      <div className="studio-bar">
        <label className="field studio-search">
          <span className="sr-only">{st.studioSearch}</span>
          <input type="search" value={query} onChange={(e) => setQuery(e.target.value)} placeholder={st.studioSearchPlaceholder} />
        </label>
        <div className="segmented" role="group" aria-label={st.studioFilter}>
          {(
            [
              ["all", st.filterAll],
              ...(showAssistants ? ([["assistant", st.filterAssistant], ["textgen", st.filterTextGen]] as const) : []),
              ...(showFlows
                ? ([
                    ["flow", st.filterFlow],
                    ["chat", st.filterChat],
                  ] as const)
                : []),
            ] as [typeof filter, string][]
          ).map(([k, label]) => (
            <button key={k} type="button" aria-selected={filter === k} onClick={() => setFilter(k)}>
              {label}
            </button>
          ))}
        </div>
        {showFlows && (
          <Link className="btn btn-quiet studio-snippets" to={orbitPath(orbit.id, "snippets")}>
            {st.studioSnippets}
          </Link>
        )}
        {canEdit && (
          <Menu
            className="btn btn-primary studio-create"
            align="end"
            items={[
              { id: "scratch", label: st.createScratch, icon: "plus", onClick: () => setCreating(true) },
              { id: "template", label: st.createTemplate, icon: "templates", onClick: () => setGallery(true) },
              { id: "import", label: st.createImport, icon: "upload", onClick: () => importInput.current?.click() },
            ]}
          >
            <Icon name="plus" />
            {st.create}
          </Menu>
        )}
      </div>

      {shown.length === 0 ? (
        <p className="muted empty-line">{rows.length === 0 ? st.studioEmpty : st.studioNoMatch}</p>
      ) : (
        <ul className="assistant-rows studio-rows">
          <AnimatePresence initial={false}>
            {shown.map((r) => (
              <m.li key={r.id} layout initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }}>
                <Link className="assistant-row" to={r.kind === "textgen" ? textGenPath(orbit.id, r.id) : appPath(orbit.id, r.id)}>
                  {r.kind === "assistant" || r.kind === "textgen" ? (
                    <span className="assistant-bead" aria-hidden="true" data-ready={r.sub !== t.notConfigured || undefined} />
                  ) : (
                    <FlowMark kind={r.kind === "chat" ? "chat" : "flow"} />
                  )}
                  <span className="assistant-row-text">
                    <span className="assistant-row-name">{r.name}</span>
                    <span className="muted">{r.sub}</span>
                  </span>
                  <span className="app-type-tag">{kindName[r.kind]}</span>
                  <span className="muted assistant-row-date">{when.format(new Date(r.updated))}</span>
                </Link>
              </m.li>
            ))}
          </AnimatePresence>
        </ul>
      )}

      {canEdit && <ImportBlueprint orbitId={orbit.id} onDone={onChanged} inputRef={importInput} hideButton />}

      <AnimatePresence>
        {creating && (
          <CreateApp
            orbit={orbit}
            showAssistants={showAssistants}
            showFlows={showFlows}
            onClose={() => setCreating(false)}
            onCreated={(app) => {
              onAdded(app);
              onOpen(app.value.id);
            }}
          />
        )}
        {gallery && (
          <TemplateGallery
            orbit={orbit}
            providers={providers}
            onClose={() => setGallery(false)}
            onOpen={(_, id) => (setGallery(false), onOpen(id))}
            onCreated={onChanged}
          />
        )}
      </AnimatePresence>
    </>
  );
}

/** A small dialog: what to make and what to call it. */
function CreateApp(props: {
  orbit: Orbit;
  showAssistants: boolean;
  showFlows: boolean;
  onClose: () => void;
  onCreated: (app: { kind: "assistant"; value: Assistant } | { kind: "flow"; value: Flow }) => void;
}) {
  const { orbit, showAssistants, showFlows, onClose, onCreated } = props;
  const { t, lang } = useI18n();
  const st = useShellText();
  const [kind, setKind] = useState<Kind>(showAssistants ? "assistant" : "flow");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const opener = useRef<Element | null>(document.activeElement);
  useEffect(() => {
    input.current?.focus();
    const back = opener.current as HTMLElement | null;
    return () => back?.focus?.();
  }, []);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose]);

  const options: { k: Kind; name: string; hint: string }[] = [
    ...(showAssistants
      ? [
          { k: "assistant" as const, name: st.typeAssistant, hint: st.typeAssistantHint },
          { k: "textgen" as const, name: st.typeTextGen, hint: st.typeTextGenHint },
        ]
      : []),
    ...(showFlows
      ? [
          { k: "flow" as const, name: t.flows.kind.flow, hint: t.flows.kindHint.flow },
          { k: "chat" as const, name: t.flows.kind.chat, hint: t.flows.kindHint.chat },
        ]
      : []),
  ];

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault();
    // Read the form now: currentTarget is gone after the first await.
    const name = String(new FormData(e.currentTarget).get("name") ?? "");
    setBusy(true);
    setError(null);
    try {
      if (kind === "assistant") {
        onCreated({ kind: "assistant", value: await api.createAssistant(orbit.id, name) });
      } else if (kind === "textgen") {
        const app = await createTextGenerator(orbit.id, name);
        onClose();
        navigate(textGenPath(orbit.id, app.id));
      } else {
        const settings = await api.settings(orbit.id).catch(() => null);
        const f = await api.createFlow(orbit.id, {
          name,
          kind: kind === "chat" ? "chat" : "flow",
          credential_id: settings?.default_credential_id || undefined,
          model: settings?.default_model || undefined,
          locale: lang,
        });
        onCreated({ kind: "flow", value: f });
      }
    } catch (err) {
      setError(errorText(t, err));
      setBusy(false);
    }
  }

  return (
    <m.div className="dlg-scrim" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} transition={{ duration: 0.15 }} onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <m.form
        className="dlg"
        role="dialog"
        aria-modal="true"
        aria-labelledby="new-app-title"
        onSubmit={submit}
        noValidate
        initial={{ opacity: 0, y: 12 }}
        animate={{ opacity: 1, y: 0 }}
        exit={{ opacity: 0, y: 8 }}
        transition={{ duration: 0.18, ease: "easeOut" }}
      >
        <h2 id="new-app-title" className="dlg-title">
          {st.newAppTitle}
        </h2>
        <label className="field">
          <span className="field-label">{st.newAppName}</span>
          <input name="name" ref={input} maxLength={80} required placeholder={kind === "assistant" ? (lang === "ru" ? "Например, Поддержка клиентов" : "For example, Customer support") : t.flows.namePlaceholder} />
        </label>
        {options.length > 1 && (
          <fieldset className="flow-kinds">
            <legend className="field-label">{st.newAppType}</legend>
            {options.map((o) => (
              <label key={o.k} className="flow-kind" data-on={kind === o.k || undefined}>
                <input type="radio" name="kind" value={o.k} checked={kind === o.k} onChange={() => setKind(o.k)} />
                {o.k === "assistant" || o.k === "textgen" ? <span className="assistant-bead" aria-hidden="true" data-ready /> : <FlowMark kind={o.k} />}
                <span>
                  <span className="flow-kind-name">{o.name}</span>
                  <span className="muted">{o.hint}</span>
                </span>
              </label>
            ))}
          </fieldset>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        <div className="row-actions">
          <button className="btn btn-primary" type="submit" disabled={busy}>
            {st.newAppCreate}
          </button>
          <button className="btn btn-quiet" type="button" onClick={onClose}>
            {st.newAppCancel}
          </button>
        </div>
      </m.form>
    </m.div>
  );
}
