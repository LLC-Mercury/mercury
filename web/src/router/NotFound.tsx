import { useI18n } from "../i18n";
import { Link } from "./index";

const text = {
  ru: {
    pageTitle: "Страница не найдена",
    pageBody: "Такого адреса в консоли нет. Возможно, ссылка неполная.",
    orbitTitle: "Orbit не найден",
    orbitBody: "Такого Orbit нет, или у вас нет к нему доступа. Попросите владельца пригласить вас.",
    tabTitle: "Раздел недоступен",
    tabBody: "Этого раздела нет, или ваша роль в этом Orbit его не открывает.",
    home: "К списку Orbit",
    first: "К доступному разделу",
  },
  en: {
    pageTitle: "Page not found",
    pageBody: "There is no such address in the console. The link may be incomplete.",
    orbitTitle: "Orbit not found",
    orbitBody: "This orbit does not exist, or you do not have access to it. Ask its owner to invite you.",
    tabTitle: "Section not available",
    tabBody: "This section does not exist, or your role in this orbit does not open it.",
    home: "Back to your orbits",
    first: "Go to an available section",
  },
};

/** What a link that leads nowhere shows, with a way back. */
export function NotFound(props: { what: "page" | "orbit" | "tab"; back?: string }) {
  const s = text[useI18n().lang === "ru" ? "ru" : "en"];
  const { what, back } = props;
  return (
    <div className="not-found" role="alert">
      <h1>{s[`${what}Title` as "pageTitle"]}</h1>
      <p className="muted">{s[`${what}Body` as "pageBody"]}</p>
      <Link className="btn btn-quiet" to={back ?? "/"}>
        {what === "tab" && back ? s.first : s.home}
      </Link>
    </div>
  );
}

/** A whole page of it, for a path outside the console. */
export function NotFoundPage() {
  return (
    <main className="orbits">
      <NotFound what="page" />
    </main>
  );
}
