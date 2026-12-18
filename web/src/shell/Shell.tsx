import { m } from "motion/react";
import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import type { Account } from "../api";
import { useBillingText } from "../billing/strings";
import { useI18n } from "../i18n";
import { Link, useRoute, useSearch } from "../router";
import { useTheme } from "../theme";
import { Icon, ThemeIcon, type IconName } from "./icons";
import { Menu, type MenuItem } from "./Menu";
import { useShellText } from "./shellStrings";
import { MercuryMark } from "../components/MercuryMark";
import "./shell.css";

export type NavItem = { id: string; to: string; label: string; icon: IconName; count?: number };
/** A published web app of the orbit: its name and the address of its public page. */
export type WebApp = { id: string; name: string; url: string };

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
  /** The main menu. Empty on pages that have none. */
  items: NavItem[];
  activeId?: string;
  /** The orbit's published apps, listed under the menu; the block is hidden when there are none. */
  webApps?: WebApp[];
  /** Mercury's version, when the server told it. */
  version?: string;
  /** The orbit switcher, given whether the sidebar is an icon rail. */
  switcher?: (rail: boolean) => ReactNode;
  /** A link back to the orbits, for pages that have no sections of their own. */
  plain?: boolean;
  title?: string;
  crumb?: string;
  live?: boolean;
  /** An editor page: the sidebar starts collapsed and the top bar gives way. */
  itemMode?: boolean;
  /** A small card above the account menu, such as the getting-started checklist; hidden in the icon rail. */
  aside?: ReactNode;
  children: ReactNode;
}) {
  const { user, items, activeId, webApps = [], version, switcher, plain, title, crumb, live, itemMode = false, aside, children } = props;
  const { t, lang, setLang } = useI18n();
  const st = useShellText();
  const bt = useBillingText();
  const search = useSearch().toString();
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
  useEffect(() => setDrawer(false), [route, search, narrow]);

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

  const accountItems: MenuItem[] = [
    { id: "account", label: st.account, icon: "account", to: user.accountTo },
    ...(user.operatorTo ? [{ id: "operator", label: bt.opTab, icon: "operator", to: user.operatorTo } as const] : []),
    { id: "sep1", separator: true },
    { id: "theme", label: themeLabel, iconNode: <ThemeIcon choice={choice} />, onClick: cycle },
    { id: "lang", label: t.language, icon: "language", onClick: () => setLang(lang === "ru" ? "en" : "ru"), hint: lang === "ru" ? "EN" : "RU" },
    { id: "sep2", separator: true },
    { id: "out", label: t.signOut, icon: "signout", onClick: user.onSignOut },
  ];
  const helpItems: MenuItem[] = [{ id: "about", label: version ? st.version(version) : st.poweredBy, icon: "help", disabled: true }];

  return (
    <div className={`shell${rail ? " is-rail" : ""}${itemMode ? " is-item" : ""}`}>
      <aside className={`shell-side${open ? " is-open" : ""}`} aria-label={st.sideLabel} inert={narrow && !open}>
        <div className="side-head">
          <Link className="side-brand" to="/" {...lbl("Mercury")}>
            <span className="side-ico">
              <MercuryMark size={30} decorative />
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
            {items.length > 0 && (
              <ul className="side-list">
                {items.map((it) => {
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
            )}
          </nav>

          {webApps.length > 0 && (
            <nav className="side-webapps" aria-labelledby="side-webapps-title">
              <p id="side-webapps-title" className={labelClass("side-group-title")}>
                {st.webApps}
              </p>
              <ul className="side-list">
                {webApps.map((w) => (
                  <li key={w.id}>
                    <a className="side-link" href={w.url} target="_blank" rel="noreferrer" title={rail ? `${w.name}. ${st.webAppOpens}` : st.webAppOpens}>
                      <span className="side-ico">
                        <Icon name="site" />
                      </span>
                      <span className={labelClass("side-label")}>{w.name}</span>
                      {!rail && (
                        <span className="side-ext">
                          <Icon name="external" />
                        </span>
                      )}
                    </a>
                  </li>
                ))}
              </ul>
            </nav>
          )}
        </div>

        {aside && !rail && <div className="side-aside">{aside}</div>}

        <div className="side-foot">
          <Menu items={accountItems} place="up" align="start" className="side-btn side-account" label={st.accountMenu} title={rail ? user.account.name : undefined}>
            <span className="side-ico">
              <Icon name="account" />
            </span>
            <span className={labelClass("side-label")}>{user.account.name}</span>
          </Menu>
          <Menu items={helpItems} place="up" align="end" className="side-btn side-help" label={st.helpMenu}>
            <span className="side-ico">
              <Icon name="help" />
            </span>
          </Menu>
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
