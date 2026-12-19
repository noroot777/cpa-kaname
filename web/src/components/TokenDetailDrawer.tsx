import { useEffect, useRef, useState } from "react";
import type { QuotaView, TokenDetailView, UsageReportResponse } from "../types";
import { dashboardApi } from "../api/client";
import { getSessionGeneration } from "../store/session";
import {
  formatCompact,
  formatDateTime,
  formatNum,
  formatScopeLabel,
  multiple,
  percentage,
  quotaStatus,
  tokenTotal,
  usd,
} from "../lib/format";
import { useT, type MessageKey } from "../i18n";
import UsageHistogram from "./UsageHistogram";

interface Props {
  token: QuotaView | null;
  onClose: () => void;
  onEdit: (token: QuotaView) => void;
  onChanged: () => void;
  toast: (msg: string) => void;
}

const HOUR_OPTIONS: { value: number; key: MessageKey }[] = [
  { value: 1, key: "range.last1h" },
  { value: 2, key: "range.last2h" },
  { value: 6, key: "range.last6h" },
  { value: 24, key: "range.last24h" },
  { value: 168, key: "range.last7d" },
];

export default function TokenDetailDrawer({ token, onClose, onEdit, onChanged, toast }: Props) {
  const t = useT();
  const dialogRef = useRef<HTMLDialogElement>(null);
  const mountedRef = useRef(true);
  const drawerInstanceRef = useRef(0);
  const rotateOpRef = useRef(0);
  const [detail, setDetail] = useState<TokenDetailView | null>(null);
  const [detailErr, setDetailErr] = useState("");
  const [hours, setHours] = useState(2);
  const [usage, setUsage] = useState<UsageReportResponse | null>(null);
  const [usageErr, setUsageErr] = useState("");
  const [rotating, setRotating] = useState(false);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      drawerInstanceRef.current += 1;
      rotateOpRef.current += 1;
    };
  }, []);

  useEffect(() => {
    drawerInstanceRef.current += 1;
    rotateOpRef.current += 1;
    setRotating(false);
    const dlg = dialogRef.current;
    if (!dlg) return;
    if (token) {
      if (!dlg.open) dlg.showModal();
    } else if (dlg.open) {
      dlg.close();
    }
  }, [token?.token_id]);

  useEffect(() => {
    if (!token) {
      setDetail(null);
      setDetailErr("");
      return;
    }
    const ac = new AbortController();
    const startGen = getSessionGeneration();
    const instanceId = drawerInstanceRef.current;
    setDetail(null);
    setDetailErr("");
    dashboardApi
      .tokenDetail(token.token_id, ac.signal)
      .then((res) => {
        if (!mountedRef.current || ac.signal.aborted || drawerInstanceRef.current !== instanceId || getSessionGeneration() !== startGen) return;
        setDetail(res);
      })
      .catch((e) => {
        if (!mountedRef.current || ac.signal.aborted || drawerInstanceRef.current !== instanceId || getSessionGeneration() !== startGen) return;
        setDetailErr(e instanceof Error ? e.message : t("drawer.detailLoadFailed"));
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
    const startGen = getSessionGeneration();
    const instanceId = drawerInstanceRef.current;
    setUsage(null);
    setUsageErr("");
    const end = Math.floor(Date.now() / 60_000) * 60;
    dashboardApi
      .usage({ token_id: token.token_id, start_ts: end - hours * 3600, end_ts: end }, ac.signal)
      .then((res) => {
        if (!mountedRef.current || ac.signal.aborted || drawerInstanceRef.current !== instanceId || getSessionGeneration() !== startGen) return;
        setUsage(res);
      })
      .catch((e) => {
        if (!mountedRef.current || ac.signal.aborted || drawerInstanceRef.current !== instanceId || getSessionGeneration() !== startGen) return;
        setUsageErr(e instanceof Error ? e.message : t("drawer.usageLoadFailed"));
      });
    return () => ac.abort();
  }, [token?.token_id, hours]);

  const q = detail?.quota ?? token;
  const status = q ? quotaStatus(q) : null;
  const series = usage?.keys.find((k) => k.token_id === token?.token_id);
  const legacyItems = (usage?.legacy_weekly ?? []).filter((k) => k.token_id === token?.token_id);

  async function copyKey() {
    if (!q?.plain_key) {
      toast(t("drawer.toastLegacyRotate"));
      return;
    }
    try {
      await navigator.clipboard.writeText(q.plain_key);
      toast(t("tokens.toastCopied"));
    } catch {
      toast(t("common.clipboardUnavailable"));
    }
  }

  async function rotateKey() {
    if (!q || rotating) return;
    if (!window.confirm(t("drawer.rotateConfirm", { name: q.name }))) return;
    const instanceId = drawerInstanceRef.current;
    const rotateOp = ++rotateOpRef.current;
    const targetId = q.token_id;
    const startGen = getSessionGeneration();
    const isSameSession = () => mountedRef.current && getSessionGeneration() === startGen;
    const isCurrentDrawer = () => isSameSession() && drawerInstanceRef.current === instanceId;

    setRotating(true);
    try {
      const res = await dashboardApi.rotateToken(targetId);
      if (isCurrentDrawer()) {
        setDetail((prev) => (prev && prev.quota.token_id === targetId ? { ...prev, quota: res.token } : prev));
      }
      if (isSameSession()) {
        onChanged();
        if (isCurrentDrawer()) {
          try {
            await navigator.clipboard.writeText(res.plain_key);
            if (isSameSession()) toast(t("drawer.toastRotatedCopied"));
          } catch {
            if (isSameSession()) toast(t("drawer.toastRotatedKey", { key: res.plain_key }));
          }
        } else {
          toast(t("drawer.toastRotatedKey", { key: res.plain_key }));
        }
      }
    } catch (e) {
      if (isSameSession()) {
        toast(e instanceof Error ? e.message : t("drawer.rotateFailed"));
      }
    } finally {
      if (mountedRef.current && rotateOpRef.current === rotateOp) {
        setRotating(false);
      }
    }
  }

  return (
    <dialog
      ref={dialogRef}
      className="billing-dialog billing-drawer"
      aria-labelledby="drawer-token-title"
      onClose={() => {
        drawerInstanceRef.current += 1;
        rotateOpRef.current += 1;
        setRotating(false);
        onClose();
      }}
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
                #{q.seq_id} · {q.rpm > 0 ? `RPM ${q.rpm}` : t("drawer.rpmUnlimited")} · {t("drawer.scopePrefix", { scope: formatScopeLabel(q) })}
              </p>
            </div>
            <button type="button" className="billing-button" aria-label={t("common.close")} onClick={() => dialogRef.current?.close()}>
              ✕
            </button>
          </div>

          <section className="billing-panel billing-quota-panel">
            <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
              <span className={`billing-badge ${status.tone}`}>{status.label}</span>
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
            <div className="billing-mono" style={{ fontSize: 30, fontWeight: 700, letterSpacing: "-0.8px", marginTop: 2 }}>
              {usd(q.remaining_micro_usd)}
            </div>

            {q.limit_micro_usd !== null && (
              <div className={`billing-meter ${status.tone}`}>
                <span style={{ width: `${percentage(q)}%` }} />
              </div>
            )}

            <div className="billing-summary-row" style={{ marginTop: 8 }}>
              <span>{t("drawer.used")} <strong className="billing-mono">{usd(q.used_micro_usd)}</strong></span>
              <span>{t("drawer.limit")} <strong className="billing-mono">{usd(q.limit_micro_usd)}</strong></span>
            </div>
            {q.overage_micro_usd > 0 && (
              <p className="billing-note" style={{ color: "var(--error-color)" }}>
                {t("common.overage", { amount: usd(q.overage_micro_usd) })}
              </p>
            )}

            <div style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 8, marginTop: 12, paddingTop: 12, borderTop: "1px solid var(--border-color)" }}>
              <code className="billing-mono" style={{ fontSize: 12 }}>{q.key_preview}</code>
              <div style={{ display: "flex", gap: 6 }}>
                <button type="button" className="billing-button" onClick={copyKey}>
                  {q.copyable ? t("drawer.copyKey") : t("drawer.legacyNotCopyable")}
                </button>
                <button type="button" className="billing-button" disabled={rotating} onClick={rotateKey}>
                  {rotating ? t("drawer.rotating") : t("drawer.rotateKey")}
                </button>
              </div>
            </div>
          </section>

          {detailErr && <div className="billing-error" role="alert">{detailErr}</div>}

          <section className="billing-panel">
            <div className="billing-panel-header">
              <h3>{t("drawer.tokenUsage")}</h3>
              <select
                className="billing-input"
                aria-label={t("drawer.usageRangeAria")}
                value={hours}
                onChange={(e) => setHours(Number(e.target.value))}
              >
                {HOUR_OPTIONS.map((o) => (
                  <option key={o.value} value={o.value}>{t(o.key)}</option>
                ))}
              </select>
            </div>
            {usageErr ? (
              <div className="billing-error" role="alert">{usageErr}</div>
            ) : !usage ? (
              <p className="billing-note">{t("common.loading")}</p>
            ) : series && series.total > 0 ? (
              <>
                <UsageHistogram item={series} range={usage} compact />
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
            <h3 style={{ marginBottom: 8 }}>{t("drawer.scopeAndReset")}</h3>
            <div className="billing-summary-row">
              <span className="billing-note">{t("drawer.credentialGroup")}</span>
              <span>{q.credential_group || t("drawer.allCredentials")}</span>
            </div>
            <div className="billing-summary-row">
              <span className="billing-note">{t("drawer.modelScope")}</span>
              <span>
                {q.allowed_models?.length ? t("drawer.onlyAllowed", { models: q.allowed_models.join(", ") }) : t("drawer.allModels")}
                {q.blocked_models?.length ? t("drawer.blockedParen", { models: q.blocked_models.join(", ") }) : ""}
              </span>
            </div>
            {(q.allowed_accounts?.length || q.blocked_accounts?.length) ? (
              <div className="billing-summary-row">
                <span className="billing-note">{t("drawer.accountScope")}</span>
                <span>
                  {q.allowed_accounts?.length ? t("drawer.allowedPrefix", { items: q.allowed_accounts.join(", ") }) : ""}
                  {q.allowed_accounts?.length && q.blocked_accounts?.length ? " · " : ""}
                  {q.blocked_accounts?.length ? t("drawer.blockedPrefix", { items: q.blocked_accounts.join(", ") }) : ""}
                </span>
              </div>
            ) : null}
            <div className="billing-summary-row">
              <span className="billing-note">{t("drawer.nextReset")}</span>
              <span className="billing-mono">{formatDateTime(q.resets_at)}</span>
            </div>
          </section>

          <section className="billing-panel">
            <h3 style={{ marginBottom: 8 }}>{t("drawer.weeklyModelCosts")}</h3>
            {!detail ? (
              <p className="billing-note">{t("common.loading")}</p>
            ) : detail.model_costs.length === 0 ? (
              <p className="billing-note">{t("drawer.noModelCosts")}</p>
            ) : (
              detail.model_costs.map((m) => (
                <div key={m.model} className="billing-summary-row">
                  <span style={{ overflowWrap: "anywhere" }}>
                    {m.model} <span className="billing-note">· {t("common.requests", { count: formatNum(m.requests) })}</span>
                  </span>
                  <strong className="billing-mono">{usd(m.cost_micro_usd)}</strong>
                </div>
              ))
            )}
          </section>

          <div className="billing-actions" style={{ marginTop: 4 }}>
            <button type="button" className="billing-button" onClick={() => dialogRef.current?.close()}>
              {t("common.close")}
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
              {t("drawer.editQuotaRules")}
            </button>
          </div>
        </div>
      )}
    </dialog>
  );
}
