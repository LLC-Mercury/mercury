import { useI18n } from "../i18n";

const ru = {
  sent: (email: string) => `Приглашение отправлено на ${email}. Ссылка в письме действует 7 дней и сработает только для этой почты.`,
  sendButton: "Отправить приглашение",
  showLink: "Показать ссылку",
  hideLink: "Скрыть ссылку",
  resend: "Отправить снова",
  resending: "Отправляем…",
  resent: (email: string) => `Приглашение отправлено на ${email} ещё раз. Прежняя ссылка больше не работает.`,
  limited: "На этот адрес уже отправляли слишком часто. Скопируйте ссылку и передайте её сами или попробуйте позже.",
  failed: (why: string) => `Письмо не ушло: ${why}. Скопируйте ссылку и передайте её сами.`,
  why: {
    refused: "почтовый сервер отказался принять его",
    unreachable: "почтовый сервер недоступен",
    login: "почтовый сервер не принял логин Mercury",
    other: "не удалось отправить",
  } as Record<string, string>,
  resendLimited: "Это приглашение отправляли слишком часто. Попробуйте через 10 минут.",
};

const en: typeof ru = {
  sent: (email: string) => `Invitation sent to ${email}. The link in the email works for 7 days and only for this address.`,
  sendButton: "Send invitation",
  showLink: "Show the link",
  hideLink: "Hide the link",
  resend: "Send again",
  resending: "Sending…",
  resent: (email: string) => `The invitation was sent to ${email} again. The earlier link no longer works.`,
  limited: "Too many emails went to this address already. Copy the link and pass it on yourself, or try later.",
  failed: (why: string) => `The email was not sent: ${why}. Copy the link and pass it on yourself.`,
  why: {
    refused: "the mail server refused it",
    unreachable: "the mail server cannot be reached",
    login: "the mail server did not accept Mercury's login",
    other: "sending failed",
  },
  resendLimited: "This invitation was sent too often. Try again in 10 minutes.",
};

export function useInviteText() {
  return useI18n().lang === "ru" ? ru : en;
}
