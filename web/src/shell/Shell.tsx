import { m } from "motion/react";
import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import type { Account } from "../api";
import { useBillingText } from "../billing/strings";
import { useI18n } from "../i18n";
import { Link, useRoute } from "../router";
import { useTheme } from "../theme";
import { Icon, ThemeIcon, type IconName } from "./icons";
import { useShellText } from "./shellStrings";
import "./shell.css";

export type NavItem = { id: string; to: string; label: string; icon: IconName; count?: number };
export type NavGroup = { id: string; label: string; items: NavItem[] };

/** What the sidebar's bottom area needs about the signed-in person. */
export type ShellUser = {
  account: Account;
  /** Where the operator link goes; absent when the person is not an operator. */
  operatorTo?: string;
  accountTo: string;
  onSignOut: () => void;
};

const narrowQuery = "(max-width: 899px)";

export function useNarrow() {
  return useSyncExternalStore(
    (cb) => {
      if (typeof matchMedia !== "function") return () => {};
      const mq = matchMedia(narrowQuery);
      mq.addEventListener("change", cb);
      return () => mq.removeEventListener("change", cb);
    },
    () => typeof matchMedia === "function" && matchMedia(narrowQuery).matches,
    () => false,
  );
}

// Two remembered choices: item pages (editors) start collapsed, the rest start open,
// and what the person picks in either place is kept for that place.
const storeKey = { page: "mercury.side.page", item: "mercury.side.item" } as const;
function readPref(kind: keyof typeof storeKey): boolean {
  try {
    const v = localStorage.getItem(storeKey[kind]);
    return v === null ? kind === "item" : v === "1";
  } catch {
    return kind === "item";
  }
}

/**
 * The console frame: a left sidebar (orbit switcher, grouped sections, the
 * person and settings) and the content on the right. Below 900px the sidebar
 * is an off-canvas drawer opened from a slim top bar.
 */
