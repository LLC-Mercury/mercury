import { m } from "motion/react";
import { useState } from "react";
import type { Flow } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { CopyField } from "../pages/Access";
import { launchApi } from "./client";
import { SitePanel } from "./SitePanel";
import { useLaunchText } from "./strings";

type Public = Flow["public"];

/** FlowShare turns a flow's public page on or off and sets how it looks. */
export function FlowShare({ orbitId, flow, canEdit, onChange, omit }: { orbitId: string; flow: Flow; canEdit: boolean; onChange: (p: Public) => void; omit?: ("annotations" | "mcp")[] }) {
  const lt = useLaunchText();
  const { t } = useI18n();
  const [error, setError] = useState<string | null>(null);
  const pub = flow.public;
  const url = pub?.code ? `${location.origin}/c/${pub.code}` : "";

  const set = async (enabled: boolean, newLink = false) => {
    setError(null);
    try {
      onChange((await launchApi.setFlowPublic(orbitId, flow.id, enabled, newLink)).public);
    } catch (e) {
      setError(errorText(t, e));
    }
  };

  return (
    <m.div className="flow-pop flow-api flow-share" initial={{ opacity: 0, y: -6 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -6 }} transition={{ duration: 0.15 }}>
      <section className="access-block">
        <h3>{lt.linkTitle}</h3>
        <p className="muted">{lt.linkHint}</p>
        {!flow.live ? (
          <p className="access-note">{lt.linkNeedsPublish}</p>
        ) : pub?.enabled ? (
          <>
            <CopyField value={url} label={lt.linkTitle} />
            <div className="access-actions">
              <a className="btn btn-quiet" href={url} target="_blank" rel="noreferrer">
                {lt.open}
              </a>
              {canEdit && (
                <>
                  <button className="btn-text" onClick={() => window.confirm(lt.linkNewConfirm) && set(true, true)}>
                    {lt.linkNew}
                  </button>
                  <button className="btn-text danger-text" onClick={() => set(false)}>
                    {lt.linkDisable}
                  </button>
                </>
              )}
            </div>
          </>
        ) : (
          <>
            {pub?.code && <p className="access-note">{lt.linkOff}</p>}
            {canEdit && (
              <button className="btn btn-quiet" onClick={() => set(true)}>
                {lt.linkOn}
              </button>
            )}
          </>
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
      </section>
      <SitePanel
        orbitId={orbitId}
        appId={flow.id}
        kind={flow.kind === "chat" ? "chat_flow" : "flow"}
        canEdit={canEdit}
        code={pub?.enabled ? pub.code : undefined}
        appName={flow.name}
        omit={omit}
      />
    </m.div>
  );
}
