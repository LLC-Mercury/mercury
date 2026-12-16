import { useI18n } from "../i18n";

const ru = {
  // The account page, reached from the user name in the header.
  account: "Аккаунт",
  back: "Назад",
  passwordTitle: "Пароль",
  passwordLead: "После смены пароля все остальные устройства выйдут из аккаунта. Это устройство останется.",
  passwordFirstLead: "Вы входите через единый вход и пароля пока нет. Задайте его, чтобы входить и по почте.",
  passwordOff: "Вход по паролю на этом сервере отключён, поэтому задать пароль нельзя.",
  current: "Текущий пароль",
  next: "Новый пароль",
  repeat: "Повторите новый пароль",
  nextHint: "Не короче 8 символов.",
  mismatch: "Пароли не совпадают.",
  change: "Сменить пароль",
  setFirst: "Задать пароль",
  changed: "Пароль изменён. Остальные сессии завершены.",
  setDone: "Пароль задан.",
  sessionsTitle: "Сессии",
  sessionsLead: "Устройства и браузеры, где вы вошли. Незнакомое устройство можно завершить.",
  thisDevice: "Это устройство",
  started: "Вход",
  lastUsed: "Активность",
  endSession: "Завершить",
  endOthers: "Завершить все остальные",
  noOthers: "Других сессий нет.",
  endedOthers: (n: number) => (n === 0 ? "Других сессий не было." : `Завершено сессий: ${n}.`),
  unknownDevice: "Неизвестное устройство",
  loading: "Загрузка…",
  // Orbit settings tab.
  settingsTab: "Настройки",
  renameTitle: "Название",
  renameLead: "Название видят все участники. Оно открывается у них сразу, без перезагрузки.",
  save: "Сохранить",
  saved: "Сохранено.",
  dangerTitle: "Опасная зона",
  deleteTitle: "Удалить Orbit",
  deleteLead: "Вместе с Orbit исчезнут ассистенты, потоки, базы знаний с файлами, ключи провайдеров, участники и журнал. Вернуть их нельзя.",
  deleteConfirm: (name: string) => `Чтобы подтвердить, введите название: ${name}`,
  deleteButton: "Удалить Orbit навсегда",
  deleteOwnerOnly: "Удалить Orbit может только владелец.",
  noOrbits: "У вас пока нет ни одного Orbit. Создайте новый или примите приглашение.",
  // Ownership transfer, in Members.
  transfer: "Передать владение",
  transferAsk: (name: string) => `Передать владение участнику ${name}? Он станет владельцем, а вы администратором. Вернуть владение сможет только он.`,
  transferDo: "Передать",
  transferDone: "Владение передано.",
  cancel: "Отмена",
};

const en: typeof ru = {
  account: "Account",
  back: "Back",
  passwordTitle: "Password",
  passwordLead: "After you change the password, every other device is signed out. This one stays signed in.",
  passwordFirstLead: "You sign in through single sign-on and have no password yet. Set one to sign in by email too.",
  passwordOff: "Password sign-in is turned off on this server, so a password cannot be set.",
  current: "Current password",
  next: "New password",
  repeat: "Repeat the new password",
  nextHint: "At least 8 characters.",
  mismatch: "The passwords do not match.",
  change: "Change password",
  setFirst: "Set password",
  changed: "Password changed. The other sessions are signed out.",
  setDone: "Password set.",
  sessionsTitle: "Sessions",
  sessionsLead: "The devices and browsers where you are signed in. End any you do not recognise.",
  thisDevice: "This device",
  started: "Signed in",
  lastUsed: "Last active",
  endSession: "Sign out",
  endOthers: "Sign out all others",
  noOthers: "There are no other sessions.",
  endedOthers: (n: number) => (n === 0 ? "There were no other sessions." : `Sessions ended: ${n}.`),
  unknownDevice: "Unknown device",
  loading: "Loading…",
  settingsTab: "Settings",
  renameTitle: "Name",
  renameLead: "Every member sees the name. It updates for them at once, without a reload.",
  save: "Save",
  saved: "Saved.",
  dangerTitle: "Danger zone",
  deleteTitle: "Delete this orbit",
  deleteLead: "The assistants, flows, knowledge bases with their files, provider keys, members and the log all go with it. This cannot be undone.",
  deleteConfirm: (name: string) => `To confirm, type the name: ${name}`,
  deleteButton: "Delete the orbit for good",
  deleteOwnerOnly: "Only the owner can delete the orbit.",
  noOrbits: "You have no orbits yet. Create one, or accept an invitation.",
  transfer: "Transfer ownership",
  transferAsk: (name: string) => `Make ${name} the owner? They become the owner and you become an admin. Only they can give ownership back.`,
  transferDo: "Transfer",
  transferDone: "Ownership transferred.",
  cancel: "Cancel",
};

export type AccountText = typeof ru;

export function useAccountText(): AccountText {
  return useI18n().lang === "ru" ? ru : en;
}

/** A short name for a device from its user agent: "Chrome, Windows". */
export function deviceName(ua: string | undefined, unknown: string): string {
  if (!ua) return unknown;
  const browser =
    /Edg\//.test(ua) ? "Edge" :
    /OPR\/|Opera/.test(ua) ? "Opera" :
    /Firefox\//.test(ua) ? "Firefox" :
    /Chrome\//.test(ua) ? "Chrome" :
    /Safari\//.test(ua) ? "Safari" : "";
  const os =
    /Windows/.test(ua) ? "Windows" :
    /Android/.test(ua) ? "Android" :
    /iPhone|iPad|iOS/.test(ua) ? "iOS" :
    /Mac OS X|Macintosh/.test(ua) ? "macOS" :
    /Linux/.test(ua) ? "Linux" : "";
  return [browser, os].filter(Boolean).join(", ") || ua.slice(0, 40);
}
