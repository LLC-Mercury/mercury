import { AnimatePresence } from "motion/react";
import { useState } from "react";
import type { Orbit, Provider } from "../api";
import { TemplateGallery } from "./Templates";
import type { TemplateCard } from "./client";
import { useTemplateText } from "./strings";

/** A row above the assistant and flow lists that opens the template gallery. */
export function TemplatesEntry(props: {
  orbit: Orbit;
  providers: Provider[];
  onOpenAssistant: (id: string) => void;
  onOpenFlow: (id: string) => void;
  onCreated: () => void;
}) {
  const { orbit, providers, onOpenAssistant, onOpenFlow, onCreated } = props;
  const x = useTemplateText();
  const [open, setOpen] = useState(false);

  function opened(kind: TemplateCard["kind"], id: string) {
    setOpen(false);
    if (kind === "assistant") onOpenAssistant(id);
    else onOpenFlow(id);
  }

  return (
    <>
      <div className="tpl-entry">
        <p className="muted">{x.openHint}</p>
        <button className="btn btn-quiet" onClick={() => setOpen(true)}>
          {x.open}
        </button>
      </div>
      <AnimatePresence>
        {open && (
          <TemplateGallery orbit={orbit} providers={providers} onClose={() => setOpen(false)} onOpen={opened} onCreated={onCreated} />
        )}
      </AnimatePresence>
    </>
  );
}
