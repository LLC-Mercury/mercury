import { useMemo } from "react";
import type { Account, Assistant, Flow, Orbit, Provider } from "../api";
import { useI18n } from "../i18n";
import { Link, appPath, orbitPath } from "../router";
import { textGenPath } from "../textgen/textGenApi";
import { useShellText } from "../shell/shellStrings";
import { TemplateGallery } from "../templates/Templates";
import { TagChips, useOrbitTags } from "../tags/TagUi";
import { tagsOf } from "../tags/tagModel";
import { FlowMark } from "./Studio";
import "./console.css";

/**
 * The first page of an orbit: a greeting, the apps worked on lately, and the
 * template gallery as part of the page.
 */
export function Home(props: {
  orbit: Orbit;
  account: Account;
  assistants: Assistant[];
  flows: Flow[];
  providers: Provider[];
  /** Templates make assistants and flows, so either area opens them. */
  canTemplates: boolean;
  onOpen: (id: string) => void;
  onCreated: () => void;
}) {
  const { orbit, account, assistants, flows, providers, canTemplates, onOpen, onCreated } = props;
  const { lang } = useI18n();
  const st = useShellText();
  const first = account.name.trim().split(/\s+/)[0] || account.name;
  const hour = new Date().getHours();
  const hello = hour < 5 ? st.greetNight : hour < 12 ? st.greetMorning : hour < 18 ? st.greetDay : st.greetEvening;
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short" });
  const { tags } = useOrbitTags(orbit.id);

  const recent = useMemo(
    () =>
      [
        ...assistants.filter((a) => (a.config as { kind?: string }).kind !== "agent").map((a) => ({ id: a.id, name: a.name, kind: "assistant" as const, text: (a.config as { kind?: string }).kind === "completion", sub: (a.config as { kind?: string }).kind === "completion" ? st.kindTextGen : st.kindAssistant, updated: a.updated_at, tag_ids: a.tag_ids ?? [] })),
        ...flows.map((f) => ({ id: f.id, name: f.name, kind: f.kind, text: false, sub: f.kind === "chat" ? st.kindChatFlow : st.kindFlow, updated: f.updated_at, tag_ids: f.tag_ids ?? [] })),
      ]
        .sort((a, b) => b.updated.localeCompare(a.updated))
        .slice(0, 6),
    [assistants, flows, st],
  );

  return (
    <div className="home">
      <header className="home-head">
        <h2 className="home-hello">
          {hello}, {first}
        </h2>
        <p className="muted">{st.homeLead}</p>
      </header>

      <section className="home-recent" aria-labelledby="home-recent-title">
        <div className="home-recent-head">
          <h3 id="home-recent-title">{st.recent}</h3>
          {recent.length > 0 && (
            <Link className="btn-text" to={orbitPath(orbit.id, "studio")}>
              {st.toStudio}
            </Link>
          )}
        </div>
        {recent.length === 0 ? (
          <p className="muted">{st.recentNone}</p>
        ) : (
          <ul className="recent-row">
            {recent.map((r) => (
              <li key={r.id}>
                <Link className="recent-card" to={r.text ? textGenPath(orbit.id, r.id) : appPath(orbit.id, r.id)}>
                  <span className="recent-glyph">{r.kind === "assistant" ? <span className="assistant-bead" aria-hidden="true" data-ready /> : <FlowMark kind={r.kind} />}</span>
                  <span className="recent-name">{r.name}</span>
                  <span className="muted recent-sub">
                    {r.sub}, {when.format(new Date(r.updated))}
                  </span>
                  <TagChips tags={tagsOf({ tag_ids: r.tag_ids }, tags)} max={3} />
                </Link>
              </li>
            ))}
          </ul>
        )}
      </section>

      {canTemplates && (
        <TemplateGallery
          inline
          orbit={orbit}
          providers={providers}
          onClose={() => undefined}
          onOpen={(_, id) => onOpen(id)}
          onCreated={onCreated}
        />
      )}
    </div>
  );
}
