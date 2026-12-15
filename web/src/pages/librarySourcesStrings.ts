import { useI18n } from "../i18n";

const ru = {
  addSite: "Добавить сайт",
  addNotion: "Подключить Notion",
  or: "Или подключите источник, и документы будут обновляться сами:",
  title: "Источники",
  siteTitle: "Сайт",
  notionTitle: "Notion",
  url: "Адрес сайта",
  urlPlaceholder: "https://help.example.ru/docs/",
  urlHint: "Mercury начнёт с этой страницы и пойдёт по ссылкам внутри сайта.",
  crawlSettings: "Настройки обхода",
  maxPages: "Сколько страниц, не больше",
  maxDepth: "Глубина ссылок",
  maxDepthHint: "0 — только эта страница, 1 — и страницы по ссылкам с неё, и так далее.",
  samePath: "Не выходить за раздел из адреса",
  useSitemap: "Взять страницы из sitemap.xml",
  include: "Только адреса по шаблону",
  exclude: "Пропускать адреса по шаблону",
  patternsHint: "По одному на строку, * — любые символы. Например, /blog/*",
  schedule: "Обновлять",
  schedules: { off: "вручную", daily: "каждый день", weekly: "каждую неделю" } as Record<string, string>,
  check: "Проверить",
  checking: "Проверяю…",
  addAndLoad: "Добавить и загрузить",
  connect: "Подключить",
  adding: "Добавляю…",
  cancel: "Отмена",
  previewSite: (title: string) => `Стартовая страница: «${title}». Первые страницы, которые загрузятся:`,
  previewNone: "Других страниц не нашлось: загрузится только стартовая.",
  previewNotion: (ws: string) => `Токен подходит, пространство «${ws}». Интеграция видит:`,
  previewNotionNone: "Пока ни одной страницы. Поделитесь страницами с интеграцией (шаг 3) и проверьте ещё раз.",
  notionSteps: [
    "Откройте notion.so/my-integrations и создайте внутреннюю интеграцию (Internal) с правом «Read content».",
    "Скопируйте её токен — Internal Integration Secret, он начинается с ntn_ или secret_.",
    "В Notion откройте нужные страницы, нажмите «•••» → «Connections» и добавьте интеграцию. Вложенные страницы подтянутся сами.",
  ],
  token: "Токен интеграции",
  tokenHint: "Хранится зашифрованным и больше нигде не показывается.",
  rootPages: "Только эти страницы",
  rootPagesHint: "Ссылки на страницы Notion, по одной на строку, вместе со вложенными. Пусто — все страницы, которыми поделились.",
  syncing: (n: number) => (n > 0 ? `Синхронизация… ${pages(n)}` : "Синхронизация…"),
  idle: (n: number) => pages(n),
  never: "ещё не синхронизировался",
  synced: (when: string) => `обновлено ${when}`,
  next: (when: string) => `следующее ${when}`,
  result: (r: SyncResultLike) => {
    const out: string[] = [];
    if (r.added) out.push(`новых ${r.added}`);
    if (r.updated) out.push(`изменилось ${r.updated}`);
    if (r.removed) out.push(`удалено ${r.removed}`);
    if (r.failed) out.push(`не открылось ${r.failed}`);
    return out.length ? out.join(", ") : "без изменений";
  },
  sync: "Синхронизировать",
  remove: "Удалить",
  removeConfirm: (name: string, n: number) =>
    n > 0 ? `Удалить источник «${name}» и ${pages(n)} из базы?` : `Удалить источник «${name}»?`,
  replaceToken: "Заменить токен",
  saveToken: "Сохранить",
  badge: { web: "Сайт", notion: "Notion" } as Record<string, string>,
  openPage: "Открыть страницу",
  errors: {
    egress_blocked: "Адрес во внутренней сети. Такие адреса открываются, только если на сервере включён MERCURY_ALLOW_PRIVATE_EGRESS.",
    robots_disallowed: "Сайт запретил обход этой страницы в robots.txt.",
    fetch_failed: "Не удалось открыть стартовую страницу.",
    page_too_large: "Стартовая страница больше 5 МБ.",
    not_html: "По этому адресу не веб-страница.",
    notion_unauthorized: "Notion не принял токен. Скопируйте Internal Integration Secret ещё раз, целиком.",
    notion_not_shared: "Notion не видит страницу. Откройте её в Notion, нажмите «•••» → «Connections» и добавьте интеграцию.",
    notion_forbidden: "Интеграции не хватает права читать страницы. Включите «Read content» в её настройках.",
    notion_rate_limited: "Notion просит подождать. Попробуйте чуть позже.",
    notion_unreachable: "Не получилось связаться с Notion.",
    notion_unavailable: "Notion сейчас недоступен. Попробуйте позже.",
    notion_error: "Notion ответил ошибкой.",
    source_busy: "Источник уже синхронизируется.",
    rate_limited: "Слишком много проверок подряд. Подождите минуту.",
    sources_off: "Источники выключены на этом сервере.",
    invalid_config: "Настройки источника испорчены. Удалите его и добавьте заново.",
    internal: "Что-то пошло не так на сервере.",
  } as Record<string, string>,
  withDetail: ["fetch_failed", "notion_error", "internal"],
  fields: {
    url: "Адрес сайта",
    max_pages: "Сколько страниц",
    max_depth: "Глубина ссылок",
    include: "Только адреса",
    exclude: "Пропускать адреса",
    token: "Токен",
    root_pages: "Страницы",
    schedule: "Обновлять",
    name: "Название",
    kind: "Источник",
  } as Record<string, string>,
  reasons: {
    required: "заполните поле",
    invalid: "не похоже на правильное значение",
    scheme: "нужен адрес на http или https",
    range: "число вне допустимых границ",
    too_long: "слишком длинно",
    too_many: "слишком много",
    immutable: "нельзя изменить",
  } as Record<string, string>,
  invalid: "Проверьте поле",
};

