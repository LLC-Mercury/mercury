/** @jsxImportSource preact */
// The website widget: a floating button and a chat panel drawn right on the
// page (Preact, in a shadow root so the site's CSS cannot reach it), talking
// to the app's public chat API. data-mode="iframe" shows the full public page
// in a frame instead, and so does any app the small chat cannot serve.
//
//   <script src="https://mercury.example.com/embed.js" data-mercury="CODE"
//           data-color="#4f46e5" data-position="left" data-icon="💬"
//           data-label="Ask us" data-mode="iframe" defer></script>
import { render } from "preact";
import { useEffect, useRef, useState } from "preact/hooks";
import { Markdown } from "./markdown";
import { initial, problems, specsOf, toInputs, type VarSpec } from "./vars";
import css from "./widget.css?inline";

const accentColor: Record<string, string> = {
  mercury: "#2b3346",
  ocean: "#0e7490",
  forest: "#2f7d4f",
  amber: "#b45309",
  rose: "#be185d",
  violet: "#7c3aed",
  graphite: "#3f4654",
};

type Info = {
  kind: string;
  name: string;
  greeting?: string;
  variables?: string[];
  variable_specs?: VarSpec[];
  site: { title: string; icon: string; accent: string; starters: string[]; access: string; interface: string; follow_ups: boolean; widget_position: string; branding: boolean };
  /** The orbit's brand, already merged with the app's own settings by the server. */
  brand?: { name?: string; logo_url?: string; accent_hex?: string; hide_label: boolean };
};
type Msg = { id: string; role: "me" | "bot" | "err"; text: string; done?: boolean };
type Config = { code: string; origin: string; color?: string; icon?: string; label?: string; side?: string; mode: string; lang: string };

const text = {
  ru: { ask: "Задайте вопрос", send: "Отправить", stop: "Стоп", close: "Закрыть", again: "Новый диалог", chat: "Чат", next: "Что спросить дальше", fail: "Не получилось ответить. Попробуйте ещё раз.", limit: "Слишком много сообщений. Подождите минуту.", spend: "Ассистент сейчас недоступен.", powered: "На платформе Mercury", thinking: "Думаю", fields: "Поля", needVars: "Заполните поля над сообщением и отправьте снова.", req: "Заполните это поле", num: "Нужно число", opt: "Выберите вариант из списка" },
  en: { ask: "Ask a question", send: "Send", stop: "Stop", close: "Close", again: "New chat", chat: "Chat", next: "What to ask next", fail: "Could not answer. Please try again.", limit: "Too many messages. Wait a minute.", spend: "The assistant is unavailable right now.", powered: "Powered by Mercury", thinking: "Thinking", fields: "Fields", needVars: "Fill in the fields above the message and send again.", req: "This field is required", num: "Enter a number", opt: "Pick an option from the list" },
};

const visitorKey = "mercury-visitor";
const get = (k: string, s: Storage | undefined = safe(() => localStorage)) => safe(() => s?.getItem(k)) ?? null;
const put = (k: string, v: string, s: Storage | undefined = safe(() => localStorage)) => void safe(() => s?.setItem(k, v));
function safe<T>(f: () => T): T | undefined {
  try {
    return f();
  } catch {
    return undefined; // storage can be blocked on the host site
  }
}

class ApiFail extends Error {
  constructor(public status: number, public code: string, message: string) {
    super(message);
  }
}

