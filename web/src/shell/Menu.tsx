import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Link } from "../router";
import { Icon, type IconName } from "./icons";

export type MenuItem =
  | {
      id: string;
      label: string;
      icon?: IconName;
      /** Any other glyph, for a row whose icon is not in the set. */
      iconNode?: ReactNode;
      /** A console path. */
      to?: string;
      /** An address outside the console, opened in a new tab. */
      href?: string;
      onClick?: () => void;
      danger?: boolean;
      /** Muted text at the end of the row (the current value of a setting, a version). */
      hint?: string;
      disabled?: boolean;
    }
  | { id: string; separator: true };

const items_selector = '[role="menuitem"]:not([aria-disabled="true"])';

/**
 * A button that opens a small menu: arrow keys move through the rows, Escape
 * closes it and returns to the button, a click outside closes it. One piece for
 * the account menu, the app's "⋯" menu, the create menu and the publish menu.
 */
export function Menu(props: {
  items: MenuItem[];
  /** The accessible name of the button, when its content is only an icon. */
  label?: string;
  className?: string;
  /** Where the list opens: below or above the button, and which edge it lines up with. */
  place?: "down" | "up";
  align?: "start" | "end";
  disabled?: boolean;
  title?: string;
  children: ReactNode;
}) {
  const { items, label, className, place = "down", align = "start", disabled, title, children } = props;
  const [open, setOpen] = useState(false);
  const wrap = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const popId = useId();

  const close = (refocus: boolean) => {
    setOpen(false);
    if (refocus) button.current?.focus();
  };

  useEffect(() => {
    if (!open) return;
    const away = (e: Event) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("pointerdown", away);
    return () => document.removeEventListener("pointerdown", away);
  }, [open]);

  // Land on the first row, so the keyboard continues from there.
  useEffect(() => {
    if (open) wrap.current?.querySelector<HTMLElement>(items_selector)?.focus();
  }, [open]);

  const move = (e: KeyboardEvent) => {
    if (e.key === "Escape" && open) {
      e.stopPropagation();
      close(true);
      return;
    }
    if (!open) return;
    if (e.key === "Tab") return setOpen(false);
    const rows = [...(wrap.current?.querySelectorAll<HTMLElement>(items_selector) ?? [])];
    const at = rows.indexOf(document.activeElement as HTMLElement);
    let next = -1;
    if (e.key === "ArrowDown") next = at < 0 ? 0 : (at + 1) % rows.length;
    else if (e.key === "ArrowUp") next = at <= 0 ? rows.length - 1 : at - 1;
    else if (e.key === "Home") next = 0;
    else if (e.key === "End") next = rows.length - 1;
    if (next >= 0) {
      e.preventDefault();
      rows[next]?.focus();
    }
  };

  return (
    <div className="menu-wrap" ref={wrap} onKeyDown={move}>
      <button
        ref={button}
        type="button"
        className={className}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-controls={open ? popId : undefined}
        aria-label={label}
        title={title ?? label}
        disabled={disabled}
        onClick={() => setOpen((o) => !o)}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown" && !open) {
            e.preventDefault();
            setOpen(true);
          }
        }}
      >
        {children}
      </button>
      {open && (
        <div className="menu-pop" id={popId} role="menu" aria-label={label} data-place={place} data-align={align}>
          {items.map((it) => {
            if ("separator" in it) return <hr key={it.id} className="menu-sep" />;
            const content = (
              <>
                {(it.icon || it.iconNode) && <span className="menu-ico">{it.iconNode ?? <Icon name={it.icon!} />}</span>}
                <span className="menu-label">{it.label}</span>
                {it.hint && <span className="menu-hint">{it.hint}</span>}
              </>
            );
            const cls = `menu-item${it.danger ? " is-danger" : ""}`;
            const done = () => setOpen(false);
            if (it.to && !it.disabled)
              return (
                <Link key={it.id} role="menuitem" className={cls} to={it.to} onClick={done}>
                  {content}
                </Link>
              );
            if (it.href && !it.disabled)
              return (
                <a key={it.id} role="menuitem" className={cls} href={it.href} target="_blank" rel="noreferrer" onClick={done}>
                  {content}
                </a>
              );
            return (
              <button
                key={it.id}
                type="button"
                role="menuitem"
                className={cls}
                aria-disabled={it.disabled || undefined}
                onClick={() => {
                  if (it.disabled) return;
                  done();
                  it.onClick?.();
                }}
              >
                {content}
              </button>
            );
          })}
        </div>
      )}
    </div>
  );
}
