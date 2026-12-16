import { useI18n } from "../i18n";

const ru = {
  signInWith: (name: string) => `Войти через ${name}`,
  or: "или",
  ssoOnly: "Вход выполняется через единую учётную запись вашей организации.",
  errors: {
    state: "Вход не завершён: сессия входа устарела. Попробуйте ещё раз.",
    denied: "Вход отменён или отклонён поставщиком входа.",
    failed: "Поставщик входа не подтвердил вас. Попробуйте ещё раз или обратитесь к администратору.",
    unavailable: "Поставщик входа сейчас недоступен. Попробуйте позже.",
    no_email: "Поставщик входа не передал адрес почты.",
    unverified_email: "Поставщик входа не подтвердил вашу почту.",
    domain: "Почта из этого домена не допускается к входу.",
    signup_closed: "Регистрация закрыта. Попросите администратора прислать приглашение на вашу почту.",
    disabled: "Аккаунт отключён.",
  } as Record<string, string>,
};

const en: typeof ru = {
  signInWith: (name: string) => `Sign in with ${name}`,
  or: "or",
  ssoOnly: "Sign in with your organization's account.",
  errors: {
    state: "Sign-in did not finish: the sign-in session expired. Try again.",
    denied: "Sign-in was cancelled or refused by the identity provider.",
    failed: "The identity provider could not confirm you. Try again or ask an administrator.",
    unavailable: "The identity provider is unavailable right now. Try again later.",
    no_email: "The identity provider did not send an email address.",
    unverified_email: "The identity provider has not verified your email.",
    domain: "Email addresses from this domain may not sign in.",
    signup_closed: "Sign-up is closed. Ask an administrator to invite your email address.",
    disabled: "This account is disabled.",
  },
};

export function useSsoText() {
  return useI18n().lang === "ru" ? ru : en;
}