function client(cfg: Config) {
  const base = `${cfg.origin}/api/v1/public/${encodeURIComponent(cfg.code)}`;
  const headers = (json: boolean): Record<string, string> => {
    const h: Record<string, string> = {};
    const id = get(visitorKey);
    if (id) h["X-Mercury-Visitor"] = id;
    if (json) h["Content-Type"] = "application/json";
    return h;
  };
  const call = async (path: string, init: RequestInit = {}) => {
    const res = await fetch(base + path, { ...init, headers: { ...headers(init.body !== undefined), ...(init.headers as Record<string, string>) }, credentials: "omit", mode: "cors" });
    const id = res.headers.get("X-Mercury-Visitor");
    if (id) put(visitorKey, id);
    if (!res.ok) {
      const body = await res.json().catch(() => null);
      throw new ApiFail(res.status, body?.error?.code ?? "unknown", body?.error?.message ?? res.statusText);
    }
    return res;
  };
  const json = (path: string, init?: RequestInit) => call(path, init).then((r) => r.json());
  return {
    info: (): Promise<Info> => json(""),
    history: (conv: string): Promise<{ data: { id: string; query: string; answer: string; status: string }[] }> => json(`/conversations/${conv}/messages`),
    followUps: (id: string): Promise<{ data: string[] }> => json(`/messages/${id}/follow-ups`, { method: "POST", body: "{}" }),
    /** ask streams one answer: on("start"|"message"|"message_end"|"error", data). */
    async ask(body: unknown, signal: AbortSignal, on: (type: string, d: Record<string, unknown>) => void) {
      const res = await call("/chat", { method: "POST", body: JSON.stringify(body), signal, headers: { Accept: "text/event-stream" } });
      if (!res.body) throw new ApiFail(res.status, "unknown", "no stream");
      const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
      let buf = "";
      for (;;) {
        const { value, done } = await reader.read();
        if (done) return;
        buf += value;
        let i: number;
        while ((i = buf.indexOf("\n\n")) >= 0) {
          const chunk = buf.slice(0, i);
          buf = buf.slice(i + 2);
          let type = "message";
          let data = "";
          for (const line of chunk.split("\n")) {
            if (line.startsWith("event: ")) type = line.slice(7);
            else if (line.startsWith("data: ")) data += line.slice(6);
          }
          if (data) on(type, JSON.parse(data));
        }
      }
    },
  };
}

const chatIcon = (
  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
    <path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12z" />
  </svg>
);
const closeIcon = (
  <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true">
    <path d="M6 6l12 12M18 6L6 18" />
  </svg>
);

