import { useI18n } from "../i18n";

const two = (n: number) => String(n).padStart(2, "0");
const clock = (h: number, m: number) => `${two(h)}:${two(m)}`;

const ru = {
  button: "Запуски",
  title: "Запуски без вас",
  hint: "Процесс может запускаться сам: по расписанию или когда другая программа вызывает вебхук. Запускается опубликованная версия, прогоны видны в истории.",
  chatFlow: "Чат-процессу нужен собеседник, поэтому по расписанию и вебхуком он не запускается. Для автоматизаций создайте обычный процесс.",
  needsPublish: "Сначала опубликуйте процесс: по расписанию и вебхуку запускается опубликованная версия.",
  empty: "Запусков пока нет.",
  kinds: { schedule: "Запуск по расписанию", webhook: "Вебхук" } as Record<string, string>,
  kindShort: { schedule: "Расписание", webhook: "Вебхук" } as Record<string, string>,
  next: "Следующий",
  last: "Последний",
  never: "ещё не запускался",
  status: {
    running: "идёт",
    succeeded: "успешно",
    failed: "ошибка",
    stopped: "остановлен",
    skipped: "пропущен",
    interrupted: "прерван",
  } as Record<string, string>,
  enabled: "Включён",
  remove: "Удалить",
  removeConfirm: "Удалить этот запуск? Если это вебхук, его адрес сразу перестанет работать.",
  rotate: "Новый адрес",
  rotateConfirm: "Выдать новый адрес и секрет? Старые перестанут работать сразу.",
  signed: "с подписью",
  unsigned: "без подписи",
  add: "Добавить запуск",
  cancel: "Отмена",
  create: "Создать",
  creating: "Создаём…",
  name: "Название",
  namePlaceholder: "Например, «Утренняя сводка»",
  when: "Когда",
  presets: { hourly: "Каждый час", daily: "Каждый день", weekly: "Раз в неделю", custom: "Свой cron" } as Record<string, string>,
  time: "Время",
  weekday: "День недели",
  weekdays: ["Воскресенье", "Понедельник", "Вторник", "Среда", "Четверг", "Пятница", "Суббота"],
  cron: "Выражение cron",
  cronHint: "Пять полей: минута, час, день месяца, месяц, день недели. Например, 0 9 * * 1-5 — по будням в 9:00. Не чаще раза в минуту.",
  timezone: "Часовой пояс",
  inputs: "Входные данные",
  inputsScheduleHint: "С этими значениями процесс будет запускаться каждый раз.",
  inputsWebhookHint: "Значения по умолчанию. Поля из тела запроса с теми же именами их заменяют.",
  noInputs: "У шага «Начало» нет полей.",
  sign: "Проверять подпись запросов",
  signHint: "Отправитель подписывает время и тело запроса секретом. Вызовы без верной подписи, старше 5 минут или повторные отклоняются.",
  revealTitle: "Адрес вебхука",
  revealNote: "Сохраните адрес и секрет сейчас: больше мы их не покажем. Если потеряете — выдайте новый адрес.",
  url: "Адрес",
  secret: "Секрет",
  example: "Пример вызова",
  exampleHint: "Тело — JSON-объект до 256 КБ. Поля с именами полей «Начала» становятся входными данными, остальные пропускаются. Ответ 202 с run_id приходит сразу.",
  copy: "Скопировать",
  copied: "Скопировано",
  done: "Готово",
  // Schedules in words
  hourly: "Каждый час",
  hourlyAt: (m: number) => (m === 0 ? "Каждый час" : `Каждый час в :${two(m)}`),
  daily: (h: number, m: number) => `Каждый день в ${clock(h, m)}`,
  weekdaysAt: (h: number, m: number) => `По будням в ${clock(h, m)}`,
  weekly: (d: number, h: number, m: number) =>
    `${["Каждое воскресенье", "Каждый понедельник", "Каждый вторник", "Каждую среду", "Каждый четверг", "Каждую пятницу", "Каждую субботу"][d % 7]} в ${clock(h, m)}`,
  monthly: (day: number, h: number, m: number) => `${day}-го числа каждого месяца в ${clock(h, m)}`,
  every: (v: string) => `Раз в ${v.replace(/h/g, " ч ").replace(/m(?!s)/g, " мин ").replace(/s/g, " с").trim()}`,
  errors: {
    trigger_chat_flow: "Чат-процесс нельзя запускать по расписанию или вебхуком.",
    too_many_triggers: "У процесса уже 20 запусков — это предел. Удалите ненужный.",
    flow_not_published: "Сначала опубликуйте процесс.",
  } as Record<string, string>,
  fields: { cron: "Расписание", timezone: "Часовой пояс", name: "Название", inputs: "Входные данные" } as Record<string, string>,
  reasons: {
    required: "заполните",
    invalid: "не получилось разобрать",
    too_often: "не чаще раза в минуту",
    never: "такое время никогда не наступает",
    unknown: "такого поля нет в шаге «Начало»",
    not_a_number: "нужно число",
    not_an_option: "такого варианта нет",
    not_json: "нужен JSON",
    too_long: "слишком длинно",
  } as Record<string, string>,
  fieldError: (field: string, reason: string) => `Проверьте «${field}»: ${reason}.`,
};

export type TriggerText = typeof ru;

