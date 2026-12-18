import { lazy, Suspense, useEffect, useState } from "react";
import { api, refresh, setSignedOutHandler, type Account } from "./api";
import { MercuryMark } from "./components/MercuryMark";
import { useBillingText } from "./billing/strings";
import { Shell, type ShellUser } from "./shell/Shell";
import { ThemeIcon } from "./shell/icons";
import { useAccountText } from "./pages/accountStrings";
import { useI18n } from "./i18n";
import { Account as AccountPage } from "./pages/Account";
import { Auth } from "./pages/Auth";
import { InvitePage } from "./pages/InvitePage";
import { ResetPages } from "./pages/PasswordReset";
import { resetPageOf } from "./pages/resetModel";
import { PublicApp } from "./launch/PublicApp";
import { NotFound, NotFoundPage } from "./router/NotFound";
import { legacyRedirect, navigate, orbitPath, safeNext, useRoute, useTitle } from "./router";
import { loadMeta, takeSignInReturn } from "./signin";
import { useTheme } from "./theme";

// The console loads apart, so a public app page or the widget stays light.
const Operator = lazy(() => import("./billing/Operator").then((x) => ({ default: x.Operator })));
const Orbits = lazy(() => import("./pages/Orbits").then((x) => ({ default: x.Orbits })));
// The form a «Ждать человека» step sends people to: rare, so it loads only when opened.
const WaitPage = lazy(() => import("./launch/WaitPage").then((x) => ({ default: x.WaitPage })));

type State = { phase: "loading" } | { phase: "out"; allowSignup: boolean } | { phase: "in"; account: Account };

function inviteToken(): string | null {
  const m = location.pathname.match(/^\/invite\/([A-Za-z0-9_-]+)$/);
  return m ? m[1] : null;
}

function waitToken(): string | null {
  const m = location.pathname.match(/^\/w\/([A-Za-z0-9_-]+)$/);
  return m ? m[1] : null;
}

function publicCode(): string | null {
  const m = location.pathname.match(/^\/c\/([A-Za-z0-9_-]+)$/);
  return m ? m[1] : null;
}

export function App() {
  const token = waitToken();
  if (token) {
    return (
      <Suspense
        fallback={
          <div className="splash" aria-busy="true">
            <MercuryMark size={72} />
          </div>
        }
      >
        <WaitPage token={token} />
      </Suspense>
    );
  }
  // The password reset pages work whether or not someone is signed in here.
  const resetPage = resetPageOf(location.pathname);
  if (resetPage) {
    return (
      <>
        <TopBar />
        <ResetPages page={resetPage} />
      </>
    );
  }
  const code = publicCode();
  if (code) {
    const embed = new URLSearchParams(location.search).get("embed") === "1";
    return (
      <>
        {!embed && <TopBar />}
        <PublicApp code={code} embed={embed} />
      </>
    );
  }
  return <Console />;
}

/** An MCP server's sign-in sends people back with ?oauth=ok or an error code. */
function takeOAuthResult(): string | null {
  const q = new URLSearchParams(location.search);
  const r = q.get("oauth");
  if (!r) return null;
  q.delete("oauth");
  q.delete("connector");
  const rest = q.toString();
  history.replaceState(null, "", location.pathname + (rest ? `?${rest}` : ""));
  return r;
}

