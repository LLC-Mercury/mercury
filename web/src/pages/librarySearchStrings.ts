import { useI18n } from "../i18n";
import type { FilterOp, RerankMode } from "../api";

// Strings for reranking, document metadata and search filters.

const ru = {
  rerank: "Реранкинг",
  rerankHint:
    "После обычного поиска модель перечитывает лучшие фрагменты вместе с вопросом и ставит самые подходящие наверх. Ответы точнее, но каждый поиск стоит немного денег и занимает на полсекунды-секунду дольше.",
  rerankModes: { off: "Выкл", model: "Модель-реранкер", llm: "Языковая модель" } as Record<RerankMode, string>,
  rerankModelHint:
    "Специальная модель: быстро и дёшево. Подойдут Jina, Cohere, Voyage или свой сервер vLLM/Infinity, подключённые как OpenAI-совместимый провайдер.",
  rerankLlmHint: "Любая подключённая чат-модель оценивает каждый фрагмент. Работает с любым ключом, но медленнее и дороже.",
  rerankProvider: "Провайдер",
  rerankChooseProvider: "Выберите провайдера",
  rerankNoProviders:
    "Нет провайдера с реранкером. Подключите Jina, Cohere или Voyage как OpenAI-совместимого провайдера с их адресом API.",
  rerankModel: "Модель",
  rerankModelPlaceholder: "например, jina-reranker-v2-base-multilingual",
  rerankCandidates: (n: number) => `Сколько фрагментов перепроверять: ${n}`,
  rerankCandidatesHint: "Больше — надёжнее, но дольше и дороже.",
  rerankMinScore: (v: string) => `Мин. оценка реранкера: ${v}`,
  rerankMinScoreHint: "Фрагменты с оценкой ниже не попадут в ответ. 0 — оставлять все.",
  rerankOn: "С реранкингом",
  rerankScore: "реранк",
  firstPass: "первый проход",
  wasPlace: (n: number) => `было ${n}-м`,
  samePlace: "место не изменилось",
  rerankFailed: "Реранкинг не сработал, показан порядок обычного поиска",
  rerankErrors: {
    spend_limit: "исчерпан месячный лимит расходов",
    timeout: "модель не ответила за 15 секунд",
    provider_no_rerank: "у этого провайдера нет реранкера",
    bad_response: "модель ответила не в том формате",
    provider_key_invalid: "ключ провайдера не подходит",
    provider_missing: "провайдер удалён",
    local_only: "в Orbit разрешены только локальные модели",
    provider_rate_limited: "провайдер просит подождать",
    provider_no_funds: "на счёте провайдера нет денег",
  } as Record<string, string>,

  metadata: "Метаданные",
  metadataEdit: "Метаданные",
  metadataHint:
    "Пары «ключ — значение», по которым можно отбирать документы при поиске: отдел, год, язык. Ключ — латиница в нижнем регистре, цифры и _.",
  metadataKey: "Ключ",
  metadataValue: "Значение",
  metadataAdd: "Добавить",
  metadataSave: "Сохранить",
  metadataSaved: "Сохранено",
  metadataEmpty: "Метаданных нет.",
  metadataFromSource: "задано источником",
  metadataBadKey: "Ключ: латиница в нижнем регистре, цифры и _, начинается с буквы",
  metadataDupKey: "Такой ключ уже есть",
  metadataReserved: "Этот ключ задаёт источник документа",
  metadataBuiltin: "Это встроенный ключ",
  types: { text: "текст", number: "число", boolean: "да/нет" },
  remove: "Убрать",

  filter: "Фильтр по метаданным",
  filterHint: "Искать только в документах, чьи метаданные подходят под условия.",
  filterAdd: "Добавить условие",
  filterAll: "Все условия",
  filterAny: "Любое из условий",
  filterKey: "Ключ",
  filterOp: "Сравнение",
  filterValue: "Значение",
  filterListHint: "через запятую",
  filterNoKeys: "У документов пока нет метаданных: доступны только встроенные ключи.",
  ops: {
    eq: "равно",
    ne: "не равно",
    in: "одно из",
    not_in: "ни одно из",
    contains: "содержит",
    gt: "больше",
    gte: "не меньше",
    lt: "меньше",
    lte: "не больше",
    exists: "задано",
    not_exists: "не задано",
  } as Record<FilterOp, string>,
  builtinKeys: {
    document_name: "имя файла",
    uploaded_at: "загружен (unix-время)",
    document_id: "id документа",
  } as Record<string, string>,
};

