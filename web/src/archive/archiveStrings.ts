import { useI18n } from "../i18n";

const plural = (n: number, one: string, few: string, many: string) =>
  n % 10 === 1 && n % 100 !== 11 ? one : n % 10 >= 2 && n % 10 <= 4 && (n % 100 < 10 || n % 100 >= 20) ? few : many;

const ru = {
  title: "Архив логов",
  lead: "Диалоги, ответы, запуски процессов и их шаги со временем накапливаются. Выберите, сколько дней хранить их в базе: более старые раз в сутки сжимаются в файл (один на день) и убираются из базы. Файл можно скачать.",
  loading: "Загружаю…",
  adminOnly: "Архив логов доступен владельцу и администратору.",
  keep: "Хранить логи в базе",
  keepForever: "Всегда (по умолчанию)",
  keepDays: (n: number) => `${n} ${plural(n, "день", "дня", "дней")}`,
  keepHint: "Старше выбранного срока записи уходят в архив при ближайшем ночном запуске.",
  warn: "После архивации старые диалоги и запуски пропадут из «Аналитики» и из журналов, но останутся в файлах архива. Расходы и счётчики тарифа не меняются.",
  expire: "Удалять архивные файлы через",
  expireNever: "Никогда (по умолчанию)",
  expireHint: "Удалённый файл вернуть нельзя.",
  save: "Сохранить",
  saved: "Сохранено.",
  lastRun: "Последний запуск",
  neverRun: "Ещё не запускался. Архивация идёт раз в сутки.",
  runOk: "Успешно",
  runError: "Ошибка",
  runSummary: (a: number, r: number) => `${a} ${plural(a, "файл", "файла", "файлов")}, ${r} ${plural(r, "запись", "записи", "записей")}`,
  filesTitle: "Архивные файлы",
  noFiles: "Файлов пока нет.",
  day: "День",
  records: "Записи",
  size: "Размер",
  checksum: "SHA-256",
  recordsLine: (m: number, r: number, n: number) => `${m} сообщ., ${r} запуск., ${n} шагов`,
  download: "Скачать",
  downloading: "Скачиваю…",
  del: "Удалить",
  delOwnerOnly: "Удалять архивы может только владелец.",
  delConfirm: (day: string) => `Удалить архив за ${day}? Файл будет стёрт, вернуть его нельзя.`,
  part: (n: number) => `часть ${n}`,
  pending: "записывается",
  format: "JSON Lines в gzip: по строке на запись, поле kind говорит, что это (message, conversation, flow_run, node_run).",
  refresh: "Обновить",
};

const en: typeof ru = {
  title: "Log archive",
  lead: "Conversations, answers, flow runs and their steps pile up. Choose how many days they stay in the database: older ones are packed once a day into a file (one per day) and removed from the database. You can download the files.",
  loading: "Loading…",
  adminOnly: "The log archive is for owners and admins.",
  keep: "Keep logs in the database",
  keepForever: "Forever (default)",
  keepDays: (n: number) => `${n} days`,
  keepHint: "Records older than this move to the archive at the next nightly run.",
  warn: "After archiving, old conversations and runs disappear from Analytics and the logs, but stay in the archive files. Spend and plan counters do not change.",
  expire: "Delete archive files after",
  expireNever: "Never (default)",
  expireHint: "A deleted file cannot be brought back.",
  save: "Save",
  saved: "Saved.",
  lastRun: "Last run",
  neverRun: "It has not run yet. Archiving runs once a day.",
  runOk: "Succeeded",
  runError: "Failed",
  runSummary: (a: number, r: number) => `${a} ${a === 1 ? "file" : "files"}, ${r} ${r === 1 ? "record" : "records"}`,
  filesTitle: "Archive files",
  noFiles: "No files yet.",
  day: "Day",
  records: "Records",
  size: "Size",
  checksum: "SHA-256",
  recordsLine: (m: number, r: number, n: number) => `${m} messages, ${r} runs, ${n} steps`,
  download: "Download",
  downloading: "Downloading…",
  del: "Delete",
  delOwnerOnly: "Only the owner can delete archives.",
  delConfirm: (day: string) => `Delete the archive for ${day}? The file will be erased and cannot be brought back.`,
  part: (n: number) => `part ${n}`,
  pending: "being written",
  format: "Gzip-compressed JSON Lines: one record per line, the kind field says what it is (message, conversation, flow_run, node_run).",
  refresh: "Refresh",
};

export function archiveYears(n: number, lang: string): string {
  const years = Math.round(n / 365);
  if (lang === "ru") return `${n} ${plural(n, "день", "дня", "дней")} (${years} ${plural(years, "год", "года", "лет")})`;
  return `${n} days (${years} ${years === 1 ? "year" : "years"})`;
}

export type ArchiveText = typeof ru;

export function useArchiveText(): ArchiveText {
  return useI18n().lang === "ru" ? ru : en;
}
