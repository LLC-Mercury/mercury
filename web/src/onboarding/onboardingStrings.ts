import { useI18n } from "../i18n";
import type { TaskId } from "./checklistModel";

const ru = {
  title: "Первые шаги",
  progress: (d: number, t: number) => `${d} из ${t}`,
  collapse: "Свернуть",
  expand: "Развернуть",
  dismiss: "Скрыть",
  tasks: {
    provider: "Подключить провайдера",
    app: "Создать приложение",
    knowledge: "Добавить базу знаний",
    publish: "Опубликовать приложение или создать ключ API",
  } as Record<TaskId, string>,
  doneMark: "Готово",
  todoMark: "Не сделано",
};

const en: typeof ru = {
  title: "Get started",
  progress: (d, t) => `${d} of ${t}`,
  collapse: "Collapse",
  expand: "Expand",
  dismiss: "Dismiss",
  tasks: {
    provider: "Connect a provider",
    app: "Create an app",
    knowledge: "Add a knowledge base",
    publish: "Publish an app or create an API key",
  },
  doneMark: "Done",
  todoMark: "Not done",
};

export type OnboardingText = typeof ru;

export function useOnboardingText(): OnboardingText {
  return useI18n().lang === "ru" ? ru : en;
}