type LibrarySearchText = typeof ru;

const en: LibrarySearchText = {
  rerank: "Reranking",
  rerankHint:
    "After the usual search, a model rereads the best passages together with the question and puts the most fitting ones on top. Answers get more accurate, but each search costs a little and takes half a second to a second longer.",
  rerankModes: { off: "Off", model: "Rerank model", llm: "Language model" },
  rerankModelHint:
    "A dedicated model: fast and cheap. Jina, Cohere, Voyage or your own vLLM/Infinity server, connected as an OpenAI-compatible provider.",
  rerankLlmHint: "Any connected chat model rates each passage. Works with any key, but slower and more expensive.",
  rerankProvider: "Provider",
  rerankChooseProvider: "Choose a provider",
  rerankNoProviders:
    "No provider with a reranker. Connect Jina, Cohere or Voyage as an OpenAI-compatible provider with their API address.",
  rerankModel: "Model",
  rerankModelPlaceholder: "for example, jina-reranker-v2-base-multilingual",
  rerankCandidates: (n) => `Passages to recheck: ${n}`,
  rerankCandidatesHint: "More is more reliable, but slower and more expensive.",
  rerankMinScore: (v) => `Min. rerank score: ${v}`,
  rerankMinScoreHint: "Passages scored lower are left out. 0 keeps them all.",
  rerankOn: "With reranking",
  rerankScore: "rerank",
  firstPass: "first pass",
  wasPlace: (n) => `was #${n}`,
  samePlace: "same place",
  rerankFailed: "Reranking failed, showing the usual search order",
  rerankErrors: {
    spend_limit: "the monthly spend limit is reached",
    timeout: "the model did not answer within 15 seconds",
    provider_no_rerank: "this provider has no reranker",
    bad_response: "the model answered in the wrong format",
    provider_key_invalid: "the provider key is not accepted",
    provider_missing: "the provider was removed",
    local_only: "the orbit allows local models only",
    provider_rate_limited: "the provider asks to wait",
    provider_no_funds: "the provider account is out of funds",
  },

  metadata: "Metadata",
  metadataEdit: "Metadata",
  metadataHint:
    "Key–value pairs that search can filter documents by: department, year, language. Keys use lowercase latin letters, digits and _.",
  metadataKey: "Key",
  metadataValue: "Value",
  metadataAdd: "Add",
  metadataSave: "Save",
  metadataSaved: "Saved",
  metadataEmpty: "No metadata.",
  metadataFromSource: "set by the source",
  metadataBadKey: "Key: lowercase latin letters, digits and _, starting with a letter",
  metadataDupKey: "This key is already there",
  metadataReserved: "This key is set by the document's source",
  metadataBuiltin: "This is a built-in key",
  types: { text: "text", number: "number", boolean: "yes/no" },
  remove: "Remove",

  filter: "Metadata filter",
  filterHint: "Search only documents whose metadata matches the conditions.",
  filterAdd: "Add a condition",
  filterAll: "All conditions",
  filterAny: "Any condition",
  filterKey: "Key",
  filterOp: "Comparison",
  filterValue: "Value",
  filterListHint: "comma-separated",
  filterNoKeys: "Documents have no metadata yet: only built-in keys are available.",
  ops: {
    eq: "equals",
    ne: "not equal",
    in: "one of",
    not_in: "none of",
    contains: "contains",
    gt: "greater than",
    gte: "at least",
    lt: "less than",
    lte: "at most",
    exists: "is set",
    not_exists: "is not set",
  },
  builtinKeys: {
    document_name: "file name",
    uploaded_at: "uploaded (unix time)",
    document_id: "document id",
  },
};

export function useLibrarySearchText(): LibrarySearchText {
  return useI18n().lang === "ru" ? ru : en;
}

export type { LibrarySearchText };
