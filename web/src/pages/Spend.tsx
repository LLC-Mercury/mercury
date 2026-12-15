import { m } from "motion/react";
import { useEffect, useState, type FormEvent } from "react";
import { api, type ModelPrice, type Orbit, type Usage } from "../api";
import { errorText } from "../errors";
import { useI18n } from "../i18n";

function thisMonth(): string {
  return new Date().toISOString().slice(0, 7);
}

function shift(month: string, by: number): string {
  const [y, mo] = month.split("-").map(Number);
  const d = new Date(Date.UTC(y, mo - 1 + by, 1));
  return d.toISOString().slice(0, 7);
}

/** What the orbit's assistants cost: this month's spend, the limit, model prices. */
export function Spend({ orbit }: { orbit: Orbit }) {
  const { t, lang } = useI18n();
  const [month, setMonth] = useState(thisMonth);
  const [usage, setUsage] = useState<Usage | null>(null);
  const [prices, setPrices] = useState<ModelPrice[]>([]);
  const [error, setError] = useState<string | null>(null);
  const canEdit = orbit.role === "owner" || orbit.role === "admin";

  const load = () => {
    api.usage(orbit.id, month).then(setUsage, (e) => setError(errorText(t, e)));
    api.prices(orbit.id).then(setPrices, () => undefined);
  };
  useEffect(load, [orbit.id, month]); // eslint-disable-line react-hooks/exhaustive-deps

  const [y, mo] = month.split("-").map(Number);
  const monthName = new Intl.DateTimeFormat(lang, { month: "long", year: "numeric", timeZone: "UTC" })
    .format(new Date(Date.UTC(y, mo - 1, 1)))
    .replace(/\s*г\.$/, "");
  const isCurrent = month === thisMonth();
  const total = usage?.total;
  const limit = usage?.limit ?? null;
  const share = limit && total ? Math.min(1, total.cost / limit) : 0;
  const reached =
    isCurrent && limit !== null && total !== undefined && total.cost >= limit;

  return (
    <div className="spend">
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}

      <div className="spend-month">
        <button
          className="btn-icon"
          aria-label={t.prevMonth}
          onClick={() => setMonth(shift(month, -1))}
        >
          ‹
        </button>
        <h3>{monthName}</h3>
        <button
          className="btn-icon"
          aria-label={t.nextMonth}
          disabled={isCurrent}
          onClick={() => setMonth(shift(month, 1))}
        >
          ›
        </button>
      </div>

      {usage && total && (
        <>
          <div className="spend-meter">
            <p className="spend-amount">{t.money(total.cost)}</p>
            <p className="muted">
              {limit !== null ? t.spentOf(t.money(limit)) : t.spentNoLimit}
            </p>
            {limit !== null && (
              <div
                className="meter"
                role="meter"
                aria-valuemin={0}
                aria-valuemax={limit}
                aria-valuenow={total.cost}
              >
                <m.div
                  className={`meter-fill ${share >= 1 ? "is-full" : share >= 0.8 ? "is-near" : ""}`}
                  initial={{ width: 0 }}
                  animate={{ width: `${share * 100}%` }}
                  transition={{ type: "spring", stiffness: 120, damping: 22 }}
                />
              </div>
            )}
            {total.messages > 0 && (
              <p className="spend-sub">
                {t.answers(total.messages)},{" "}
                {t.tokens(total.tokens_in, total.tokens_out)}
              </p>
            )}
          </div>

          {reached && (
            <p className="access-note spend-alert">{t.limitReached}</p>
          )}
          {total.unpriced > 0 && (
            <p className="access-note">{t.unpriced(total.unpriced)}</p>
          )}

          <section className="spend-block" aria-labelledby="spend-apps">
            <h3 id="spend-apps">{t.byAssistant}</h3>
            {usage.by_assistant.length === 0 ? (
              <p className="muted">{t.spendEmpty}</p>
            ) : (
              <ul className="spend-list">
                {usage.by_assistant.map((a) => (
                  <li key={a.assistant_id}>
                    <span
                      className={a.name ? "spend-name" : "spend-name muted"}
                    >
                      {a.name || t.deletedAssistant}
                    </span>
                    <span className="muted">
                      {Object.entries(a.by_source)
                        .map(
                          ([src, l]) =>
                            `${t.sources[src] ?? src} ${l.messages}`,
                        )
                        .join(", ")}
                    </span>
                    <span className="spend-cost">{t.money(a.total.cost)}</span>
                  </li>
                ))}
              </ul>
            )}
          </section>
        </>
      )}

      {canEdit && (
        <LimitForm
          orbitId={orbit.id}
          limit={limit}
          onSaved={load}
          onError={setError}
        />
      )}

      <section className="spend-block" aria-labelledby="spend-prices">
        <h3 id="spend-prices">{t.prices}</h3>
        <p className="muted">{t.pricesHint}</p>
        {prices.length === 0 ? (
          <p className="access-note">{t.noPrices}</p>
        ) : (
          <div className="price-table" role="table">
            <div className="price-row price-headrow" role="row">
              <span role="columnheader">{t.model}</span>
              <span role="columnheader">{t.priceIn}</span>
              <span role="columnheader">{t.priceOut}</span>
              <span role="columnheader" />
            </div>
            {prices.map((p) => (
              <PriceRow
                key={`${p.credential_id}/${p.model}`}
                orbitId={orbit.id}
                price={p}
                canEdit={canEdit}
                onSaved={load}
                onError={setError}
              />
            ))}
          </div>
        )}
      </section>
    </div>
  );
}

