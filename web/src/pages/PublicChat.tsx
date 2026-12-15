import { useEffect, useMemo, useState } from "react";
import { publicChat, type PublicApp } from "../api";
import { Droplet } from "../components/Droplet";
import { useI18n } from "../i18n";
import { Chat } from "./Chat";

/** The page a published assistant's link opens: just the chat, no account needed. */
export function PublicChat({ code }: { code: string }) {
  const { t } = useI18n();
  const backend = useMemo(() => publicChat(code), [code]);
  const [app, setApp] = useState<PublicApp | null | "gone">(null);

  useEffect(() => {
    backend.info().then(
      (a) => {
        setApp(a);
        document.title = a.name;
      },
      () => setApp("gone"),
    );
  }, [backend]);

  if (app === null) {
    return (
      <div className="splash" aria-busy="true">
        <Droplet size={72} />
      </div>
    );
  }
  if (app === "gone") {
    return (
      <main className="public-gone">
        <Droplet size={72} />
        <h1>{t.chatUnavailable}</h1>
        <p className="muted">{t.chatUnavailableHint}</p>
      </main>
    );
  }
  return (
    <main className="public-page">
      <Chat backend={backend} scope={code} title={app.name} greeting={app.greeting} variables={app.variables} ready />
      <p className="public-foot">{t.poweredBy}</p>
    </main>
  );
}
