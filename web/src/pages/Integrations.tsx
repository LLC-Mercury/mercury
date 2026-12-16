import type { ReactNode } from "react";
import { Link, integrationsPath } from "../router";
import { NotFound } from "../router/NotFound";
import { Icon, type IconName } from "../shell/icons";
import { useShellText } from "../shell/shellStrings";
import "./console.css";

/** One section of Integrations. Its id is the last segment of the address (see INTEGRATION_SUBS). */
export type IntegrationSection = {
  id: string;
  label: string;
  icon: IconName;
  /** False when the person's role takes the section away. */
  visible: boolean;
  render: () => ReactNode;
};

/**
 * Integrations: its own left sub-navigation (models, tools, triggers, and what
 * comes later) and the open section on the right. The sections are a list, so a
 * new one is one more entry in Orbits.tsx.
 */
export function Integrations({ orbitId, sections, active }: { orbitId: string; sections: IntegrationSection[]; active?: string }) {
  const st = useShellText();
  const visible = sections.filter((s) => s.visible);
  const current = visible.find((s) => s.id === (active ?? visible[0]?.id));
  return (
    <div className="integrations">
      <nav className="int-nav" aria-label={st.integrationsLabel}>
        <ul className="side-list">
          {visible.map((s) => (
            <li key={s.id}>
              <Link className="side-link" to={integrationsPath(orbitId, s.id)} aria-current={s.id === current?.id ? "page" : undefined}>
                <span className="side-ico">
                  <Icon name={s.icon} />
                </span>
                <span className="side-label">{s.label}</span>
              </Link>
            </li>
          ))}
        </ul>
      </nav>
      <div className="int-body">{current ? current.render() : <NotFound what="tab" back={integrationsPath(orbitId)} />}</div>
    </div>
  );
}
