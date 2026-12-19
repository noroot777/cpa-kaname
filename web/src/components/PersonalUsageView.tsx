import { useEffect, useState } from "react";
import type { PersonalUsageResponse } from "../types";
import { dashboardApi } from "../api/client";
import { formatCompact, formatDateTime, formatNum, multiple, percentage, quotaStatus, usd } from "../lib/format";
import UsageHistogram from "./UsageHistogram";

const HOUR_OPTIONS = [
  { value: 1, label: "最近 1 小时" },
  { value: 2, label: "最近 2 小时" },
  { value: 6, label: "最近 6 小时" },
  { value: 24, label: "最近 24 小时" },
  { value: 168, label: "最近 7 天" },
];

export default function PersonalUsageView() {
  const [enteredKey, setEnteredKey] = useState("");
  const [activeKey, setActiveKey] = useState("");
  const [hours, setHours] = useState(2);
  const [data, setData] = useState<PersonalUsageResponse | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");

  async function fetchPersonal(key: string, h: number) {
    setLoading(true);
    setError("");
    try {
      const res = await dashboardApi.personalUsage(key, h);
      setData(res);
      setActiveKey(key);
    } catch (e) {
      setError(e instanceof Error ? e.message : "查询失败");
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    if (!activeKey) return;
    void fetchPersonal(activeKey, hours);
  }, [hours]);

  function onSubmit(e: React.FormEvent) {
    e.preventDefault();
    const k = enteredKey.trim();
    if (!k) return;
    void fetchPersonal(k, hours);
  }

  function leave() {
    setActiveKey("");
    setEnteredKey("");
    setData(null);
    setError("");
  }

  if (!data) {
    return (
      <div style={{ display: "grid", placeItems: "center", padding: "36px 0" }}>
        <section className="billing-panel" style={{ width: "min(400px, 100%)" }}>
          <h1 style={{ fontSize: 20, margin: "0 0 14px" }}>个人用量查询</h1>
          <form onSubmit={onSubmit} style={{ display: "grid", gap: 14 }}>
            <label className="billing-field" style={{ margin: 0 }}>
              令牌 Key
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
              {loading ? "验证中…" : "查看用量"}
            </button>
          </form>
        </section>
      </div>
    );
  }

  const q = data.detail.quota;
  const st = quotaStatus(q);
  const series = data.activity.keys[0];

  return (
    <div style={{ maxWidth: 660, margin: "0 auto", display: "grid", gap: 18 }}>
      <div className="billing-heading">
        <h1>{q.name}</h1>
        <div style={{ display: "flex", gap: 8 }}>
          <button type="button" className="billing-button" disabled={loading} onClick={() => fetchPersonal(activeKey, hours)}>
            刷新
          </button>
          <button type="button" className="billing-button" onClick={leave}>
            退出
          </button>
        </div>
      </div>

      <section className="billing-panel billing-quota-panel">
        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <span className={`billing-badge ${st.tone}`}>{st.label}</span>
          <span className="billing-note billing-mono">
            计费请求 {formatNum(q.weekly_requests)} 次 · {formatCompact(q.weekly_tokens)} tokens
          </span>
        </div>
        <div className="billing-note" style={{ marginTop: 14 }}>本周剩余 / {multiple(q.multiplier_units)}</div>
        <div className="billing-mono" style={{ fontSize: 32, fontWeight: 700, letterSpacing: "-0.8px" }}>
          {usd(q.remaining_micro_usd)}
        </div>
        {q.limit_micro_usd !== null && (
          <div className={`billing-meter ${st.tone}`}>
            <span style={{ width: `${percentage(q)}%` }} />
          </div>
        )}
        <div className="billing-summary-row" style={{ marginTop: 8 }}>
          <span>已用 <strong className="billing-mono">{usd(q.used_micro_usd)}</strong></span>
          <span>上限 <strong className="billing-mono">{usd(q.limit_micro_usd)}</strong></span>
        </div>
        <div className="billing-summary-row">
          <span className="billing-note">下次重置</span>
          <span className="billing-mono">{formatDateTime(q.resets_at)}</span>
        </div>
      </section>

      <section className="billing-panel">
        <div className="billing-panel-header">
          <h3>Token 用量</h3>
          <select
            className="billing-input"
            value={hours}
            onChange={(e) => setHours(Number(e.target.value))}
          >
            {HOUR_OPTIONS.map((o) => (
              <option key={o.value} value={o.value}>{o.label}</option>
            ))}
          </select>
        </div>
        {series && series.total > 0 ? (
          <UsageHistogram item={series} range={data.activity} compact />
        ) : (
          <p className="billing-note">此时间范围内暂无调用。</p>
        )}
      </section>

      <section className="billing-panel">
        <h3 style={{ marginBottom: 8 }}>本周模型费用</h3>
        {data.detail.model_costs.length === 0 ? (
          <p className="billing-note">本周暂无消费记录。</p>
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