export function Shell(props: {
  user: ShellUser;
  groups: NavGroup[];
  activeId?: string;
  /** The orbit switcher, given whether the sidebar is an icon rail. */
  switcher?: (rail: boolean) => ReactNode;
  /** A link back to the orbits, for pages that have no sections of their own. */
  plain?: boolean;
  title?: string;
  crumb?: string;
  live?: boolean;
  /** An editor page: the sidebar starts collapsed and the top bar gives way. */
  itemMode?: boolean;
  children: ReactNode;
}) {
  const { user, groups, activeId, switcher, plain, title, crumb, live, itemMode = false, children } = props;
  const { t, lang, setLang } = useI18n();
  const st = useShellText();
  const bt = useBillingText();
  const { choice, cycle } = useTheme();
  const route = useRoute();
  const narrow = useNarrow();
  const [pref, setPref] = useState({ page: readPref("page"), item: readPref("item") });
  const [drawer, setDrawer] = useState(false);
  const menuBtn = useRef<HTMLButtonElement>(null);
  const closeBtn = useRef<HTMLButtonElement>(null);
  const wasOpen = useRef(false);

  const kind = itemMode ? "item" : "page";
  // The icon rail is for wide screens; the drawer always shows full labels.
  const rail = !narrow && pref[kind];
  const open = narrow && drawer;

  const toggle = () => {
    const next = !pref[kind];
    setPref((p) => ({ ...p, [kind]: next }));
    try {
      localStorage.setItem(storeKey[kind], next ? "1" : "0");
    } catch {
      // Private mode: the choice just lasts until reload.
    }
  };

  // Navigating, or growing past the breakpoint, closes the drawer.
  useEffect(() => setDrawer(false), [route, narrow]);

  useEffect(() => {
    if (open) {
      wasOpen.current = true;
      closeBtn.current?.focus();
    } else if (wasOpen.current) {
      wasOpen.current = false;
      menuBtn.current?.focus();
    }
  }, [open]);

  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setDrawer(false);
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [open]);

  const themeLabel = { system: t.themeSystem, light: t.themeLight, dark: t.themeDark }[choice];
  const lbl = (text: string) => (rail ? { title: text } : {});
  // In the rail a label turns visually hidden, so it still names the control.
  const labelClass = (c: string) => (rail ? `${c} sr-only` : c);

  const row = (to: string, icon: IconName, label: string, key?: string) => (
    <Link key={key} className="side-link" to={to} {...lbl(label)}>
      <span className="side-ico">
        <Icon name={icon} />
      </span>
      <span className={labelClass("side-label")}>{label}</span>
    </Link>
  );

  const hasSections = groups.length > 0;

  return (
    <div className={`shell${rail ? " is-rail" : ""}${itemMode ? " is-item" : ""}`}>
      <aside className={`shell-side${open ? " is-open" : ""}`} aria-label={st.sideLabel} inert={narrow && !open}>
        <div className="side-head">
          <Link className="side-brand" to="/" {...lbl("Mercury")}>
            <span className="side-ico">
              <Icon name="drop" />
            </span>
            <span className={labelClass("side-brand-name")}>Mercury</span>
          </Link>
          <button type="button" className="side-icon-btn side-collapse" onClick={toggle} aria-expanded={!pref[kind]} aria-label={pref[kind] ? st.expand : st.collapse} title={pref[kind] ? st.expand : st.collapse}>
            <Icon name="panel" />
          </button>
          <button ref={closeBtn} type="button" className="side-icon-btn side-close" onClick={() => setDrawer(false)} aria-label={st.closeMenu} title={st.closeMenu}>
            <Icon name="close" />
          </button>
        </div>

        {switcher?.(rail)}

        <div className="side-scroll">
          <nav aria-label={st.navLabel}>
            {plain && <ul className="side-list">{<li>{row("/", "orbit", st.toOrbits)}</li>}</ul>}
            {hasSections &&
              groups.map((g) => (
                <div className="side-group" role="group" aria-labelledby={`side-g-${g.id}`} key={g.id}>
                  <p id={`side-g-${g.id}`} className={labelClass("side-group-title")}>
                    {g.label}
                  </p>
                  <ul className="side-list">
                    {g.items.map((it) => {
                      const active = it.id === activeId;
                      return (
                        <li key={it.id}>
                          <Link className="side-link" to={it.to} aria-current={active ? "page" : undefined} {...lbl(it.label)}>
                            {active && (
                              <m.span
                                className="side-rule"
                                layoutId="side-rule"
                                aria-hidden="true"
                                transition={{ type: "spring", stiffness: 500, damping: 40 }}
                              />
                            )}
                            <span className="side-ico">
                              <Icon name={it.icon} />
                              {rail && !!it.count && (
                                <span className="side-pip" aria-hidden="true">
                                  {it.count}
                                </span>
                              )}
                            </span>
                            <span className={labelClass("side-label")}>{it.label}</span>
                            {!!it.count && <span className={rail ? "side-count sr-only" : "side-count"}>{it.count}</span>}
                          </Link>
                        </li>
                      );
                    })}
                  </ul>
                </div>
              ))}
          </nav>
        </div>

        <div className="side-foot">
          <Link className="side-link" to={user.accountTo} {...lbl(user.account.name)}>
            <span className="side-ico">
              <Icon name="account" />
            </span>
            <span className={labelClass("side-label")}>{user.account.name}</span>
          </Link>
          {user.operatorTo && row(user.operatorTo, "operator", bt.opTab)}
          <div className="side-tools">
            <button type="button" className="side-btn" onClick={cycle} title={themeLabel} aria-label={themeLabel}>
              <span className="side-ico">
                <ThemeIcon choice={choice} />
              </span>
            </button>
            <button type="button" className="side-btn" onClick={() => setLang(lang === "ru" ? "en" : "ru")} {...lbl(t.language)}>
              {rail ? (
                <span className="side-ico">
                  <Icon name="language" />
                </span>
              ) : null}
              <span className={labelClass("side-label")}>{t.language}</span>
            </button>
            <button type="button" className="side-btn" onClick={user.onSignOut} {...lbl(t.signOut)}>
              <span className="side-ico">
                <Icon name="signout" />
              </span>
              <span className={labelClass("side-label")}>{t.signOut}</span>
            </button>
          </div>
        </div>
      </aside>

      {open && <div className="shell-scrim" onClick={() => setDrawer(false)} aria-hidden="true" />}

      <div className="shell-main" inert={open}>
        <div className="shell-top">
          <button ref={menuBtn} type="button" className="side-icon-btn shell-menu" onClick={() => setDrawer(true)} aria-label={st.openMenu} title={st.openMenu} aria-expanded={open}>
            <Icon name="menu" />
          </button>
          {title && <h1 className="shell-title">{title}</h1>}
          {crumb && <span className="shell-crumb">{crumb}</span>}
          {live !== undefined && (
            <span className={`live ${live ? "is-live" : ""}`} title={live ? t.live : t.offline}>
              <span className="live-dot" aria-hidden="true" />
              <span className="sr-only">{live ? t.live : t.offline}</span>
            </span>
          )}
        </div>
        {children}
      </div>
    </div>
  );
}
