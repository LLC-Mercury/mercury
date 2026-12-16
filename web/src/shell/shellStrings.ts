import { useI18n } from "../i18n";

const ru = {
  navLabel: "Разделы Orbit",
  groupWorkshop: "Мастерская",
  groupObserve: "Наблюдение",
  groupOrbit: "Orbit",
  providers: "Модели и ключи",
  collapse: "Свернуть панель",
  expand: "Развернуть панель",
  openMenu: "Открыть меню",
  closeMenu: "Закрыть меню",
  switchOrbit: "Сменить Orbit",
  yourOrbits: "Ваши Orbit",
  sideLabel: "Панель разделов",
  toOrbits: "Ваши Orbit",
};

const en: typeof ru = {
  navLabel: "Orbit sections",
  groupWorkshop: "Workshop",
  groupObserve: "Observe",
  groupOrbit: "Orbit",
  providers: "Models & keys",
  collapse: "Collapse sidebar",
  expand: "Expand sidebar",
  openMenu: "Open menu",
  closeMenu: "Close menu",
  switchOrbit: "Switch orbit",
  yourOrbits: "Your orbits",
  sideLabel: "Sections panel",
  toOrbits: "Your orbits",
};

export function useShellText() {
  return useI18n().lang === "ru" ? ru : en;
}
