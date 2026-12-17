package notify

import (
	"context"
	"strings"
)

// The emails about an account: a password reset link and an invitation to an
// orbit. They go through the same SMTP server as notifications, never to
// Telegram, and carry no images (only text, a button-link and the link itself).

// Languages of an account email. LangBoth puts Russian and English in one
// email, for a recipient whose language is not known.
const (
	LangRU   = "ru"
	LangEN   = "en"
	LangBoth = ""
)

// Lang turns a stored locale into a language of an email: "ru" and "en" stay,
// anything else (unknown, empty) gives both languages in one email.
func Lang(locale string) string {
	switch strings.ToLower(strings.TrimSpace(locale)) {
	case "ru":
		return LangRU
	case "en":
		return LangEN
	}
	return LangBoth
}

// EmailConfigured reports whether this server can send email at all.
func (s *Service) EmailConfigured() bool { return s != nil && s.smtp.Configured() }

// SendEmail sends one email to one address. The message text may hold a secret
// link: errors never repeat it, and nothing here logs the message.
func (s *Service) SendEmail(ctx context.Context, to string, m Message) error {
	m.Email = []string{to}
	return s.sendEmail(ctx, m)
}

// flat collapses whitespace so a name cannot break a subject line.
func flat(s, fallback string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return fallback
	}
	return s
}

// ResetEmail is the "set a new password" email. hasPassword is false for an
// account that signs in through single sign-on and has no password yet.
func ResetEmail(lang, product, email, link string, hasPassword bool) Message {
	product = flat(product, "Mercury")
	email = flat(email, "")
	ru := func() (string, string, string) {
		text := "Кто-то (возможно, вы) попросил задать новый пароль для " + email + " в " + product + ". " +
			"Ссылка действует 30 минут и сработает один раз. Если это были не вы, ничего не делайте: пароль останется прежним."
		if !hasPassword {
			text += "\n\nСейчас вы входите через единый вход (SSO) и пароля у аккаунта нет. Новый пароль станет ещё одним способом входа."
		}
		return "Новый пароль в " + product, text, "Задать новый пароль"
	}
	en := func() (string, string, string) {
		text := "Someone (maybe you) asked to set a new password for " + email + " in " + product + ". " +
			"The link works for 30 minutes and only once. If it was not you, do nothing: the password stays as it is."
		if !hasPassword {
			text += "\n\nYou sign in with single sign-on (SSO) now and the account has no password. A new password becomes one more way in."
		}
		return "New password in " + product, text, "Set a new password"
	}
	return compose(lang, product, link, ru, en)
}

// InviteEmail is the invitation to an orbit. role is the human name of the
// role in the language of the email (RoleName).
func InviteEmail(lang, product, inviter, orbit, role, email, link string) Message {
	product = flat(product, "Mercury")
	inviter = flat(inviter, "—")
	orbit = flat(orbit, "—")
	email = flat(email, "")
	ru := func() (string, string, string) {
		return inviter + " приглашает вас в Orbit «" + orbit + "»",
			inviter + " приглашает вас в Orbit «" + orbit + "» в " + product + " с ролью «" + RoleName(LangRU, role) + "». " +
				"Приглашение действует 7 дней и подходит только для почты " + email + ".",
			"Принять приглашение"
	}
	en := func() (string, string, string) {
		return inviter + " invites you to the orbit “" + orbit + "”",
			inviter + " invites you to the orbit “" + orbit + "” in " + product + " as " + RoleName(LangEN, role) + ". " +
				"The invitation works for 7 days and only for " + email + ".",
			"Accept the invitation"
	}
	return compose(lang, product, link, ru, en)
}

// RoleName is the name of a base role in a language (English for LangBoth).
func RoleName(lang, role string) string {
	if lang == LangRU {
		switch role {
		case "owner":
			return "Владелец"
		case "admin":
			return "Администратор"
		case "editor":
			return "Редактор"
		case "viewer":
			return "Наблюдатель"
		}
	}
	switch role {
	case "owner":
		return "Owner"
	case "admin":
		return "Admin"
	case "editor":
		return "Editor"
	case "viewer":
		return "Viewer"
	}
	return role
}

func compose(lang, product, link string, ru, en func() (subject, text, button string)) Message {
	m := Message{Link: link, Footer: "— " + product}
	switch lang {
	case LangRU:
		m.Subject, m.Text, m.Button = ru()
	case LangEN:
		m.Subject, m.Text, m.Button = en()
	default:
		rs, rt, rb := ru()
		es, et, eb := en()
		m.Subject = rs + " / " + es
		m.Text = rt + "\n\n" + et
		m.Button = rb + " / " + eb
	}
	return m
}