type SyncResultLike = { added: number; updated: number; removed: number; failed: number };

function pages(n: number): string {
  const d = n % 10;
  const h = n % 100;
  if (d === 1 && h !== 11) return `${n} страница`;
  if (d >= 2 && d <= 4 && (h < 12 || h > 14)) return `${n} страницы`;
  return `${n} страниц`;
}

const en: typeof ru = {
  addSite: "Add a website",
  addNotion: "Connect Notion",
  or: "Or connect a source, and its documents will stay up to date:",
  title: "Sources",
  siteTitle: "Website",
  notionTitle: "Notion",
  url: "Site address",
  urlPlaceholder: "https://help.example.com/docs/",
  urlHint: "Mercury starts on this page and follows links within the site.",
  crawlSettings: "Crawl settings",
  maxPages: "Pages, at most",
  maxDepth: "Link depth",
  maxDepthHint: "0 is this page only, 1 adds the pages it links to, and so on.",
  samePath: "Stay within the section in the address",
  useSitemap: "Take pages from sitemap.xml",
  include: "Only addresses matching",
  exclude: "Skip addresses matching",
  patternsHint: "One per line, * is any characters. For example, /blog/*",
  schedule: "Update",
  schedules: { off: "by hand", daily: "every day", weekly: "every week" },
  check: "Check",
  checking: "Checking…",
  addAndLoad: "Add and load",
  connect: "Connect",
  adding: "Adding…",
  cancel: "Cancel",
  previewSite: (title) => `Start page: “${title}”. The first pages to load:`,
  previewNone: "No other pages found: only the start page will load.",
  previewNotion: (ws) => `The token works, workspace “${ws}”. The integration sees:`,
  previewNotionNone: "No pages yet. Share pages with the integration (step 3) and check again.",
  notionSteps: [
    "Open notion.so/my-integrations and create an internal integration with the “Read content” capability.",
    "Copy its token, the Internal Integration Secret; it starts with ntn_ or secret_.",
    "In Notion, open the pages you need, choose ••• → Connections and add the integration. Pages inside them come along.",
  ],
  token: "Integration token",
  tokenHint: "Stored encrypted and never shown again.",
  rootPages: "Only these pages",
  rootPagesHint: "Links to Notion pages, one per line, with the pages inside them. Empty means every page shared with the integration.",
  syncing: (n) => (n > 0 ? `Syncing… ${enPages(n)}` : "Syncing…"),
  idle: (n) => enPages(n),
  never: "not synced yet",
  synced: (when) => `updated ${when}`,
  next: (when) => `next ${when}`,
  result: (r) => {
    const out: string[] = [];
    if (r.added) out.push(`${r.added} new`);
    if (r.updated) out.push(`${r.updated} changed`);
    if (r.removed) out.push(`${r.removed} removed`);
    if (r.failed) out.push(`${r.failed} failed to open`);
    return out.length ? out.join(", ") : "no changes";
  },
  sync: "Sync",
  remove: "Remove",
  removeConfirm: (name, n) => (n > 0 ? `Remove the source “${name}” and its ${enPages(n)}?` : `Remove the source “${name}”?`),
  replaceToken: "Replace token",
  saveToken: "Save",
  badge: { web: "Website", notion: "Notion" },
  openPage: "Open the page",
  errors: {
    egress_blocked: "The address is in a private network. Such addresses open only when the server sets MERCURY_ALLOW_PRIVATE_EGRESS.",
    robots_disallowed: "The site's robots.txt does not allow crawling this page.",
    fetch_failed: "Could not open the start page.",
    page_too_large: "The start page is larger than 5 MB.",
    not_html: "This address is not a web page.",
    notion_unauthorized: "Notion did not accept the token. Copy the whole Internal Integration Secret again.",
    notion_not_shared: "Notion cannot see the page. Open it in Notion, choose ••• → Connections and add the integration.",
    notion_forbidden: "The integration may not read pages. Turn on “Read content” in its settings.",
    notion_rate_limited: "Notion asks to slow down. Try again a bit later.",
    notion_unreachable: "Could not reach Notion.",
    notion_unavailable: "Notion is unavailable right now. Try again later.",
    notion_error: "Notion answered with an error.",
    source_busy: "This source is already syncing.",
    rate_limited: "Too many checks in a row. Wait a minute.",
    sources_off: "Sources are turned off on this server.",
    invalid_config: "The source settings are broken. Remove it and add it again.",
    internal: "Something went wrong on the server.",
  },
  withDetail: ["fetch_failed", "notion_error", "internal"],
  fields: {
    url: "Site address",
    max_pages: "Pages",
    max_depth: "Link depth",
    include: "Only addresses",
    exclude: "Skip addresses",
    token: "Token",
    root_pages: "Pages",
    schedule: "Update",
    name: "Name",
    kind: "Source",
  },
  reasons: {
    required: "fill it in",
    invalid: "does not look right",
    scheme: "use an http or https address",
    range: "the number is out of range",
    too_long: "too long",
    too_many: "too many",
    immutable: "cannot change",
  },
  invalid: "Check the field",
};

function enPages(n: number): string {
  return n === 1 ? "1 page" : `${n} pages`;
}

export type LibrarySourcesText = typeof ru;

export function useLibrarySourcesText(): LibrarySourcesText {
  return useI18n().lang === "ru" ? ru : en;
}
