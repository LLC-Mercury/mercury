import { useCallback, useEffect, useState } from "react";
import { api, type Orbit } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";
import { PublishTemplate } from "../templates/PublishTemplate";
import { templatesApi, type TemplateCard } from "../templates/client";
import { marketApi } from "./client";
import { pick } from "./EntryDrawer";
import { useMarketText } from "./strings";

type App = { id: string; name: string; kind: "assistant" | "flow" | "chat_flow" };

/** Saves text as a file in the browser. */
function download(name: string, type: string, body: string) {
  const url = URL.createObjectURL(new Blob([body], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/** The creator area: templates published in this orbit, sharing them as files, and publishing an app. */
export function Publications({ orbit, onChanged }: { orbit: Orbit; onChanged: () => void }) {
  const x = useMarketText();
  const { t, lang } = useI18n();
  const [list, setList] = useState<TemplateCard[] | null>(null);
  const [apps, setApps] = useState<App[]>([]);
  const [appId, setAppId] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState("");
  const [reload, setReload] = useState(0);
  const canEdit = orbit.role !== "viewer";
  const canShare = orbit.role === "owner" || orbit.role === "admin";

  useEffect(() => {
    let live = true;
    templatesApi.mine(orbit.id).then(
      (r) => live && setList(r.data),
      (e) => live && setError(errorText(t, e)),
    );
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [orbit.id, reload]);

  useEffect(() => {
    let live = true;
    Promise.all([api.assistants(orbit.id), api.flows(orbit.id)]).then(
      ([a, f]) => {
        if (!live) return;
        setApps([
          ...a.map((v): App => ({ id: v.id, name: v.name, kind: "assistant" })),
          ...f.map((v): App => ({ id: v.id, name: v.name, kind: v.kind === "chat" ? "chat_flow" : "flow" })),
        ]);
      },
      () => undefined,
    );
    return () => {
      live = false;
    };
  }, [orbit.id]);

  // Re-reads the list (and the catalog) after a publication or a deletion.
  const refresh = useCallback(() => {
    setReload((n) => n + 1);
    onChanged();
  }, [onChanged]);

  async function share(id: string, part: "index" | "template") {
    setBusy(id + part);
    setError(null);
    try {
      const r = await marketApi.exportPublication(orbit.id, id);
      if (part === "index") download("index.json", "application/json", JSON.stringify(r.index, null, 2));
      else download(r.file_name, "application/yaml", r.file);
    } catch {
      setError(x.exportFailed);
    } finally {
      setBusy("");
    }
  }

  async function remove(c: TemplateCard) {
    if (!window.confirm(x.confirmDelete)) return;
    setBusy(c.id + "del");
    try {
      await templatesApi.remove(orbit.id, c.id);
      refresh();
    } catch (e) {
      setError(errorText(t, e));
    } finally {
      setBusy("");
    }
  }

  const mine = (list ?? []).filter((c) => c.source === "user");
  const app = apps.find((a) => a.id === appId);
  const kindLabel = (k: string) => (k === "assistant" ? x.assistant : k === "chat_flow" ? x.chatFlow : x.flow);

  return (
    <div className="mp-mine">
      <p className="muted mp-lead">{x.mineLead}</p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <h3 className="tpl-section-title">
        {x.publishedList}
        <span className="muted tpl-section-count">{mine.length}</span>
      </h3>
      {list && mine.length === 0 && (
        <p className="muted empty-line">
          {x.mineEmpty} {x.mineEmptyHint}
        </p>
      )}
      <ul className="mp-pubs">
        {mine.map((c) => (
          <li key={c.id} className="mp-pub">
            <div className="mp-pub-main">
              <span className="mp-pub-title">
                {c.icon && <span aria-hidden="true">{c.icon} </span>}
                {pick(c.title, lang)}
              </span>
              <span className="muted mp-pub-meta">
                {kindLabel(c.kind)} · {x.versionLabel(String(c.version ?? 1))} · {c.scope === "instance" ? x.origins.instance : x.origins.orbit}
                {c.mine ? ` · ${x.you}` : c.author ? ` · ${c.author.name}` : ""}
              </span>
            </div>
            <div className="mp-pub-actions">
              {c.can_delete && (
                <>
                  <button className="btn btn-quiet" disabled={busy !== ""} onClick={() => share(c.id, "index")}>
                    {x.exportIndex}
                  </button>
                  <button className="btn btn-quiet" disabled={busy !== ""} onClick={() => share(c.id, "template")}>
                    {x.exportTemplate}
                  </button>
                  <button className="btn btn-quiet" disabled={busy !== ""} onClick={() => remove(c)}>
                    {x.deleteIt}
                  </button>
                </>
              )}
            </div>
          </li>
        ))}
      </ul>
      {mine.length > 0 && canShare && <p className="muted mp-hint">{x.exportHint}</p>}
      {mine.length > 0 && !canShare && <p className="muted mp-hint">{x.viewOnly}</p>}

      <h3 className="tpl-section-title">{x.publishNew}</h3>
      {apps.length === 0 ? (
        <p className="muted">{x.publishNoApps}</p>
      ) : (
        <label className="field mp-pick">
          <span className="field-label">{x.publishPick}</span>
          <select value={appId} onChange={(e) => setAppId(e.target.value)}>
            <option value="">{x.publishPickNone}</option>
            {apps.map((a) => (
              <option key={a.id} value={a.id}>
                {a.name} ({kindLabel(a.kind)})
              </option>
            ))}
          </select>
        </label>
      )}
      <p className="muted mp-hint">{x.republishHint}</p>
      {app && (
        <PublishTemplate key={app.id} orbitId={orbit.id} appId={app.id} appName={app.name} canEdit={canEdit} onPublished={refresh} />
      )}
    </div>
  );
}
