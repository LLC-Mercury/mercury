import { m } from "motion/react";
import { useEffect, useRef, useState, type MouseEvent, type ReactNode } from "react";
import { Link, navigate } from "../router";
import { useNarrow } from "./Shell";
import { Icon, type IconName } from "./icons";
import { Menu, type MenuItem } from "./Menu";
import { useShellText } from "./shellStrings";

export type AppSection = { id: string; to: string; label: string; icon: IconName };

export type AppNavProps = {
  /** The list this app is in. `before` runs first (save, flush); navigation waits for it. */
  back: { to: string; label: string; before?: () => Promise<unknown> | void };
  glyph: IconName;
  /** Absent while the app loads. */
  name?: string;
  kind: string;
  status?: { live: boolean; label: string };
  sections: AppSection[];
  /** The "⋯" menu: what can be done to the app itself (rename, export, delete). Absent: no menu. */
  menu?: MenuItem[];
  activeId: string;
  navLabel: string;
};

const storeKey = "mercury.side.app";
function readCollapsed(): boolean {
  try {
    return localStorage.getItem(storeKey) === "1";
  } catch {
    return false;
  }
}

/**
 * The panel of one app (assistant, flow, knowledge base): where to go back to,
 * who this is, and its sections. Beside the global rail on wide screens; under
 * 900px it is a horizontal strip below the slim top bar (see shell.css).
 */
export function AppNav(props: AppNavProps) {
  const { back, glyph, name, kind, status, sections, menu, activeId, navLabel } = props;
  const st = useShellText();
  const [collapsed, setCollapsed] = useState(readCollapsed);
  // The strip under 900px always shows labels.
  const narrow = useNarrow();
  const rail = collapsed && !narrow;
  const linksRef = useRef<HTMLElement>(null);

  // On a phone the sections are a sideways strip: keep the open one in view.
  useEffect(() => {
    if (!narrow) return;
    const el = linksRef.current?.querySelector<HTMLElement>('[aria-current="page"]');
    if (!el || typeof el.scrollIntoView !== "function") return;
    const calm = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;
    el.scrollIntoView({ block: "nearest", inline: "center", behavior: calm ? "auto" : "smooth" });
  }, [narrow, activeId]);

  const toggle = () => {
    const next = !collapsed;
    setCollapsed(next);
    try {
      localStorage.setItem(storeKey, next ? "1" : "0");
    } catch {
      // Private mode: the choice lasts until reload.
    }
  };
  // In the rail a label turns visually hidden, so it still names the link.
  const lbl = (text: string) => (rail ? { title: text } : {});
  const labelClass = (c: string) => (rail ? `${c} sr-only` : c);

  const goBack = (e: MouseEvent<HTMLAnchorElement>) => {
    if (!back.before || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    // Let the page save first, then leave; a failed save must not trap the person here.
    e.preventDefault();
    Promise.resolve(back.before())
      .catch(() => undefined)
      .finally(() => navigate(back.to));
  };

  return (
    <div className={`app-nav${rail ? " is-rail" : ""}`}>
      <div className="app-nav-top">
        <Link className="side-link app-back" to={back.to} onClick={goBack} {...lbl(back.label)}>
          <span className="side-ico">
            <Icon name="back" />
          </span>
          <span className={labelClass("side-label")}>{back.label}</span>
        </Link>
        {menu && menu.length > 0 && (
          <Menu items={menu} className="side-icon-btn app-more" label={st.appActions} align="start">
            <Icon name="more" />
          </Menu>
        )}
        <button type="button" className="side-icon-btn app-collapse" onClick={toggle} aria-expanded={!rail} aria-label={rail ? st.expandApp : st.collapseApp} title={rail ? st.expandApp : st.collapseApp}>
          <Icon name="panel" />
        </button>
      </div>

      <div className="app-id">
        <span className="app-glyph" aria-hidden="true">
          <Icon name={glyph} />
        </span>
        <span className={rail ? "app-id-text sr-only" : "app-id-text"}>
          <span className="app-name" title={name}>
            {name || "…"}
          </span>
          <span className="app-kind-line">
            {kind}
            {status && (
              <>
                <span className={`app-dot${status.live ? " is-live" : ""}`} aria-hidden="true" />
                <span className="app-status">{status.label}</span>
              </>
            )}
          </span>
        </span>
      </div>

      <nav ref={linksRef} aria-label={navLabel} className="app-nav-links">
        <ul className="side-list">
          {sections.map((s) => {
            const active = s.id === activeId;
            return (
              <li key={s.id}>
                <Link className="side-link" to={s.to} aria-current={active ? "page" : undefined} title={s.label}>
                  {active && (
                    <m.span
                      className="side-rule"
                      layoutId="app-rule"
                      aria-hidden="true"
                      transition={{ type: "spring", stiffness: 500, damping: 40 }}
                    />
                  )}
                  <span className="side-ico">
                    <Icon name={s.icon} />
                  </span>
                  <span className={labelClass("side-label")}>{s.label}</span>
                </Link>
              </li>
            );
          })}
        </ul>
      </nav>
    </div>
  );
}

/** The app panel and the page of the app side by side (stacked under 900px). */
export function AppFrame({ nav, children }: { nav: AppNavProps; children: ReactNode }) {
  return (
    <div className="app-frame">
      <AppNav {...nav} />
      <div className="app-content">{children}</div>
    </div>
  );
}
