import { useState } from "react";
import { usePluginsText } from "./pluginsStrings";

/** A "Copy" button that says "Copied" for a moment. */
export function CopyButton({ text, label }: { text: string; label?: string }) {
  const s = usePluginsText().common;
  const [done, setDone] = useState(false);
  return (
    <button
      type="button"
      className="btn-text"
      aria-label={label}
      onClick={async () => {
        await navigator.clipboard?.writeText(text).catch(() => undefined);
        setDone(true);
        window.setTimeout(() => setDone(false), 1600);
      }}
    >
      {done ? s.copied : s.copy}
    </button>
  );
}
