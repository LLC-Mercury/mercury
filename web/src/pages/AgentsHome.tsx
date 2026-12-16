import { useEffect, useState } from "react";
import { api, type Assistant, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { Link, appPath } from "../router";
import { useShellText } from "../shell/shellStrings";
import "./console.css";

/**
 * Agents: the assistants that have tools turned on. A plain list for now; it
 * loads what it shows and takes only the orbit, so it can be replaced as a whole.
 */
export function AgentsHome({ orbit }: { orbit: Orbit }) {
  const { t, lang } = useI18n();
  const st = useShellText();
  const [list, setList] = useState<Assistant[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const when = new Intl.DateTimeFormat(lang, { day: "numeric", month: "short" });

  useEffect(() => {
    api.assistants(orbit.id).then(
      (all) => setList(all.filter((a) => (a.config.agent?.tools?.length ?? 0) > 0)),
      (e) => setError(errorText(t, e)),
    );
  }, [orbit.id, t]);

  return (
    <>
      <p className="lead section-lead">{st.agentsLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      {list && list.length === 0 && <p className="muted empty-line">{st.agentsEmpty}</p>}
      {list && list.length > 0 && (
        <ul className="assistant-rows studio-rows agents-rows">
          {list.map((a) => (
            <li key={a.id}>
              <Link className="assistant-row" to={appPath(orbit.id, a.id)}>
                <span className="assistant-bead" aria-hidden="true" data-ready={Boolean(a.config.model) || undefined} />
                <span className="assistant-row-text">
                  <span className="assistant-row-name">{a.name}</span>
                  <span className="muted">{a.config.model || t.notConfigured}</span>
                </span>
                <span className="app-type-tag">{st.agentTools(a.config.agent?.tools?.length ?? 0)}</span>
                <span className="muted assistant-row-date">{when.format(new Date(a.updated_at))}</span>
              </Link>
            </li>
          ))}
        </ul>
      )}
    </>
  );
}