function Widget({ cfg }: { cfg: Config }) {
  const tx = text[cfg.lang as "ru" | "en"] ?? text.en;
  const api = useRef(client(cfg)).current;
  const [open, setOpen] = useState(false);
  const [info, setInfo] = useState<Info | null>(null);
  const [frame, setFrame] = useState(cfg.mode === "iframe");
  const [msgs, setMsgs] = useState<Msg[]>([]);
  const [chips, setChips] = useState<string[]>([]);
  const [input, setInput] = useState("");
  const [busy, setBusy] = useState<AbortController | null>(null);
  const [vars, setVars] = useState<Record<string, string> | null>(null);
  const [varErrors, setVarErrors] = useState<Record<string, string>>({});
  const conv = useRef<string>(get(`mercury-conv-${cfg.code}`, safe(() => sessionStorage)) ?? "");
  const log = useRef<HTMLDivElement>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const loaded = useRef(false);

  // The page's own settings (read as soon as the script runs) decide the
  // colour and the corner; the script's attributes win when they are set. Apps the small chat cannot serve (forms,
  // members-only pages, flows) fall back to the framed page.
  useEffect(() => {
    if (loaded.current) return;
    loaded.current = true;
    if (cfg.mode === "iframe") return;
    api.info().then(
      async (i) => {
        setInfo(i);
        setVars(initial(specsOf(i)));
        if (i.kind !== "assistant" || i.site.access !== "link" || i.site.interface !== "chat") return setFrame(true);
        if (conv.current) {
          try {
            const h = await api.history(conv.current);
            setMsgs(h.data.flatMap((m): Msg[] => [{ id: m.id + "q", role: "me", text: m.query }, m.status === "done" ? { id: m.id, role: "bot", text: m.answer, done: true } : { id: m.id, role: "err", text: tx.fail }]));
          } catch {
            conv.current = "";
          }
        }
      },
      () => setFrame(true),
    );
  }, []);

  useEffect(() => {
    const el = log.current;
    if (el) el.scrollTop = el.scrollHeight;
  }, [msgs, chips]);

  useEffect(() => {
    if (open) field.current?.focus();
  }, [open, info]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && open) close();
    };
    const onMsg = (e: MessageEvent) => {
      if (e.origin === cfg.origin && e.data === "mercury:close") close();
    };
    document.addEventListener("keydown", onKey);
    window.addEventListener("message", onMsg);
    return () => {
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("message", onMsg);
    };
  });

  const close = () => {
    setOpen(false);
    button.current?.focus();
  };

  const site = info?.site;
  const brand = info?.brand;
  const color = cfg.color || brand?.accent_hex || accentColor[site?.accent ?? ""] || accentColor.mercury;
  const side = (cfg.side || site?.widget_position) === "left" ? "left" : "right";
  const label = cfg.label || tx.chat;
  const title = site?.title || info?.name || label;
  const icon = cfg.icon || site?.icon;

  async function send(asked?: string) {
    const q = (asked ?? input).trim();
    if (!q || busy) return;
    // The variables of the prompt are asked once, before the first message of a chat.
    const specs = info ? specsOf(info) : [];
    const first = !conv.current && specs.length > 0;
    if (first) {
      const bad = problems(specs, vars ?? {}, { required: tx.req, number: tx.num, option: tx.opt });
      setVarErrors(bad);
      if (Object.keys(bad).length > 0) return;
    }
    setInput("");
    setChips([]);
    const c = new AbortController();
    setBusy(c);
    const id = "b" + Date.now();
    setMsgs((l) => [...l, { id: id + "q", role: "me", text: q }, { id, role: "bot", text: "" }]);
    let mid = "";
    const patch = (f: (m: Msg) => Msg) => setMsgs((l) => l.map((m) => (m.id === id ? f(m) : m)));
    try {
      await api.ask({ query: q, conversation_id: conv.current || undefined, inputs: first ? toInputs(specs, vars ?? {}) : undefined }, c.signal, (type, d) => {
        if (type === "start") {
          conv.current = String(d.conversation_id);
          mid = String(d.message_id);
          put(`mercury-conv-${cfg.code}`, conv.current, safe(() => sessionStorage));
        } else if (type === "message") patch((m) => ({ ...m, text: m.text + String(d.delta) }));
        else if (type === "message_end") patch((m) => ({ ...m, done: true }));
        else if (type === "error") {
          const code = String(d.code);
          setMsgs((l) => [...l.filter((m) => m.id !== id || m.text), { id: id + "e", role: "err", text: code === "rate_limited" ? tx.limit : code === "missing_variable" || code === "invalid_variable" ? tx.needVars : code === "spend_limit_reached" ? tx.spend : tx.fail }]);
        }
      });
      if (site?.follow_ups && mid) api.followUps(mid).then((r) => setChips(r.data), () => undefined);
    } catch (e) {
      if (c.signal.aborted) patch((m) => ({ ...m, done: true }));
      else setMsgs((l) => [...l.filter((m) => m.id !== id || m.text), { id: id + "e", role: "err", text: e instanceof ApiFail && e.status === 429 ? tx.limit : e instanceof ApiFail && (e.code === "missing_variable" || e.code === "invalid_variable") ? tx.needVars : e instanceof ApiFail && e.code === "spend_limit_reached" ? tx.spend : tx.fail }]);
    } finally {
      setBusy(null);
      field.current?.focus();
    }
  }

  function reset() {
    busy?.abort();
    conv.current = "";
    put(`mercury-conv-${cfg.code}`, "", safe(() => sessionStorage));
    setMsgs([]);
    setChips([]);
  }

  const idle = icon ? <span aria-hidden="true">{icon.replace(/[<>&"]/g, "")}</span> : chatIcon;
  const started = msgs.length > 0;
  const specs = info ? specsOf(info) : [];
  const showVars = specs.length > 0 && !conv.current && vars !== null;
  const last = msgs[msgs.length - 1];

  return (
    <div class={`w ${side}`} style={{ "--c": color }}>
      <div class={`panel${open ? " open" : ""}`} id="mcy-panel" role="dialog" aria-label={title}>
        {frame ? (
          open && <iframe title={label} allow="clipboard-write; microphone" src={`${cfg.origin}/c/${encodeURIComponent(cfg.code)}?embed=1`} />
        ) : (
          <>
            <div class="head">
              {brand?.logo_url && <img class="logo" src={cfg.origin + brand.logo_url} alt={brand.name ?? ""} />}
              <h2>{title}</h2>
              {started && (
                <button class="x" type="button" aria-label={tx.again} title={tx.again} onClick={reset}>
                  ↺
                </button>
              )}
              <button class="x" type="button" aria-label={tx.close} title={tx.close} onClick={close}>
                ×
              </button>
            </div>
            <div class="log" ref={log} role="log" aria-live="polite" aria-relevant="additions text">
              {info?.greeting && <div class="m bot">{info.greeting}</div>}
              {showVars && (
                <div class="vars" role="group" aria-label={tx.fields}>
                  {specs.map((v) => {
                    const id = `mcy-v-${v.name}`;
                    const val = vars?.[v.name] ?? "";
                    const set = (x: string) => {
                      setVars({ ...vars, [v.name]: x });
                      if (varErrors[v.name]) setVarErrors({ ...varErrors, [v.name]: "" });
                    };
                    return (
                      <div class="vf" key={v.name}>
                        <label for={id}>
                          {v.label || v.name}
                          {v.required ? " *" : ""}
                        </label>
                        {v.type === "select" ? (
                          <select id={id} value={val} aria-invalid={!!varErrors[v.name]} onChange={(e) => set((e.target as HTMLSelectElement).value)}>
                            <option value="">—</option>
                            {(v.options ?? []).map((o) => (
                              <option key={o} value={o}>
                                {o}
                              </option>
                            ))}
                          </select>
                        ) : v.type === "paragraph" ? (
                          <textarea id={id} rows={3} value={val} maxLength={2000} aria-invalid={!!varErrors[v.name]} onInput={(e) => set((e.target as HTMLTextAreaElement).value)} />
                        ) : (
                          <input id={id} type={(v.type === "number" ? "number" : "text") as "text"} value={val} maxLength={2000} aria-invalid={!!varErrors[v.name]} onInput={(e) => set((e.target as HTMLInputElement).value)} />
                        )}
                        {varErrors[v.name] && <span class="ve" role="alert">{varErrors[v.name]}</span>}
                      </div>
                    );
                  })}
                </div>
              )}
              {msgs.map((m) =>
                m.role === "err" ? (
                  <div class="err" role="alert" key={m.id}>
                    {m.text}
                  </div>
                ) : (
                  <div class={`m ${m.role}`} key={m.id}>
                    {m.role === "me" ? m.text : m.text ? <Markdown text={m.text} /> : <span class="dots" role="status" aria-label={tx.thinking}><i /><i /><i /></span>}
                  </div>
                ),
              )}
              {!started && site?.starters?.length ? (
                <div class="chips" aria-label={tx.next}>
                  {site.starters.map((q) => (
                    <button class="chip" type="button" key={q} onClick={() => send(q)}>
                      {q}
                    </button>
                  ))}
                </div>
              ) : null}
              {chips.length > 0 && last?.done && (
                <div class="chips" aria-label={tx.next}>
                  {chips.map((q) => (
                    <button class="chip" type="button" key={q} onClick={() => send(q)}>
                      {q}
                    </button>
                  ))}
                </div>
              )}
            </div>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                busy ? busy.abort() : send();
              }}
            >
              <textarea
                ref={field}
                rows={1}
                value={input}
                maxLength={4000}
                placeholder={tx.ask}
                aria-label={tx.ask}
                onInput={(e) => setInput((e.target as HTMLTextAreaElement).value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
                    e.preventDefault();
                    send();
                  }
                }}
              />
              <button class="send" type={busy ? "button" : "submit"} disabled={!busy && !input.trim()} onClick={busy ? () => busy.abort() : undefined}>
                {busy ? tx.stop : tx.send}
              </button>
            </form>
            {(brand ? !brand.hide_label : site?.branding) && <div class="brand">{tx.powered}</div>}
          </>
        )}
      </div>
      <button class="btn" type="button" ref={button} aria-label={label} aria-expanded={open} aria-controls="mcy-panel" onClick={() => setOpen(!open)}>
        {open ? closeIcon : idle}
      </button>
    </div>
  );
}

