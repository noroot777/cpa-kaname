import { useCallback, useEffect, useMemo, useState } from "react";
import type { UsageReportResponse } from "../types";
import { dashboardApi } from "../api/client";
import { formatCompact, formatDateTime, formatNum, tokenTotal, usd } from "../lib/format";
import UsageHistogram from "./UsageHistogram";

const RANGES = [
  { hours: 1, label: "1 小时" },
  { hours: 2, label: "2 小时" },
  { hours: 6, label: "6 小时" },
  { hours: 24, label: "24 小时" },
  { hours: 168, label: "7 天" },
];

export default function UsageOverview() {
  const [hours, setHours] = useState(2);
  const [report, setReport] = useState<UsageReportResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async (h: number) => {
    setLoading(true);
    try {
      const end = Math.floor(Date.now() / 60_000) * 60;
      const res = await dashboardApi.usage({ start_ts: end - h * 3600, end_ts: end });
      setReport(res);
      setError("");
    } catch (e) {
      setError(e instanceof Error ? e.message : "读取失败");
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load(hours);
  }, [hours, load]);

  const keys = report?.keys ?? [];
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

  const maxKeyTokens = useMemo(
    () => keys.reduce((m, k) => Math.max(m, tokenTotal(k)), 1),
    [keys],
  );

  return (
    <div className="billing-page">
      <div className="billing-heading">
        <div>
          <h1>Token 用量概览</h1>
          {report && (
            <p className="billing-note billing-mono">
              {formatDateTime(report.start_ts)} — {formatDateTime(report.end_ts)} · 合计 {usd(totals.cost)}
            </p>
          )}
        </div>
        <div style={{ display: "flex", gap: 8, alignItems: "center", flexWrap: "wrap" }}>
          <div className="console-segmented" role="group" aria-label="时间范围">
            {RANGES.map((r) => (
              <button
                key={r.hours}
                type="button"
                aria-pressed={hours === r.hours}
                onClick={() => setHours(r.hours)}
              >
                {r.label}
              </button>
            ))}
          </div>
          <button type="button" className="billing-button" disabled={loading} onClick={() => load(hours)}>
            {loading ? "读取中…" : "刷新"}
          </button>
        </div>
      </div>

      {error && <div className="billing-error" role="alert">{error}</div>}

      <div className="billing-stats">
        <div className="billing-stat">
          <p>调用次数</p>
          <strong className="billing-mono">{formatNum(totals.calls)}</strong>
        </div>
        <div className="billing-stat">
          <p>总 Token</p>
          <strong className="billing-mono">{formatCompact(totals.tokens)}</strong>
        </div>
        <div className="billing-stat">
          <p>普通输入</p>
          <strong className="billing-mono tone-in">{formatCompact(totals.input)}</strong>
        </div>
        <div className="billing-stat">
          <p>输出</p>
          <strong className="billing-mono tone-out">{formatCompact(totals.output)}</strong>
        </div>
        <div className="billing-stat">
          <p>缓存读取</p>
          <strong className="billing-mono tone-cache-r">{formatCompact(totals.cacheRead)}</strong>
        </div>
        <div className="billing-stat">
          <p>缓存写入</p>
          <strong className="billing-mono tone-cache-w">{formatCompact(totals.cacheWrite)}</strong>
        </div>
      </div>

      {loading && !report ? (
        <div className="billing-panel"><p className="billing-empty">正在读取用量数据…</p></div>
      ) : keys.length === 0 ? (
        <div className="billing-panel"><p className="billing-empty">当前时间范围内暂无调用记录。</p></div>
      ) : (
        <div style={{ display: "grid", gap: 14 }}>
          {keys.map((item) => (
            <section key={item.token_id} className="billing-panel">
              <UsageHistogram item={item} range={report!} maxKeyTokens={maxKeyTokens} />
            </section>
          ))}
        </div>
      )}
    </div>
  );
}
