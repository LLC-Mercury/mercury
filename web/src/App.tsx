import { lazy, Suspense, useEffect, useState } from "react";
import { api, refresh, setSignedOutHandler, type Account } from "./api";
import { Droplet } from "./components/Droplet";
import { useBillingText } from "./billing/strings";
import { useAccountText } from "./pages/accountStrings";
import { useI18n } from "./i18n";
import { Account as AccountPage } from "./pages/Account";
import { Auth } from "./pages/Auth";
import { InvitePage } from "./pages/InvitePage";
import { PublicApp } from "./launch/PublicApp";
import { NotFound, NotFoundPage } from "./router/NotFound";
import { Link, navigate, orbitPath, safeNext, useRoute, useTitle } from "./router";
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
            <Droplet size={72} />
          </div>
        }
      >
        <WaitPage token={token} />
      </Suspense>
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

  if (state.phase === "loading") {
    return (
      <div className="splash" aria-busy="true">
        <Droplet size={96} />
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
  return (
    <>
      <TopBar
        account={state.account}
        operatorTo={state.account.operator ? (route.kind === "operator" ? "/" : "/operator") : undefined}
        accountTo={route.kind === "account" ? "/" : "/account"}
        onSignOut={async () => {
          await api.logout();
          setState({ phase: "out", allowSignup: true });
        }}
      />
      {oauthResult && (
        <div className="oauth-notice" role="status" data-bad={oauthResult !== "ok" || undefined}>
          <span>{oauthResult === "ok" ? t.tools.oauth.ok : ((t.tools.oauth as Record<string, string>)[oauthResult] ?? t.tools.oauth.failed)}</span>
          <button className="btn btn-quiet btn-small" onClick={() => setOAuthResult(null)}>
            {t.tools.oauth.dismiss}
          </button>
        </div>
      )}
      <Suspense
        fallback={
          <div className="splash" aria-busy="true">
            <Droplet size={96} />
          </div>
        }
      >
        {route.kind === "account" ? (
          <AccountPage account={state.account} onClose={() => navigate("/")} />
        ) : route.kind === "operator" ? (
          state.account.operator ? (
            <Operator onClose={() => navigate("/")} />
          ) : (
            <main className="orbits">
              <NotFound what="page" />
            </main>
          )
        ) : route.kind === "missing" ? (
          <NotFoundPage />
        ) : (
          <Orbits account={state.account} />
        )}
      </Suspense>
    </>
  );
}

function TopBar({
  account,
  onSignOut,
  operatorTo,
  accountTo,
}: {
  account?: Account;
  onSignOut?: () => void;
  operatorTo?: string;
  accountTo?: string;
}) {
  const { t, lang, setLang } = useI18n();
  const { choice, cycle } = useTheme();
  const bt = useBillingText();
  const themeLabel = { system: t.themeSystem, light: t.themeLight, dark: t.themeDark }[choice];
  return (
    <header className="topbar">
      {account && accountTo ? (
        <Link className="topbar-brand" to="/">
          Mercury
        </Link>
      ) : account ? (
        <span className="topbar-brand">Mercury</span>
      ) : (
        <span />
      )}
      <nav className="topbar-actions">
        <button className="btn-icon" onClick={cycle} title={themeLabel} aria-label={themeLabel}>
          <ThemeIcon choice={choice} />
        </button>
        <button className="btn-text" onClick={() => setLang(lang === "ru" ? "en" : "ru")}>
          {t.language}
        </button>
        {account && (
          <>
            {operatorTo && (
              <Link className="btn-text" to={operatorTo}>
                {bt.opTab}
              </Link>
            )}
            {accountTo ? (
              <Link className="btn-text topbar-account" to={accountTo}>
                {account.name}
              </Link>
            ) : (
              <span className="topbar-user">{account.name}</span>
            )}
            <button className="btn-text" onClick={onSignOut}>
              {t.signOut}
            </button>
          </>
        )}
      </nav>
    </header>
  );
}

function ThemeIcon({ choice }: { choice: string }) {
  return (
    <svg width="20" height="20" viewBox="0 0 20 20" aria-hidden="true">
      <circle cx="10" cy="10" r="7" fill="none" stroke="currentColor" strokeWidth="1.6" />
      {choice === "dark" && <path d="M10 3a7 7 0 0 0 0 14z" fill="currentColor" />}
      {choice === "light" && <circle cx="10" cy="10" r="3" fill="currentColor" />}
      {choice === "system" && <path d="M10 3a7 7 0 0 1 0 14z" fill="currentColor" opacity="0.5" />}
    </svg>
  );
}