function LimitForm(props: {
  orbitId: string;
  limit: number | null;
  onSaved: () => void;
  onError: (s: string | null) => void;
}) {
  const { orbitId, limit, onSaved, onError } = props;
  const { t } = useI18n();
  const [value, setValue] = useState(limit === null ? "" : String(limit));
  const [busy, setBusy] = useState(false);
  useEffect(() => setValue(limit === null ? "" : String(limit)), [limit]);

  async function save(e: FormEvent) {
    e.preventDefault();
    setBusy(true);
    onError(null);
    try {
      await api.setBudget(orbitId, Number(value.replace(",", ".")) || 0);
      onSaved();
    } catch (err) {
      onError(errorText(t, err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form className="spend-block" onSubmit={save} aria-labelledby="spend-limit">
      <h3 id="spend-limit">{t.limitTitle}</h3>
      <p className="muted">{t.limitHint}</p>
      <div className="key-form">
        <label className="field">
          <span className="field-label">{t.limitLabel}</span>
          <input
            inputMode="decimal"
            value={value}
            placeholder="0"
            onChange={(e) => setValue(e.target.value)}
          />
        </label>
        <button
          className="btn btn-quiet"
          disabled={busy || value === (limit === null ? "" : String(limit))}
        >
          {t.save}
        </button>
      </div>
    </form>
  );
}

function PriceRow(props: {
  orbitId: string;
  price: ModelPrice;
  canEdit: boolean;
  onSaved: () => void;
  onError: (s: string | null) => void;
}) {
  const { orbitId, price, canEdit, onSaved, onError } = props;
  const { t } = useI18n();
  const shown = (v: number | null) => (v === null ? "" : String(v));
  const [input, setInput] = useState(shown(price.input));
  const [output, setOutput] = useState(shown(price.output));
  useEffect(() => {
    setInput(shown(price.input));
    setOutput(shown(price.output));
  }, [price.input, price.output]);
  const changed =
    input !== shown(price.input) || output !== shown(price.output);
  const num = (s: string) => Number(s.replace(",", "."));

  async function send(body: { input: number | null; output: number | null }) {
    onError(null);
    try {
      await api.setPrice(orbitId, {
        credential_id: price.credential_id,
        model: price.model,
        ...body,
      });
      onSaved();
    } catch (err) {
      onError(errorText(t, err));
    }
  }

  return (
    <form
      className="price-row"
      role="row"
      onSubmit={(e) => {
        e.preventDefault();
        if (input.trim() && output.trim())
          send({ input: num(input), output: num(output) });
      }}
    >
      <span role="cell" className="price-model">
        <span>{price.model}</span>
        <span className="muted">
          {price.provider}, {t.priceSource[price.source]}
        </span>
      </span>
      <span role="cell">
        <input
          aria-label={`${t.priceIn}, ${price.model}`}
          inputMode="decimal"
          value={input}
          readOnly={!canEdit}
          onChange={(e) => setInput(e.target.value)}
        />
      </span>
      <span role="cell">
        <input
          aria-label={`${t.priceOut}, ${price.model}`}
          inputMode="decimal"
          value={output}
          readOnly={!canEdit}
          onChange={(e) => setOutput(e.target.value)}
        />
      </span>
      <span role="cell" className="price-actions">
        {canEdit && changed && (
          <button
            className="btn btn-quiet"
            disabled={!input.trim() || !output.trim()}
          >
            {t.save}
          </button>
        )}
        {canEdit && !changed && price.source === "manual" && (
          <button
            type="button"
            className="btn-text"
            onClick={() => send({ input: null, output: null })}
          >
            {t.resetPrice}
          </button>
        )}
      </span>
    </form>
  );
}
