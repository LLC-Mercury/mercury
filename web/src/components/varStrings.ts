import { useI18n } from "../i18n";

const ru = {
  required: "Заполните это поле",
  option: "Выберите один из вариантов",
  number: "Нужно число",
  tooLong: "Слишком длинный текст",
  formTitle: "Перед началом",
  formHint: "Поля, которые ассистент подставит в инструкцию. Звёздочкой отмечены обязательные.",
  // editor
  title: "Поля формы",
  hint: "Каждая {{переменная}} из инструкции становится полем перед первым сообщением. Здесь можно сделать поле обязательным, задать подпись, тип, значение по умолчанию и варианты.",
  label: "Подпись",
  type: "Тип",
  types: { text: "Строка", paragraph: "Абзац", select: "Выбор", number: "Число" } as Record<string, string>,
  isRequired: "Обязательное",
  def: "По умолчанию",
  options: "Варианты, по одному в строке",
  none: "В инструкции нет переменных {{имя}}.",
};
const en: typeof ru = {
  required: "Fill in this field",
  option: "Choose one of the options",
  number: "A number is needed",
  tooLong: "The text is too long",
  formTitle: "Before you start",
  formHint: "Fields the assistant puts into its instructions. Required ones are marked with a star.",
  title: "Form fields",
  hint: "Every {{variable}} in the instructions becomes a field before the first message. Mark a field as required, and set its label, type, default and options here.",
  label: "Label",
  type: "Type",
  types: { text: "Text", paragraph: "Paragraph", select: "Choice", number: "Number" },
  isRequired: "Required",
  def: "Default",
  options: "Options, one per line",
  none: "The instructions have no {{name}} variables.",
};

export type VarText = typeof ru;

export function useVarText(): VarText {
  return useI18n().lang === "ru" ? ru : en;
}
