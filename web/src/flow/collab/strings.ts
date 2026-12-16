import { useI18n } from "../../i18n";

const ru = {
  here: "Сейчас в процессе",
  you: "вы",
  viewing: "смотрит",
  saver: "сохраняет",
  offline: "Нет связи с совместным редактированием. Ваши правки сохраняются, но других вы пока не видите.",
  roomFull: "В этом процессе уже много людей. Вы видите сохранённую версию и не получите чужие правки, пока кто-то не выйдет.",
  merged: "Процесс изменили снаружи, правки объединены.",
  tooLarge: "Правка слишком большая для совместного редактирования.",
  more: (n: number) => `ещё ${n}`,
};

const en: typeof ru = {
  here: "Here now",
  you: "you",
  viewing: "viewing",
  saver: "saves",
  offline: "Live editing is disconnected. Your edits are still saved, but you cannot see others for now.",
  roomFull: "Too many people have this flow open. You see the saved version and will not get others' edits until someone leaves.",
  merged: "The flow was changed from outside; the changes were merged.",
  tooLarge: "That edit is too large for live editing.",
  more: (n: number) => `${n} more`,
};

export type CollabText = typeof ru;
export const useCollabText = (): CollabText => (useI18n().lang === "ru" ? ru : en);
