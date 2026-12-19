import { useEffect, useRef, useState } from "react";
import type { QuotaView, TokenDetailView, UsageReportResponse } from "../types";
import { dashboardApi } from "../api/client";
import {
  formatCompact,
  formatDateTime,
  formatNum,
  formatScopeLabel,
  multiple,
  percentage,
  quotaStatus,
  usd,
} from "../lib/format";
import UsageHistogram from "./UsageHistogram";

interface Props {
  token: QuotaView | null;
  onClose: () => void;
  onEdit: (token: QuotaView) => void;
  onChanged: () => void;
  toast: (msg: string) => void;
}

const HOUR_OPTIONS = [
  { value: 1, label: "最近 1 小时" },
  { value: 2, label: "最近 2 小时" },
  { value: 6, label: "最近 6 小时" },
  { value: 24, label: "最近 24 小时" },
  { value: 168, label: "最近 7 天" },
];

export default function TokenDetailDrawer({ token, onClose, onEdit, onChanged, toast }: Props) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [detail, setDetail] = useState<TokenDetailView | null>(null);
  const [detailErr, setDetailErr] = useState("");
  const [hours, setHours] = useState(2);
  const [usage, setUsage] = useState<UsageReportResponse | null>(null);
  const [usageErr, setUsageErr] = useState("");
  const [rotating, setRotating] = useState(false);

  useEffect(() => {
    const dlg = dialogRef.current;
    if (!dlg) return;
    if (token) {
      if (!dlg.open) dlg.showModal();
    } else if (dlg.open) {
      dlg.close();
    }
  }, [token]);

  useEffect(() => {
    if (!token) {
      setDetail(null);
      setDetailErr("");
      return;
    }
    const ac = new AbortController();
    setDetail(null);
    setDetailErr("");
    dashboardApi
      .tokenDetail(token.token_id, ac.signal)
      .then((res) => {
        if (!ac.signal.aborted) setDetail(res);
      })
      .catch((e) => {
        if (!ac.signal.aborted) setDetailErr(e instanceof Error ? e.message : "详情读取失败");
      });
    return () => ac.abort();
  }, [token?.token_id, token?.revision]);

  useEffect(() => {
    if (!token) {
      setUsage(null);
      setUsageErr("");
      return;
    }
    const ac = new AbortController();
    setUsage(null);
    setUsageErr("");
    const end = Math.floor(Date.now() / 60_000) * 60;
    dashboardApi
      .usage({ token_id: token.token_id, start_ts: end - hours * 3600, end_ts: end }, ac.signal)
      .then((res) => {
        if (!ac.signal.aborted) setUsage(res);
      })
      .catch((e) => {
        if (!ac.signal.aborted) setUsageErr(e instanceof Error ? e.message : "用量读取失败");
      });
    return () => ac.abort();
  }, [token?.token_id, hours]);

  const q = detail?.quota ?? token;
  const status = q ? quotaStatus(q) : null;
  const series = usage?.keys.find((k) => k.token_id === token?.token_id);

  async function copyKey() {
    if (!q?.plain_key) {
      toast("该密钥为旧版导入哈希，请先轮换生成可复制的新密钥");
      return;
    }
    try {
      await navigator.clipboard.writeText(q.plain_key);
      toast("已复制令牌");
    } catch {
      toast("剪贴板不可用");
    }
  }

  async function rotateKey() {
    if (!q || rotating) return;
    if (!window.confirm(`确认轮换「${q.name}」的密钥？旧密钥将立即失效。`)) return;
    setRotating(true);
    try {
      const res = await dashboardApi.rotateToken(q.token_id);
      setDetail((prev) => (prev ? { ...prev, quota: res.token } : prev));
      onChanged();
      try {
        await navigator.clipboard.writeText(res.plain_key);
        toast("已轮换并复制新密钥");
      } catch {
        toast(`新密钥：${res.plain_key}`);
      }
    } catch (e) {
      toast(e instanceof Error ? e.message : "轮换失败");
    } finally {
      setRotating(false);
    }
  }

  return (
    <dialog
      ref={dialogRef}
      className="billing-dialog billing-drawer"
      aria-labelledby="drawer-token-title"
      onClose={onClose}
      onClick={(e) => {
        if (e.target === dialogRef.current) {
          const rect = dialogRef.current.getBoundingClientRect();
          if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
            dialogRef.current.close();
          }
        }
      }}
    >
      {q && status && (
        <div style={{ display: "grid", gap: 18 }}>
          <div className="billing-panel-header" style={{ marginBottom: 0 }}>
            <div>
              <h2 id="drawer-token-title" style={{ margin: 0 }}>{q.name}</h2>
              <p className="billing-note">
                #{q.seq_id} · {q.rpm > 0 ? `RPM ${q.rpm}` : "RPM 不限"} · 范围 {formatScopeLabel(q)}
              </p>
            </div>
            <button type="button" className="billing-button" aria-label="关闭" onClick={() => dialogRef.current?.close()}>
              ✕
            </button>
          </div>

          <section className="billing-panel billing-quota-panel">
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
              <span className={`billing-badge ${status.tone}`}>{status.label}</span>
              <span className="billing-note billing-mono">
                计费请求 {formatNum(q.weekly_requests)} 次 · {formatCompact(q.weekly_tokens)} tokens
              </span>
            </div>

            <div className="billing-note" style={{ marginTop: 14 }}>
              本周剩余 / {multiple(q.multiplier_units)}
            </div>
            <div className="billing-mono" style={{ fontSize: 30, fontWeight: 700, letterSpacing: "-0.8px", marginTop: 2 }}>
              {usd(q.remaining_micro_usd)}
            </div>

            {q.limit_micro_usd !== null && (
              <div className={`billing-meter ${status.tone}`}>
                <span style={{ width: `${percentage(q)}%` }} />
              </div>
            )}

            <div className="billing-summary-row" style={{ marginTop: 8 }}>
              <span>已用 <strong className="billing-mono">{usd(q.used_micro_usd)}</strong></span>
              <span>上限 <strong className="billing-mono">{usd(q.limit_micro_usd)}</strong></span>
            </div>
            {q.overage_micro_usd > 0 && (
              <p className="billing-note" style={{ color: "var(--error-color)" }}>
                超额 {usd(q.overage_micro_usd)}
              </p>
            )}

            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, marginTop: 12, paddingTop: 12, borderTop: "1px solid var(--border-color)" }}>
              <code className="billing-mono" style={{ fontSize: 12 }}>{q.key_preview}</code>
              <div style={{ display: "flex", gap: 6 }}>
                <button type="button" className="billing-button" onClick={copyKey}>
                  {q.copyable ? "复制密钥" : "旧密钥不可复制"}
                </button>
                <button type="button" className="billing-button" disabled={rotating} onClick={rotateKey}>
                  {rotating ? "轮换中…" : "轮换密钥"}
                </button>
              </div>
            </div>
          </section>

          {detailErr && <div className="billing-error" role="alert">{detailErr}</div>}

          <section className="billing-panel">
            <div className="billing-panel-header">
              <h3>Token 用量</h3>
              <select
                className="billing-input"
                aria-label="Token 用量时间范围"
                value={hours}
                onChange={(e) => setHours(Number(e.target.value))}
              >
                {HOUR_OPTIONS.map((o) => (
                  <option key={o.value} value={o.value}>{o.label}</option>
                ))}
              </select>
            </div>
            {usageErr ? (
              <div className="billing-error" role="alert">{usageErr}</div>
            ) : !usage ? (
              <p className="billing-note">正在读取…</p>
            ) : series && series.total > 0 ? (
              <UsageHistogram item={series} range={usage} compact />
            ) : (
              <p className="billing-note">此时间范围内暂无调用。</p>
            )}
          </section>

          <section className="billing-panel">
            <h3 style={{ marginBottom: 8 }}>范围与重置</h3>
            <div className="billing-summary-row">
              <span className="billing-note">凭证档位</span>
              <span>{q.credential_group || "全部可用凭证"}</span>
            </div>
            <div className="billing-summary-row">
              <span className="billing-note">模型范围</span>
              <span>
                {q.allowed_models?.length ? `仅允许 ${q.allowed_models.join(", ")}` : "全部模型"}
                {q.blocked_models?.length ? `（禁用 ${q.blocked_models.join(", ")}）` : ""}
              </span>
            </div>
            {(q.allowed_accounts?.length || q.blocked_accounts?.length) ? (
              <div className="billing-summary-row">
                <span className="billing-note">账号限制</span>
                <span>
                  {q.allowed_accounts?.length ? `允许 ${q.allowed_accounts.join(", ")}` : ""}
                  {q.allowed_accounts?.length && q.blocked_accounts?.length ? " · " : ""}
                  {q.blocked_accounts?.length ? `禁用 ${q.blocked_accounts.join(", ")}` : ""}
                </span>
              </div>
            ) : null}
            <div className="billing-summary-row">
              <span className="billing-note">下次重置</span>
              <span className="billing-mono">{formatDateTime(q.resets_at)}</span>
            </div>
          </section>

          <section className="billing-panel">
            <h3 style={{ marginBottom: 8 }}>本周模型费用</h3>
            {!detail ? (
              <p className="billing-note">正在读取…</p>
            ) : detail.model_costs.length === 0 ? (
              <p className="billing-note">本周暂无模型消费记录。</p>
            ) : (
              detail.model_costs.map((m) => (
                <div key={m.model} className="billing-summary-row">
                  <span style={{ overflowWrap: "anywhere" }}>
                    {m.model} <span className="billing-note">· {formatNum(m.requests)} 次</span>
                  </span>
                  <strong className="billing-mono">{usd(m.cost_micro_usd)}</strong>
                </div>
              ))
            )}
          </section>

          <div className="billing-actions" style={{ marginTop: 4 }}>
            <button type="button" className="billing-button" onClick={() => dialogRef.current?.close()}>
              关闭
            </button>
            <button
              type="button"
              className="billing-button primary"
              onClick={() => {
                const target = q;
                dialogRef.current?.close();
                onEdit(target);
              }}
            >
              调整额度与规则
            </button>
          </div>
        </div>
      )}
    </dialog>
  );
}