function Console() {
  const { t } = useI18n();
  const at = useAccountText();
  const bt = useBillingText();
  const [oauthResult, setOAuthResult] = useState<string | null>(takeOAuthResult);
  const [state, setState] = useState<State>({ phase: "loading" });
  const [invite, setInvite] = useState<string | null>(inviteToken);
  const [allowSignup, setAllowSignup] = useState(true);
  const route = useRoute();
  useTitle(route.kind === "account" ? at.account : route.kind === "operator" ? bt.opTab : null);

  // An address of the earlier console (/o/x/assistants/a1/site, /o/x/members ...) moves to its new place.
  const moved = route.kind === "missing" ? legacyRedirect(route.path) : null;
  useEffect(() => {
    if (moved) navigate(moved, { replace: true });
  }, [moved]);

  const leaveInvite = (orbitId?: string) => {
    navigate(orbitId ? orbitPath(orbitId) : "/", { replace: true });
    setInvite(null);
  };

  useEffect(() => {
    let allowSignup = true;
    setSignedOutHandler(() => setState({ phase: "out", allowSignup }));
    Promise.all([loadMeta(), refresh().catch(() => null)]).then(([meta, account]) => {
      allowSignup = meta?.allow_signup ?? true;
      setAllowSignup(allowSignup);
      setState(account ? { phase: "in", account } : { phase: "out", allowSignup });
    });
  }, []);

  // Signed in with a destination waiting: a ?next= link, or the page a single
  // sign-on round trip started from.
  const signedIn = state.phase === "in";
  useEffect(() => {
    if (!signedIn || invite) return;
    const dest = safeNext(new URLSearchParams(location.search).get("next")) ?? takeSignInReturn();
    if (dest) navigate(dest, { replace: true });
  }, [signedIn, invite]);

  if (state.phase === "loading" || moved) {
    return (
      <div className="splash" aria-busy="true">
        <MercuryMark size={96} />
      </div>
    );
  }
  if (invite) {
    const account = state.phase === "in" ? state.account : null;
    return (
      <>
        <TopBar account={account ?? undefined} onSignOut={account ? () => api.logout().then(() => setState({ phase: "out", allowSignup })) : undefined} />
        <InvitePage
          token={invite}
          account={account}
          allowSignup={allowSignup}
          onSignedIn={(acc) => setState({ phase: "in", account: acc })}
          onJoined={(o) => leaveInvite(o.id)}
          onDismiss={() => leaveInvite()}
        />
      </>
    );
  }
  // Back to a members-only app page once signed in.
  const next = new URLSearchParams(location.search).get("next");
  if (state.phase === "in" && next && /^\/c\/[A-Za-z0-9_-]+(\?[^#]*)?$/.test(next)) {
    location.replace(next);
    return null;
  }
  if (state.phase === "out") {
    return (
      <>
        <TopBar />
        <Auth allowSignup={state.allowSignup} onSignedIn={(account) => setState({ phase: "in", account })} />
      </>
    );
  }
  const account = state.account;
  const shell: ShellUser = {
    account,
    operatorTo: account.operator ? (route.kind === "operator" ? "/" : "/operator") : undefined,
    accountTo: route.kind === "account" ? "/" : "/account",
    onSignOut: async () => {
      await api.logout();
      setState({ phase: "out", allowSignup: true });
    },
  };
  const notice = oauthResult && (
    <div className="oauth-notice" role="status" data-bad={oauthResult !== "ok" || undefined}>
      <span>{oauthResult === "ok" ? t.tools.oauth.ok : ((t.tools.oauth as Record<string, string>)[oauthResult] ?? t.tools.oauth.failed)}</span>
      <button className="btn btn-quiet btn-small" onClick={() => setOAuthResult(null)}>
        {t.tools.oauth.dismiss}
      </button>
    </div>
  );
  const splash = (
    <div className="splash" aria-busy="true">
      <MercuryMark size={96} />
    </div>
  );
  // The orbit console builds its own sidebar (it knows the sections); other pages get a plain one.
  if (route.kind === "account" || route.kind === "operator" || route.kind === "missing") {
    return (
      <Shell user={shell} items={[]} plain>
        {notice}
        <Suspense fallback={splash}>
          {route.kind === "account" ? (
            <AccountPage account={account} onClose={() => navigate("/")} />
          ) : route.kind === "operator" ? (
            account.operator ? (
              <Operator onClose={() => navigate("/")} />
            ) : (
              <main className="shell-page">
                <NotFound what="page" />
              </main>
            )
          ) : (
            <NotFoundPage />
          )}
        </Suspense>
      </Shell>
    );
  }
  return (
    <>
      <Suspense fallback={splash}>
        <Orbits account={account} shell={shell} notice={notice || undefined} />
      </Suspense>
    </>
  );
}

function TopBar({ account, onSignOut }: { account?: Account; onSignOut?: () => void }) {
  const { t, lang, setLang } = useI18n();
  const { choice, cycle } = useTheme();
  const themeLabel = { system: t.themeSystem, light: t.themeLight, dark: t.themeDark }[choice];
  return (
    <header className="topbar">
      {account ? <span className="topbar-brand">Mercury</span> : <span />}
      <nav className="topbar-actions">
        <button className="btn-icon" onClick={cycle} title={themeLabel} aria-label={themeLabel}>
          <ThemeIcon choice={choice} />
        </button>
        <button className="btn-text" onClick={() => setLang(lang === "ru" ? "en" : "ru")}>
          {t.language}
        </button>
        {account && (
          <>
            <span className="topbar-user">{account.name}</span>
            <button className="btn-text" onClick={onSignOut}>
              {t.signOut}
            </button>
          </>
        )}
      </nav>
    </header>
  );
}
