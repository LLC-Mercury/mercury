import { AnimatePresence, m } from "motion/react";
import { useState } from "react";
import type { Citation } from "../api";
import { useI18n } from "../i18n";

/** The passages an answer was given with: numbered chips that open the excerpt. */
export function Sources({ citations }: { citations?: Citation[] }) {
  const { t } = useI18n();
  const [open, setOpen] = useState<number | null>(null);
  if (!citations || citations.length === 0) return null;
  const shown = citations.find((c) => c.n === open);
  return (
    <div className="sources">
      <span className="sources-label">{t.lib.sources}</span>
      <ul className="source-chips">
        {citations.map((c) => (
          <li key={c.n}>
            <button
              className="source-chip"
              aria-expanded={open === c.n}
              onClick={() => setOpen((o) => (o === c.n ? null : c.n))}
            >
              <span className="source-n">{c.n}</span>
              <span className="source-name">
                {c.document_name}
                {c.page ? `, ${t.lib.page(c.page)}` : ""}
              </span>
            </button>
          </li>
        ))}
      </ul>
      <AnimatePresence initial={false}>
        {shown && (
          <m.blockquote
            key={shown.n}
            className="source-excerpt"
            initial={{ opacity: 0, height: 0 }}
            animate={{ opacity: 1, height: "auto" }}
            exit={{ opacity: 0, height: 0 }}
            transition={{ duration: 0.2 }}
          >
            {shown.content}
          </m.blockquote>
        )}
      </AnimatePresence>
    </div>
  );
}
