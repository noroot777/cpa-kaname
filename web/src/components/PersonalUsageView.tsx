import { useCallback, useEffect, useRef, useState } from "react";
import type { PersonalUsageResponse } from "../types";
import { dashboardApi } from "../api/client";
import { formatCompact, formatDateTime, formatNum, multiple, percentage, quotaStatus, tokenTotal, usd } from "../lib/format";
import { LOCALE_LABELS, SUPPORTED_LOCALES, useI18n, type MessageKey } from "../i18n";
import UsageHistogram from "./UsageHistogram";

const HOUR_OPTIONS: { value: number; key: MessageKey }[] = [
  { value: 1, key: "range.last1h" },
  { value: 2, key: "range.last2h" },
  { value: 6, key: "range.last6h" },
  { value: 24, key: "range.last24h" },
  { value: 168, key: "range.last7d" },
];

export default function PersonalUsageView() {
  const [enteredKey, setEnteredKey] = useState("");
  const [activeKey, setActiveKey] = useState("");
  const [hours, setHours] = useState(2);
  const [data, setData] = useState<PersonalUsageResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const { locale, setLocale, t } = useI18n();

  const requestSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  const cancelInFlight = useCallback(() => {
    requestSeqRef.current += 1;
    abortRef.current?.abort();
    abortRef.current = null;
  }, []);

  useEffect(() => cancelInFlight, [cancelInFlight]);

  const fetchPersonal = useCallback(
    async (key: string, h: number) => {
      cancelInFlight();
      const seq = requestSeqRef.current;
      const ac = new AbortController();
      abortRef.current = ac;

      setLoading(true);
      setError("");
      try {
        const res = await dashboardApi.personalUsage(key, h, ac.signal);
        if (ac.signal.aborted || seq !== requestSeqRef.current) return;
        setData(res);
        setActiveKey(key);
      } catch (e) {
        if (ac.signal.aborted || seq !== requestSeqRef.current) return;
        setError(e instanceof Error ? e.message : t("personal.queryFailed"));
      } finally {
        if (!ac.signal.aborted && seq === requestSeqRef.current) {
          setLoading(false);
        }
      }
    },
    [cancelInFlight, t],
  );

  function onSubmit(e: React.FormEvent) {
    e.preventDefault();
    const k = enteredKey.trim();
    if (!k) return;
    void fetchPersonal(k, hours);
  }

  function onHoursChange(nextHours: number) {
    setHours(nextHours);
    if (activeKey) {
      void fetchPersonal(activeKey, nextHours);
    }
  }

  function leave() {
    cancelInFlight();
    setLoading(false);
    setActiveKey("");
    setEnteredKey("");
    setData(null);
    setError("");
  }

  const langSwitcher = (
    <div className="console-segmented" role="group" aria-label={t("nav.langAria")}>
      {SUPPORTED_LOCALES.map((loc) => (
        <button
          key={loc}
          type="button"
          aria-pressed={locale === loc}
          onClick={() => setLocale(loc, true)}
        >
          {LOCALE_LABELS[loc]}
        </button>
      ))}
    </div>
  );

  if (!data) {
    return (
      <div style={{ display: "grid", placeItems: "center", padding: "36px 0" }}>
        <section className="billing-panel" style={{ width: "min(400px, 100%)" }}>
          <div className="billing-panel-header" style={{ marginBottom: 14 }}>
            <h1 style={{ fontSize: 20, margin: 0 }}>{t("personal.title")}</h1>
            {langSwitcher}
          </div>
          <form onSubmit={onSubmit} style={{ display: "grid", gap: 14 }}>
            <label className="billing-field" style={{ margin: 0 }}>
              {t("personal.tokenKeyLabel")}
              <input
                className="billing-input billing-mono"
                type="password"
                autoComplete="off"
                spellCheck={false}
                required
                placeholder="cpa_…"
                value={enteredKey}
                onChange={(e) => setEnteredKey(e.target.value)}
              />
            </label>
            {error && <div className="billing-error" role="alert">{error}</div>}
            <button type="submit" className="billing-button primary" disabled={loading}>
              {loading ? t("personal.verifying") : t("personal.submit")}
            </button>
          </form>
        </section>
      </div>
    );
  }

  const q = data.detail.quota;
  const st = quotaStatus(q);
  const series = data.activity.keys[0];
  const legacyItems = data.activity.legacy_weekly ?? [];

  return (
    <div style={{ maxWidth: 660, margin: "0 auto", display: "grid", gap: 18 }}>
      <div className="billing-heading">
        <h1>{q.name}</h1>
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          {langSwitcher}
          <button type="button" className="billing-button" disabled={loading} onClick={() => fetchPersonal(activeKey, hours)}>
            {loading ? t("common.loadingShort") : t("common.refresh")}
          </button>
          <button type="button" className="billing-button" onClick={leave}>
            {t("nav.logout")}
          </button>
        </div>
      </div>

      {error && (
        <div className="billing-error" role="alert">
          <span>{error}</span>
          <button type="button" className="billing-button text" onClick={() => fetchPersonal(activeKey, hours)}>
            {t("common.retry")}
          </button>
        </div>
      )}

      <section className="billing-panel billing-quota-panel">
        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <span className={`billing-badge ${st.tone}`}>{st.label}</span>
          <span className="billing-note billing-mono">
            {t("common.billedRequests", {
              count: formatNum(q.weekly_requests),
              tokens: formatCompact(q.weekly_tokens),
            })}
          </span>
        </div>
        <div className="billing-note" style={{ marginTop: 14 }}>
          {t("drawer.weeklyRemaining", { mult: multiple(q.multiplier_units) })}
        </div>
        <div className="billing-mono" style={{ fontSize: 32, fontWeight: 700, letterSpacing: "-0.8px" }}>
          {usd(q.remaining_micro_usd)}
        </div>
        {q.limit_micro_usd !== null && (
          <div className={`billing-meter ${st.tone}`}>
            <span style={{ width: `${percentage(q)}%` }} />
          </div>
        )}
        <div className="billing-summary-row" style={{ marginTop: 8 }}>
          <span>{t("drawer.used")} <strong className="billing-mono">{usd(q.used_micro_usd)}</strong></span>
          <span>{t("drawer.limit")} <strong className="billing-mono">{usd(q.limit_micro_usd)}</strong></span>
        </div>
        <div className="billing-summary-row">
          <span className="billing-note">{t("drawer.nextReset")}</span>
          <span className="billing-mono">{formatDateTime(q.resets_at)}</span>
        </div>
      </section>

      <section className="billing-panel">
        <div className="billing-panel-header">
          <h3>{t("drawer.tokenUsage")}</h3>
          <select
            className="billing-input"
            aria-label={t("drawer.usageRangeAria")}
            value={hours}
            onChange={(e) => onHoursChange(Number(e.target.value))}
          >
            {HOUR_OPTIONS.map((o) => (
              <option key={o.value} value={o.value}>{t(o.key)}</option>
            ))}
          </select>
        </div>
        {series && series.total > 0 ? (
          <>
            <UsageHistogram item={series} range={data.activity} compact />
            {legacyItems.length > 0 && (
              <div style={{ display: "grid", gap: 6, marginTop: 12 }}>
                {legacyItems.map((it) => (
                  <div key={`${it.week_start}-${it.source || "legacy"}`} className="billing-callout billing-mono">
                    {t("usage.migratedInline", {
                      source: it.source === "unattributed" ? t("usage.sourceUnattributed") : t("usage.sourceLegacy"),
                      week: formatDateTime(it.week_start),
                      requests: t("common.requests", { count: formatNum(it.requests) }),
                      tokens: formatCompact(tokenTotal(it)),
                      cost: usd(it.cost_micro_usd),
                    })}
                    {it.overlap_uncertain && (
                      <div style={{ marginTop: 4 }}>
                        <span className="billing-badge warning">
                          {t("usage.overlapUncertain", { cost: usd(it.overlap_bucket_cost_micro_usd ?? 0) })}
                        </span>
                      </div>
                    )}
                  </div>
                ))}
              </div>
            )}
          </>
        ) : legacyItems.length > 0 ? (
          <div style={{ display: "grid", gap: 6 }}>
            {legacyItems.map((it) => (
              <div key={`${it.week_start}-${it.source || "legacy"}`} className="billing-callout billing-mono">
                {t("usage.migratedInline", {
                  source: it.source === "unattributed" ? t("usage.sourceUnattributed") : t("usage.sourceLegacy"),
                  week: formatDateTime(it.week_start),
                  requests: t("common.requests", { count: formatNum(it.requests) }),
                  tokens: formatCompact(tokenTotal(it)),
                  cost: usd(it.cost_micro_usd),
                })}
                {it.overlap_uncertain && (
                  <div style={{ marginTop: 4 }}>
                    <span className="billing-badge warning">
                      {t("usage.overlapUncertain", { cost: usd(it.overlap_bucket_cost_micro_usd ?? 0) })}
                    </span>
                  </div>
                )}
              </div>
            ))}
          </div>
        ) : (
          <p className="billing-note">{t("drawer.noCalls")}</p>
        )}
      </section>

      <section className="billing-panel">
        <h3 style={{ marginBottom: 8 }}>{t("drawer.weeklyModelCosts")}</h3>
        {data.detail.model_costs.length === 0 ? (
          <p className="billing-note">{t("personal.noWeeklySpend")}</p>
        ) : (
          data.detail.model_costs.map((m) => (
            <div key={m.model} className="billing-summary-row">
              <span>{m.model}</span>
              <strong className="billing-mono">{usd(m.cost_micro_usd)}</strong>
            </div>
          ))
        )}
      </section>
    </div>
  );
}
