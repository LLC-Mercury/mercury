import { useI18n } from "../i18n";

const ru = {
  // Filters.
  tagFilter: "Теги",
  tagFilterN: (n: number) => `Теги: ${n}`,
  tagFilterHint: "Показать приложения хотя бы с одним из выбранных тегов",
  tagsClear: "Сбросить выбор",
  tagsNone: "Тегов пока нет. Добавьте тег приложению через меню «⋯».",
  manageTags: "Управление тегами",
  authorLabel: "Автор",
  authorAll: "Все авторы",
  authorMe: "Только мои",
  authorMembers: "Участники",
  resetFilters: "Сбросить фильтры",
  // The row menu.
  rowMenu: (name: string) => `Действия: ${name}`,
  editTags: "Теги…",
  duplicate: "Дублировать",
  // The tag editor of one app.
  editTitle: (name: string) => `Теги приложения «${name}»`,
  search: "Найти или создать тег",
  create: (name: string) => `Создать «${name}»`,
  appLimit: "У приложения не больше 10 тегов.",
  orbitFull: "В Orbit уже 100 тегов: новые создать нельзя.",
  noTagsOnApp: "Тегов нет.",
  remove: (name: string) => `Убрать тег «${name}»`,
  save: "Сохранить",
  cancel: "Отмена",
  close: "Закрыть",
  // Managing tags.
  manageLead: "Переименуйте тег, смените цвет или удалите его. Удалённый тег пропадает у всех приложений.",
  manageEmpty: "Тегов пока нет.",
  nameLabel: "Название тега",
  colorLabel: "Цвет",
  noColor: "Без цвета",
  colors: { gray: "Серый", red: "Красный", orange: "Оранжевый", yellow: "Жёлтый", green: "Зелёный", teal: "Бирюзовый", blue: "Синий", purple: "Фиолетовый", pink: "Розовый" } as Record<string, string>,
  usedBy: (n: number) => (n === 0 ? "не используется" : `приложений: ${n}`),
  delete: "Удалить",
  confirmDelete: (name: string, n: number) => `Удалить тег «${name}»?${n > 0 ? ` Он пропадёт у приложений: ${n}.` : ""}`,
  // Errors that only tags have.
  nameTaken: "Тег с таким названием уже есть.",
  tooMany: "В Orbit уже 100 тегов.",
  unknown: "Не получилось. Попробуйте ещё раз.",
};

const en: typeof ru = {
  tagFilter: "Tags",
  tagFilterN: (n) => `Tags: ${n}`,
  tagFilterHint: "Show apps that have at least one of the chosen tags",
  tagsClear: "Clear selection",
  tagsNone: "No tags yet. Add one to an app from its “⋯” menu.",
  manageTags: "Manage tags",
  authorLabel: "Author",
  authorAll: "Everyone",
  authorMe: "Only mine",
  authorMembers: "Members",
  resetFilters: "Reset filters",
  rowMenu: (name) => `Actions: ${name}`,
  editTags: "Tags…",
  duplicate: "Duplicate",
  editTitle: (name) => `Tags of “${name}”`,
  search: "Find or create a tag",
  create: (name) => `Create “${name}”`,
  appLimit: "An app has at most 10 tags.",
  orbitFull: "The orbit already has 100 tags: no new ones can be made.",
  noTagsOnApp: "No tags.",
  remove: (name) => `Remove tag “${name}”`,
  save: "Save",
  cancel: "Cancel",
  close: "Close",
  manageLead: "Rename a tag, change its colour or delete it. A deleted tag disappears from every app.",
  manageEmpty: "No tags yet.",
  nameLabel: "Tag name",
  colorLabel: "Colour",
  noColor: "No colour",
  colors: { gray: "Gray", red: "Red", orange: "Orange", yellow: "Yellow", green: "Green", teal: "Teal", blue: "Blue", purple: "Purple", pink: "Pink" },
  usedBy: (n) => (n === 0 ? "not used" : `apps: ${n}`),
  delete: "Delete",
  confirmDelete: (name, n) => `Delete the tag “${name}”?${n > 0 ? ` It will be removed from ${n} app${n === 1 ? "" : "s"}.` : ""}`,
  nameTaken: "A tag with this name already exists.",
  tooMany: "The orbit already has 100 tags.",
  unknown: "Something went wrong. Try again.",
};

export type TagText = typeof ru;

export function useTagText(): TagText {
  return useI18n().lang === "ru" ? ru : en;
}