function start() {
  const s = document.currentScript as HTMLScriptElement | null;
  const w = window as unknown as { __mercuryEmbed?: boolean };
  const code = s?.getAttribute("data-mercury");
  if (!s || !code || w.__mercuryEmbed) return;
  w.__mercuryEmbed = true;
  const attr = (n: string) => s.getAttribute(n) || undefined;
  const lang = (attr("data-lang") || document.documentElement.lang || navigator.language || "en").toLowerCase().startsWith("ru") ? "ru" : "en";
  const cfg: Config = {
    code,
    origin: new URL(s.src, location.href).origin,
    color: attr("data-color"),
    icon: attr("data-icon"),
    label: attr("data-label"),
    side: attr("data-position"),
    mode: attr("data-mode") === "iframe" ? "iframe" : "inline",
    lang,
  };
  const host = document.createElement("div");
  host.setAttribute("data-mercury-widget", "");
  const root = host.attachShadow({ mode: "open" });
  const style = document.createElement("style");
  style.textContent = css;
  root.appendChild(style);
  const mount = document.createElement("div");
  root.appendChild(mount);
  const add = () => {
    document.body.appendChild(host);
    render(<Widget cfg={cfg} />, mount);
  };
  if (document.body) add();
  else document.addEventListener("DOMContentLoaded", add);
}

start();
