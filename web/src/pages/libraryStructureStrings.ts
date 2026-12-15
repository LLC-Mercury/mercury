import { useI18n } from "../i18n";

const ru = {
  structure: "Как устроена база",
  modes: {
    plain: "Обычный",
    parent_child: "Родитель и потомок",
    qa: "Вопрос-ответ",
  },
  modeHint: {
    plain: "Документ режется на фрагменты; найденный фрагмент целиком уходит модели.",
    parent_child:
      "Ищем по маленьким фрагментам, а модели отдаём весь раздел, из которого фрагмент взят: точный поиск и полный контекст.",
    qa: "Модель пишет к каждому фрагменту вопросы с ответами; ищем по вопросам, модели отдаём пару «вопрос — ответ».",
  },
  modeChanged: "Новый режим заново обработает все документы базы.",
  modeConfirm: "Режим базы меняется: все документы будут обработаны заново. Продолжить?",
  childHint: "Размер и перекрытие ниже — для маленьких фрагментов-потомков, по которым идёт поиск.",
  parentBy: "Родитель — это",
  parentByOptions: { paragraph: "Раздел", whole: "Весь документ" },
  parentByHint: {
    paragraph: "Разделы режутся по пустым строкам и заголовкам и склеиваются до предела ниже.",
    whole: "Весь документ — один родитель; длинный режется по пределу ниже.",
  },
  parentMax: "Предел родителя, токенов",
  parentSeparator: "Разделитель родителей",
  parentSeparatorHint: "Необязательно. Например ### — каждый такой знак начинает нового родителя.",
  qaModel: "Модель, которая пишет вопросы",
  qaLanguage: "Язык вопросов",
  qaLanguages: { auto: "Как в документе", ru: "Русский", en: "Английский" },
  qaPerChunk: "Вопросов на фрагмент",
  qaCost:
    "Модель вызывается для каждого фрагмента при индексации: это стоит денег и времени. Готовые вопросы кэшируются, повторная индексация тех же фрагментов бесплатна.",
  qaPreview: "Предпросмотр показывает фрагменты, к которым модель напишет вопросы. Сами вопросы появятся после индексации.",
  children: (n: number) => `${n} ${plural(n, "потомок", "потомка", "потомков")}`,
  showChildren: (n: number) => `Показать ${n} ${plural(n, "потомка", "потомка", "потомков")}`,
  hideChildren: "Скрыть потомков",
  parentEditHint: "Это текст, который получает модель. Векторы считать не нужно: правка бесплатна и сразу работает в поиске.",
  generating: "Пишем вопросы",
  generatingProgress: (done: number, total: number) => `Пишем вопросы, ${done} из ${total}`,
  match: "Совпало",
  importQA: "Импорт вопросов и ответов (CSV)",
  importHint: "Файл с колонками question и answer (или «вопрос» и «ответ»), разделитель — запятая или точка с запятой, до 5000 строк.",
  importing: "Импортируем…",
  importErrors: {
    empty: "файл пуст",
    bad_header: "первая строка должна быть заголовком question,answer",
    empty_cell: "пустой вопрос или ответ",
    too_many_rows: "больше 5000 строк",
    no_rows: "в файле нет строк с вопросами",
    bad_csv: "файл не читается как CSV",
    not_utf8: "сохраните файл в кодировке UTF-8",
    too_long: "слишком длинный вопрос или ответ",
    too_large: "файл слишком большой",
  } as Record<string, string>,
  importRow: (n: number) => `строка ${n}`,
  importFailed: "Не удалось импортировать",
};

type LibraryStructureText = typeof ru;

const en: LibraryStructureText = {
  structure: "How the base works",
  modes: {
    plain: "Plain",
    parent_child: "Parent and child",
    qa: "Question-answer",
  },
  modeHint: {
    plain: "Documents are cut into passages; a passage found goes to the model as is.",
    parent_child:
      "Small passages are searched, and the model gets the whole section each came from: precise search, full context.",
    qa: "A model writes questions with answers for each passage; questions are searched, the model gets the question-answer pair.",
  },
  modeChanged: "A new mode reprocesses every document of the base.",
  modeConfirm: "The base's mode changes: every document will be processed again. Continue?",
  childHint: "Size and overlap below are for the small child passages that search looks at.",
  parentBy: "A parent is",
  parentByOptions: { paragraph: "A section", whole: "The whole document" },
  parentByHint: {
    paragraph: "Sections are cut at blank lines and headings and joined up to the limit below.",
    whole: "The whole document is one parent; a long one is cut at the limit below.",
  },
  parentMax: "Parent limit, tokens",
  parentSeparator: "Parent separator",
  parentSeparatorHint: "Optional. For example ###: each one starts a new parent.",
  qaModel: "Model that writes the questions",
  qaLanguage: "Question language",
  qaLanguages: { auto: "As in the document", ru: "Russian", en: "English" },
  qaPerChunk: "Questions per passage",
  qaCost:
    "The model is called for every passage while indexing: that costs money and time. Questions are cached, so reindexing the same passages is free.",
  qaPreview: "The preview shows the passages the model will write questions for. The questions appear after indexing.",
  children: (n: number) => `${n} ${n === 1 ? "child" : "children"}`,
  showChildren: (n: number) => `Show ${n} ${n === 1 ? "child" : "children"}`,
  hideChildren: "Hide children",
  parentEditHint: "This is the text the model gets. No vectors to compute: the edit is free and works in search at once.",
  generating: "Writing questions",
  generatingProgress: (done: number, total: number) => `Writing questions, ${done} of ${total}`,
  match: "Matched",
  importQA: "Import questions and answers (CSV)",
  importHint: "A file with question and answer columns, comma or semicolon separated, up to 5000 rows.",
  importing: "Importing…",
  importErrors: {
    empty: "the file is empty",
    bad_header: "the first row must be the header question,answer",
    empty_cell: "a question or an answer is empty",
    too_many_rows: "more than 5000 rows",
    no_rows: "the file has no question rows",
    bad_csv: "the file is not a readable CSV",
    not_utf8: "save the file as UTF-8",
    too_long: "a question or an answer is too long",
    too_large: "the file is too large",
  },
  importRow: (n: number) => `row ${n}`,
  importFailed: "Import failed",
};

function plural(n: number, one: string, few: string, many: string): string {
  const d = n % 10;
  const h = n % 100;
  if (d === 1 && h !== 11) return one;
  if (d >= 2 && d <= 4 && (h < 12 || h > 14)) return few;
  return many;
}

export function useLibraryStructureText(): LibraryStructureText {
  return useI18n().lang === "ru" ? ru : en;
}

export type { LibraryStructureText };
