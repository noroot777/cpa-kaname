import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { UsageReportResponse } from "../types";
import { dashboardApi } from "../api/client";
import { getSessionGeneration } from "../store/session";
import { formatCompact, formatDateTime, formatNum, tokenTotal, usd } from "../lib/format";
import { useT, type MessageKey } from "../i18n";
import UsageHistogram from "./UsageHistogram";

const RANGES: { hours: number; key: MessageKey }[] = [
  { hours: 1, key: "range.1h" },
  { hours: 2, key: "range.2h" },
  { hours: 6, key: "range.6h" },
  { hours: 24, key: "range.24h" },
  { hours: 168, key: "range.7d" },
];

export default function UsageOverview() {
  const t = useT();
  const [hours, setHours] = useState(2);
  const [report, setReport] = useState<UsageReportResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const reqSeqRef = useRef(0);
  const abortRef = useRef<AbortController | null>(null);

  const load = useCallback(async (h: number) => {
    reqSeqRef.current += 1;
    const seq = reqSeqRef.current;
    const startGen = getSessionGeneration();
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;

    setLoading(true);
    try {
      const end = Math.floor(Date.now() / 60_000) * 60;
      const res = await dashboardApi.usage({ start_ts: end - h * 3600, end_ts: end }, ac.signal);
      if (ac.signal.aborted || seq !== reqSeqRef.current || getSessionGeneration() !== startGen) return;
      setReport(res);
      setError("");
    } catch (e) {
      if (ac.signal.aborted || seq !== reqSeqRef.current || getSessionGeneration() !== startGen) return;
      setError(e instanceof Error ? e.message : t("common.loadFailed"));
    } finally {
      if (!ac.signal.aborted && seq === reqSeqRef.current) {
        setLoading(false);
      }
    }
  }, [t]);

  useEffect(() => {
    void load(hours);
    return () => {
      reqSeqRef.current += 1;
      abortRef.current?.abort();
    };
  }, [hours, load]);

  const keys = report?.keys ?? [];
  const legacyWeekly = report?.legacy_weekly ?? [];

  const totals = useMemo(() => {
    return keys.reduce(
      (acc, k) => ({
        calls: acc.calls + k.total,
        tokens: acc.tokens + tokenTotal(k),
        input: acc.input + k.input_tokens,
        output: acc.output + k.output_tokens,
        cacheRead: acc.cacheRead + k.cache_read_tokens,
        cacheWrite: acc.cacheWrite + k.cache_write_tokens,
        cost: acc.cost + k.cost_micro_usd,
      }),
      { calls: 0, tokens: 0, input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cost: 0 },
    );
  }, [keys]);

  const legacyTotals = useMemo(() => {
    return legacyWeekly.reduce(
      (acc, item) => ({
        calls: acc.calls + item.requests,
        tokens: acc.tokens + tokenTotal(item),
        input: acc.input + item.input_tokens,
        output: acc.output + item.output_tokens,
        cacheRead: acc.cacheRead + item.cache_read_tokens,
        cacheWrite: acc.cacheWrite + item.cache_write_tokens,
        cost: acc.cost + item.cost_micro_usd,
      }),
      { calls: 0, tokens: 0, input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cost: 0 },
    );
  }, [legacyWeekly]);

  const maxKeyTokens = useMemo(
    () => keys.reduce((m, k) => Math.max(m, tokenTotal(k)), 1),
    [keys],
  );

  return (
    <div className="billing-page">
      <div className="billing-heading">
        <div>
          <h1>{t("usage.title")}</h1>
          {report && (
            <p className="billing-note billing-mono">
              {formatDateTime(report.start_ts)} — {formatDateTime(report.end_ts)} · {t("usage.totalCost", { amount: usd(totals.cost) })}
              {legacyTotals.cost > 0 ? ` · ${t("usage.migratedCostTag", { amount: usd(legacyTotals.cost) })}` : ""}
            </p>
          )}
        </div>
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <div className="console-segmented" role="group" aria-label={t("range.ariaLabel")}>
            {RANGES.map((r) => (
              <button
                key={r.hours}
                type="button"
                aria-pressed={hours === r.hours}
                onClick={() => setHours(r.hours)}
              >
                {t(r.key)}
              </button>
            ))}
          </div>
          <button type="button" className="billing-button" disabled={loading} onClick={() => load(hours)}>
            {loading ? t("common.loadingShort") : t("common.refresh")}
          </button>
        </div>
      </div>

      {error && <div className="billing-error" role="alert">{error}</div>}

      <div className="billing-stats">
        <div className="billing-stat">
          <p>{t("usage.statCalls")}</p>
          <strong className="billing-mono">{formatNum(totals.calls)}</strong>
        </div>
        <div className="billing-stat">
          <p>{t("usage.statTotalTokens")}</p>
          <strong className="billing-mono">{formatCompact(totals.tokens)}</strong>
        </div>
        <div className="billing-stat">
          <p>{t("usage.statInput")}</p>
          <strong className="billing-mono tone-in">{formatCompact(totals.input)}</strong>
        </div>
        <div className="billing-stat">
          <p>{t("usage.statOutput")}</p>
          <strong className="billing-mono tone-out">{formatCompact(totals.output)}</strong>
        </div>
        <div className="billing-stat">
          <p>{t("usage.statCacheRead")}</p>
          <strong className="billing-mono tone-cache-r">{formatCompact(totals.cacheRead)}</strong>
        </div>
        <div className="billing-stat">
          <p>{t("usage.statCacheWrite")}</p>
          <strong className="billing-mono tone-cache-w">{formatCompact(totals.cacheWrite)}</strong>
        </div>
      </div>

      {loading && !report ? (
        <div className="billing-panel"><p className="billing-empty">{t("usage.loadingData")}</p></div>
      ) : keys.length === 0 && legacyWeekly.length === 0 ? (
        <div className="billing-panel"><p className="billing-empty">{t("usage.emptyData")}</p></div>
      ) : (
        <div style={{ display: "grid", gap: 14 }}>
          {keys.map((item) => (
            <section key={item.token_id} className="billing-panel">
              <UsageHistogram item={item} range={report!} maxKeyTokens={maxKeyTokens} />
            </section>
          ))}

          {legacyWeekly.length > 0 && (
            <section className="billing-panel">
              <div className="billing-panel-header">
                <h2>{t("usage.migratedWeeklyTitle")}</h2>
                <div style={{ display: "flex", gap: 6, flexWrap: "wrap", alignItems: "center" }}>
                  {legacyWeekly.some((item) => item.overlap_uncertain) && (
                    <span className="billing-badge warning">{t("usage.overlapUncertainHeader")}</span>
                  )}
                  <span className="billing-badge billing-mono">
                    {t("common.requests", { count: formatNum(legacyTotals.calls) })} · {formatCompact(legacyTotals.tokens)} tokens · {usd(legacyTotals.cost)}
                  </span>
                </div>
              </div>
              <div className="billing-table-wrap">
                <table className="billing-table">
                  <thead>
                    <tr>
                      <th>{t("tokens.colToken")}</th>
                      <th>{t("usage.colSourceWeek")}</th>
                      <th>{t("usage.statCalls")}</th>
                      <th>{t("usage.statInput")}</th>
                      <th>{t("usage.statOutput")}</th>
                      <th>{t("usage.statCacheRead")}</th>
                      <th>{t("usage.tooltipCost")}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {legacyWeekly.map((item) => (
                      <tr key={`${item.token_id}-${item.week_start}-${item.source || "legacy"}`}>
                        <td>
                          <strong>{item.token_name || t("usage.tokenFallback", { id: item.seq_id })}</strong>
                          <small className="billing-mono">#{item.seq_id}</small>
                        </td>
                        <td>
                          <span className="billing-badge">
                            {item.source === "unattributed" ? t("usage.sourceUnattributed") : t("usage.sourceLegacy")}
                          </span>
                          {item.overlap_uncertain && (
                            <span className="billing-badge warning" style={{ marginLeft: 6 }}>
                              {t("usage.overlapUncertain", { cost: usd(item.overlap_bucket_cost_micro_usd ?? 0) })}
                            </span>
                          )}
                          <small className="billing-mono">{formatDateTime(item.week_start)}</small>
                        </td>
                        <td className="billing-mono">{formatNum(item.requests)}</td>
                        <td className="billing-mono tone-in">{formatCompact(item.input_tokens)}</td>
                        <td className="billing-mono tone-out">{formatCompact(item.output_tokens)}</td>
                        <td className="billing-mono tone-cache-r">{formatCompact(item.cache_read_tokens)}</td>
                        <td className="billing-mono"><strong>{usd(item.cost_micro_usd)}</strong></td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            </section>
          )}
        </div>
      )}
    </div>
  );
}
