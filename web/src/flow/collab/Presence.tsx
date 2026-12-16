import { ViewportPortal, useViewport } from "@xyflow/react";
import { useEffect, useReducer } from "react";
import type { CollabRoom, PeerView } from "./room";
import { useCollabText } from "./strings";

const initial = (name: string) => (name.trim().match(/[\p{L}\p{N}]/u)?.[0] ?? "?").toUpperCase();

/** The people who have this flow open, in the editor's header. */
export function PeerBar({ peers, leader }: { peers: PeerView[]; leader: boolean }) {
  const ct = useCollabText();
  if (peers.length < 2) return null;
  const shown = peers.slice(0, 6);
  const rest = peers.length - shown.length;
  return (
    <ul className="peer-bar" aria-label={ct.here}>
      {shown.map((p) => (
        <li
          key={p.session}
          className="peer-dot"
          style={{ ["--peer" as string]: p.color }}
          data-you={p.you || undefined}
          data-viewer={!p.canEdit || undefined}
          title={`${p.name}${p.you ? ` (${ct.you})` : ""}${!p.canEdit ? `, ${ct.viewing}` : ""}${p.you && leader ? `, ${ct.saver}` : ""}`}
        >
          {initial(p.name)}
        </li>
      ))}
      {rest > 0 && (
        <li className="peer-dot peer-more" title={ct.more(rest)}>
          +{rest}
        </li>
      )}
    </ul>
  );
}

const IDLE_MS = 5000;

/** Other people's pointers on the canvas; each one fades after five seconds without moving. */
export function RemoteCursors({ room }: { room: CollabRoom | null }) {
  const { zoom } = useViewport();
  const [, bump] = useReducer((x: number) => x + 1, 0);
  useEffect(() => {
    if (!room) return;
    let raf = 0;
    const off = room.subscribeCursors(() => {
      if (!raf) raf = requestAnimationFrame(() => ((raf = 0), bump()));
    });
    const tick = window.setInterval(bump, 1000);
    return () => {
      off();
      window.clearInterval(tick);
      cancelAnimationFrame(raf);
    };
  }, [room]);
  if (!room) return null;
  const now = Date.now();
  return (
    <ViewportPortal>
      {room
        .cursors()
        .filter((c) => now - c.at < IDLE_MS)
        .map((c) => (
          <div key={c.session} className="peer-cursor" style={{ transform: `translate(${c.x}px, ${c.y}px) scale(${1 / zoom})`, ["--peer" as string]: c.color }}>
            <svg width="16" height="20" viewBox="0 0 16 20" aria-hidden="true">
              <path d="M1.5 1.5v14l4-3.6 2.6 6 2.4-1-2.6-5.9H13z" fill="var(--peer)" stroke="var(--surface)" strokeWidth="1.2" strokeLinejoin="round" />
            </svg>
            <span className="peer-cursor-name">{c.name}</span>
          </div>
        ))}
    </ViewportPortal>
  );
}