const en: TriggerText = {
  button: "Triggers",
  title: "Runs without you",
  hint: "A flow can start on its own: on a schedule, or when another program calls a webhook. The published version runs, and runs show in the history.",
  chatFlow: "A chat flow needs someone to talk to, so schedules and webhooks cannot start it. Make a regular flow for automations.",
  needsPublish: "Publish the flow first: schedules and webhooks run the published version.",
  empty: "No triggers yet.",
  kinds: { schedule: "Scheduled run", webhook: "Webhook" },
  kindShort: { schedule: "Schedule", webhook: "Webhook" },
  next: "Next",
  last: "Last",
  never: "has not run yet",
  status: {
    running: "running",
    succeeded: "succeeded",
    failed: "failed",
    stopped: "stopped",
    skipped: "skipped",
    interrupted: "interrupted",
  },
  enabled: "On",
  remove: "Delete",
  removeConfirm: "Delete this trigger? If it is a webhook, its address stops working at once.",
  rotate: "New address",
  rotateConfirm: "Issue a new address and secret? The old ones stop working at once.",
  signed: "signed",
  unsigned: "unsigned",
  add: "Add a trigger",
  cancel: "Cancel",
  create: "Create",
  creating: "Creating…",
  name: "Name",
  namePlaceholder: "For example, “Morning digest”",
  when: "When",
  presets: { hourly: "Every hour", daily: "Every day", weekly: "Once a week", custom: "Custom cron" },
  time: "Time",
  weekday: "Day of the week",
  weekdays: ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"],
  cron: "Cron expression",
  cronHint: "Five fields: minute, hour, day of month, month, day of week. For example, 0 9 * * 1-5 is weekdays at 9:00. At most once a minute.",
  timezone: "Time zone",
  inputs: "Inputs",
  inputsScheduleHint: "Every run gets these values.",
  inputsWebhookHint: "Defaults. Fields of the request body with the same names replace them.",
  noInputs: "The Start step has no fields.",
  sign: "Check request signatures",
  signHint: "The sender signs the time and the body with the secret. Calls without a valid signature, older than 5 minutes or sent twice are refused.",
  revealTitle: "Webhook address",
  revealNote: "Save the address and the secret now: we will not show them again. If you lose them, issue a new address.",
  url: "Address",
  secret: "Secret",
  example: "Example call",
  exampleHint: "The body is a JSON object up to 256 KB. Keys named like Start fields become inputs, others are ignored. A 202 with run_id comes back at once.",
  copy: "Copy",
  copied: "Copied",
  done: "Done",
  hourly: "Every hour",
  hourlyAt: (m) => (m === 0 ? "Every hour" : `Every hour at :${two(m)}`),
  daily: (h, m) => `Every day at ${clock(h, m)}`,
  weekdaysAt: (h, m) => `Weekdays at ${clock(h, m)}`,
  weekly: (d, h, m) => `Every ${["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"][d % 7]} at ${clock(h, m)}`,
  monthly: (day, h, m) => `On day ${day} of every month at ${clock(h, m)}`,
  every: (v) => `Every ${v}`,
  errors: {
    trigger_chat_flow: "A chat flow cannot be started by a schedule or a webhook.",
    too_many_triggers: "The flow already has 20 triggers, the most it can have. Delete one you do not need.",
    flow_not_published: "Publish the flow first.",
  },
  fields: { cron: "Schedule", timezone: "Time zone", name: "Name", inputs: "Inputs" },
  reasons: {
    required: "fill it in",
    invalid: "could not read it",
    too_often: "at most once a minute",
    never: "that time never comes",
    unknown: "the Start step has no such field",
    not_a_number: "a number is needed",
    not_an_option: "no such option",
    not_json: "JSON is needed",
    too_long: "too long",
  },
  fieldError: (field, reason) => `Check “${field}”: ${reason}.`,
};

export function useTriggerText(): TriggerText {
  return useI18n().lang === "ru" ? ru : en;
}

/** describeCron puts the common schedules into words; others stay as they are. */
export function describeCron(tt: TriggerText, spec: string): string | null {
  const s = spec.trim().replace(/\s+/g, " ");
  switch (s) {
    case "@hourly":
      return tt.hourly;
    case "@daily":
    case "@midnight":
      return tt.daily(0, 0);
    case "@weekly":
      return tt.weekly(0, 0, 0);
    case "@monthly":
      return tt.monthly(1, 0, 0);
  }
  const every = /^@every (\S+)$/.exec(s);
  if (every) return tt.every(every[1]);
  const p = s.split(" ");
  if (p.length !== 5) return null;
  const [mi, ho, dom, mon, dow] = p;
  const num = (v: string, max: number) => (/^\d{1,2}$/.test(v) && Number(v) <= max ? Number(v) : null);
  const m = num(mi, 59);
  if (m === null) return null;
  if (ho === "*" && dom === "*" && mon === "*" && dow === "*") return tt.hourlyAt(m);
  const h = num(ho, 23);
  if (h === null || mon !== "*") return null;
  if (dom === "*" && dow === "*") return tt.daily(h, m);
  if (dom === "*" && dow === "1-5") return tt.weekdaysAt(h, m);
  const d = num(dow, 7);
  if (dom === "*" && d !== null) return tt.weekly(d, h, m);
  const day = num(dom, 31);
  if (day !== null && day > 0 && dow === "*") return tt.monthly(day, h, m);
  return null;
}
