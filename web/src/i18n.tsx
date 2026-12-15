import { createContext, useContext, useEffect, useState, type ReactNode } from "react";

export type Lang = "ru" | "en";

const dict = {
  ru: {
    tagline: "Платформа для ИИ-ассистентов, агентов и рабочих процессов. Лёгкая настолько, что запускается где угодно.",
    signIn: "Войти",
    signUp: "Создать аккаунт",
    toSignUp: "Нет аккаунта? Создать",
    toSignIn: "Уже есть аккаунт? Войти",
    email: "Почта",
    password: "Пароль",
    passwordHint: "Не короче 8 символов",
    name: "Имя",
    signingIn: "Входим…",
    creating: "Создаём…",
    signOut: "Выйти",
    orbits: "Ваши Orbit",
    orbitsLead: "Orbit — общее пространство команды: ассистенты, базы знаний и ключи провайдеров живут внутри него.",
    newOrbit: "Новый Orbit",
    orbitName: "Название Orbit",
    create: "Создать",
    cancel: "Отмена",
    members: "Участники",
    live: "Обновления в реальном времени",
    offline: "Нет связи, переподключаемся",
    created: "Создан",
    nextUp: "Здесь появятся ассистенты и флоу этого Orbit. Модели и ключи провайдеров подключим на следующем этапе.",
    invite: "Пригласить",
    inviteTitle: "Пригласить в Orbit",
    inviteRole: "Роль",
    inviteSend: "Создать ссылку",
    inviteLinkReady: "Ссылка готова. Отправьте её человеку: она действует 7 дней и сработает только для этой почты.",
    copy: "Скопировать",
    copied: "Скопировано",
    pendingInvites: "Ожидают ответа",
    revoke: "Отозвать",
    expires: "до",
    remove: "Убрать",
    leave: "Покинуть Orbit",
    changeRoleFor: "Роль участника",
    invitedTo: "приглашает вас в Orbit",
    inviteAs: "Ваша роль",
    inviteFor: "Приглашение для",
    acceptInvite: "Принять приглашение",
    accepting: "Принимаем…",
    signInToAccept: "Войдите или создайте аккаунт с этой почтой, чтобы принять приглашение.",
    goHome: "К моим Orbit",
    themeLight: "Светлая тема",
    themeDark: "Тёмная тема",
    themeSystem: "Как в системе",
    language: "English",
    role: { owner: "Владелец", admin: "Администратор", editor: "Редактор", viewer: "Наблюдатель" },
    errors: {
      invalid_credentials: "Неверная почта или пароль.",
      email_taken: "Эта почта уже зарегистрирована. Войдите в аккаунт.",
      rate_limited: "Слишком много попыток. Подождите минуту и попробуйте снова.",
      signup_disabled: "Регистрация на этом сервере выключена. Попросите приглашение у администратора.",
      busy: "Сервер занят. Повторите через пару секунд.",
      validation: "Проверьте поле",
      invite_invalid: "Приглашение недействительно: оно истекло, отозвано или уже использовано. Попросите новое.",
      invite_email_mismatch: "Это приглашение отправлено на другую почту. Войдите в аккаунт с той почтой, на которую оно пришло.",
      already_member: "Этот человек уже состоит в Orbit.",
      last_owner: "Нельзя уйти последнему владельцу. Сначала назначьте другого владельца.",
      forbidden: "У вас нет прав на это действие.",
      network: "Сервер не отвечает. Проверьте подключение.",
      unknown: "Что-то пошло не так. Повторите попытку.",
    },
    fields: { email: "почта", password: "пароль", name: "имя", orbit_name: "название Orbit", role: "роль" },
    reasons: {
      invalid: "значение некорректно",
      required: "заполните это поле",
      too_short: "слишком коротко, нужно хотя бы 8 символов",
      too_long: "слишком длинно",
    },
  },
  en: {
    tagline: "A platform for AI assistants, agents and workflows. Light enough to run anywhere.",
    signIn: "Sign in",
    signUp: "Create account",
    toSignUp: "No account? Create one",
    toSignIn: "Have an account? Sign in",
    email: "Email",
    password: "Password",
    passwordHint: "At least 8 characters",
    name: "Name",
    signingIn: "Signing in…",
    creating: "Creating…",
    signOut: "Sign out",
    orbits: "Your orbits",
    orbitsLead: "An orbit is a shared team space: assistants, knowledge libraries and provider keys live inside it.",
    newOrbit: "New orbit",
    orbitName: "Orbit name",
    create: "Create",
    cancel: "Cancel",
    members: "Members",
    live: "Live updates on",
    offline: "Connection lost, reconnecting",
    created: "Created",
    nextUp: "Assistants and flows for this orbit will appear here. Models and provider keys come in the next stage.",
    invite: "Invite",
    inviteTitle: "Invite to this orbit",
    inviteRole: "Role",
    inviteSend: "Create link",
    inviteLinkReady: "The link is ready. Send it to the person: it works for 7 days and only for this email.",
    copy: "Copy",
    copied: "Copied",
    pendingInvites: "Waiting for a reply",
    revoke: "Revoke",
    expires: "until",
    remove: "Remove",
    leave: "Leave orbit",
    changeRoleFor: "Member role",
    invitedTo: "invites you to the orbit",
    inviteAs: "Your role",
    inviteFor: "Invite for",
    acceptInvite: "Accept invite",
    accepting: "Accepting…",
    signInToAccept: "Sign in or create an account with this email to accept the invite.",
    goHome: "Go to my orbits",
    themeLight: "Light theme",
    themeDark: "Dark theme",
    themeSystem: "Match system",
    language: "Русский",
    role: { owner: "Owner", admin: "Admin", editor: "Editor", viewer: "Viewer" },
    errors: {
      invalid_credentials: "Wrong email or password.",
      email_taken: "This email is already registered. Sign in instead.",
      rate_limited: "Too many attempts. Wait a minute and try again.",
      signup_disabled: "Sign-up is turned off on this server. Ask an admin for an invite.",
      busy: "The server is busy. Retry in a few seconds.",
      validation: "Check the field",
      invite_invalid: "This invite is no longer valid: it expired, was revoked or already used. Ask for a new one.",
      invite_email_mismatch: "This invite was sent to a different email. Sign in with the address it was sent to.",
      already_member: "This person is already a member.",
      last_owner: "The last owner cannot leave. Make someone else an owner first.",
      forbidden: "You don't have permission to do this.",
      network: "The server is not responding. Check your connection.",
      unknown: "Something went wrong. Try again.",
    },
    fields: { email: "email", password: "password", name: "name", orbit_name: "orbit name", role: "role" },
    reasons: {
      invalid: "the value is not valid",
      required: "this field is required",
      too_short: "too short, use at least 8 characters",
      too_long: "too long",
    },
  },
} as const;

export type Strings = (typeof dict)["ru"];

type Ctx = { lang: Lang; t: Strings; setLang: (l: Lang) => void };
const I18n = createContext<Ctx | null>(null);

function initialLang(): Lang {
  const saved = localStorage.getItem("mercury.lang");
  if (saved === "ru" || saved === "en") return saved;
  return navigator.language.toLowerCase().startsWith("ru") ? "ru" : "en";
}

export function I18nProvider({ children }: { children: ReactNode }) {
  const [lang, setLangState] = useState<Lang>(initialLang);
  useEffect(() => {
    document.documentElement.lang = lang;
  }, [lang]);
  const setLang = (l: Lang) => {
    localStorage.setItem("mercury.lang", l);
    setLangState(l);
  };
  return <I18n.Provider value={{ lang, t: dict[lang] as Strings, setLang }}>{children}</I18n.Provider>;
}

export function useI18n() {
  const c = useContext(I18n);
  if (!c) throw new Error("useI18n outside provider");
  return c;
}
