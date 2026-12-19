import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { QuotaView } from "../types";
import { dashboardApi } from "../api/client";
import { getSessionGeneration } from "../store/session";
import {
  formatCompact,
  formatNum,
  formatScopeLabel,
  multiple,
  percentage,
  quotaStatus,
  usd,
} from "../lib/format";
import { useT } from "../i18n";
import TokenDetailDrawer from "./TokenDetailDrawer";
import TokenFormDialog from "./TokenFormDialog";

interface Props {
  toast: (msg: string) => void;
}

const PAGE_SIZE = 25;

export default function TokensView({ toast }: Props) {
  const t = useT();
  const [tokens, setTokens] = useState<QuotaView[]>([]);
  const [baseMicroUsd, setBaseMicroUsd] = useState(50_000_000);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [search, setSearch] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [page, setPage] = useState(1);

  const [selected, setSelected] = useState<QuotaView | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaView | null>(null);
  const [deleting, setDeleting] = useState<QuotaView | null>(null);
  const [saving, setSaving] = useState(false);
  const [createdPlain, setCreatedPlain] = useState<{ name: string; key: string } | null>(null);

  const deleteDialogRef = useRef<HTMLDialogElement>(null);
  const mountedRef = useRef(true);
  const deleteInstanceRef = useRef(0);
  const savingOpRef = useRef(0);
  const loadSeqRef = useRef(0);
  const loadAbortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      deleteInstanceRef.current += 1;
      savingOpRef.current += 1;
      loadSeqRef.current += 1;
      loadAbortRef.current?.abort();
    };
  }, []);

  const load = useCallback(async () => {
    loadSeqRef.current += 1;
    const seq = loadSeqRef.current;
    const startGen = getSessionGeneration();
    loadAbortRef.current?.abort();
    const ac = new AbortController();
    loadAbortRef.current = ac;

    try {
      const snap = await dashboardApi.listTokens(ac.signal);
      if (!mountedRef.current || ac.signal.aborted || seq !== loadSeqRef.current || getSessionGeneration() !== startGen) return;
      setTokens(snap.data);
      setBaseMicroUsd(snap.base_micro_usd);
      setError("");
    } catch (e) {
      if (!mountedRef.current || ac.signal.aborted || seq !== loadSeqRef.current || getSessionGeneration() !== startGen) return;
      setError(e instanceof Error ? e.message : t("common.loadFailed"));
    } finally {
      if (mountedRef.current && seq === loadSeqRef.current) {
        setLoading(false);
      }
    }
  }, [t]);

  useEffect(() => {
    void load();
  }, [load]);

  const openForm = useCallback((tok: QuotaView | null) => {
    setSelected(null);
    setEditing(tok);
    setFormOpen(true);
  }, []);

  const filtered = useMemo(() => {
    const q = search.trim().toLowerCase();
    return tokens.filter((tok) => {
      const matchQuery =
        !q ||
        tok.name.toLowerCase().includes(q) ||
        `#${tok.seq_id}`.includes(q) ||
        tok.token_id.toLowerCase().includes(q) ||
        tok.key_preview.toLowerCase().includes(q);
      const matchStatus = !statusFilter || quotaStatus(tok).tone === statusFilter;
      return matchQuery && matchStatus;
    });
  }, [tokens, search, statusFilter]);

  const pageCount = Math.max(1, Math.ceil(filtered.length / PAGE_SIZE));
  const safePage = Math.min(page, pageCount);
  const visible = filtered.slice((safePage - 1) * PAGE_SIZE, safePage * PAGE_SIZE);

  async function toggleStatus(tok: QuotaView) {
    if (saving) return;
    const op = ++savingOpRef.current;
    const startGen = getSessionGeneration();
    setSaving(true);
    try {
      await dashboardApi.updateToken({
        id: tok.token_id,
        expected_revision: tok.revision,
        status: tok.status === "active" ? "disabled" : "active",
      });
      if (!mountedRef.current || getSessionGeneration() !== startGen) return;
      await load();
      if (!mountedRef.current || getSessionGeneration() !== startGen) return;
      toast(
        tok.status === "active"
          ? t("tokens.toastDisabled", { name: tok.name })
          : t("tokens.toastEnabled", { name: tok.name }),
      );
    } catch (e) {
      if (!mountedRef.current || getSessionGeneration() !== startGen) return;
      toast(e instanceof Error ? e.message : t("common.actionFailed"));
    } finally {
      if (mountedRef.current && savingOpRef.current === op) {
        setSaving(false);
      }
    }
  }

  async function copyToken(tok: QuotaView) {
    if (!tok.plain_key) {
      toast(t("tokens.toastNoPlaintext"));
      return;
    }
    try {
      await navigator.clipboard.writeText(tok.plain_key);
      toast(t("tokens.toastCopied"));
    } catch {
      toast(t("common.clipboardUnavailable"));
    }
  }

  async function confirmDelete() {
    if (!deleting || saving) return;
    const targetId = deleting.token_id;
    const delInstance = deleteInstanceRef.current;
    const op = ++savingOpRef.current;
    const startGen = getSessionGeneration();
    const isSameSession = () => mountedRef.current && getSessionGeneration() === startGen;
    const isCurrentDialog = () => isSameSession() && deleteInstanceRef.current === delInstance;

    setSaving(true);
    try {
      await dashboardApi.deleteToken(targetId);
      if (isCurrentDialog()) {
        deleteDialogRef.current?.close();
        setDeleting(null);
      }
      if (isSameSession()) {
        await load();
        if (isSameSession()) toast(t("tokens.toastDeleted"));
      }
    } catch (e) {
      if (isSameSession()) {
        toast(e instanceof Error ? e.message : t("common.deleteFailed"));
      }
    } finally {
      if (mountedRef.current && savingOpRef.current === op) {
        setSaving(false);
      }
    }
  }

  return (
    <div className="billing-page">
      <div className="billing-heading">
        <h1>{t("tokens.title")}</h1>
        <button type="button" className="billing-button primary" onClick={() => openForm(null)}>
          {t("tokens.createBtn")}
        </button>
      </div>

      <div className="billing-callout">
        {t("tokens.calloutPrefix")}
        <strong className="billing-mono">{usd(baseMicroUsd)}</strong>
        {t("tokens.calloutSuffix")}
      </div>

      {createdPlain && (
        <div className="billing-callout created-banner">
          <div>
            <strong>{createdPlain.name}</strong> {t("tokens.newKeyLabel")}{" "}
            <code className="billing-mono">{createdPlain.key}</code>
          </div>
          <div style={{ display: "flex", gap: 6 }}>
            <button
              type="button"
              className="billing-button"
              onClick={async () => {
                try {
                  await navigator.clipboard.writeText(createdPlain.key);
                  toast(t("tokens.toastCopiedKey"));
                } catch {
                  toast(t("common.clipboardUnavailable"));
                }
              }}
            >
              {t("common.copy")}
            </button>
            <button type="button" className="billing-button text" onClick={() => setCreatedPlain(null)}>
              {t("common.close")}
            </button>
          </div>
        </div>
      )}

      {error && (
        <div className="billing-error" role="alert">
          <span>{error}</span>
          <button type="button" className="billing-button text" onClick={load}>
            {t("common.retry")}
          </button>
        </div>
      )}

      <section className="billing-panel">
        <div className="billing-toolbar">
          <input
            className="billing-input"
            style={{ width: 220 }}
            value={search}
            aria-label={t("tokens.searchAria")}
            placeholder={t("tokens.searchPlaceholder")}
            onChange={(e) => {
              setSearch(e.target.value);
              setPage(1);
            }}
          />
          <select
            className="billing-input"
            aria-label={t("tokens.statusAria")}
            value={statusFilter}
            onChange={(e) => {
              setStatusFilter(e.target.value);
              setPage(1);
            }}
          >
            <option value="">{t("status.all")}</option>
            <option value="success">{t("status.active")}</option>
            <option value="warning">{t("status.nearLimit")}</option>
            <option value="danger">{t("status.exhausted")}</option>
            <option value="neutral">{t("status.disabled")}</option>
          </select>
          <button type="button" className="billing-button" onClick={load}>
            {t("common.refresh")}
          </button>
          <span className="billing-note">{t("tokens.count", { count: filtered.length })}</span>
        </div>

        {loading ? (
          <p className="billing-empty">{t("common.loading")}</p>
        ) : visible.length === 0 ? (
          <p className="billing-empty">
            {tokens.length === 0 ? t("tokens.emptyNone") : t("tokens.emptyFiltered")}
          </p>
        ) : (
          <div className="billing-table-wrap">
            <table className="billing-table">
              <thead>
                <tr>
                  <th>{t("tokens.colToken")}</th>
                  <th>{t("tokens.colStatus")}</th>
                  <th>{t("tokens.colMultiplier")}</th>
                  <th>{t("tokens.colUsageLimit")}</th>
                  <th>{t("tokens.colRemaining")}</th>
                  <th>{t("tokens.colScope")}</th>
                  <th>{t("tokens.colActions")}</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((tok) => {
                  const st = quotaStatus(tok);
                  return (
                    <tr key={tok.token_id}>
                      <td>
                        <button type="button" className="billing-token-person" onClick={() => setSelected(tok)}>
                          <span className="console-avatar">{(tok.name || t("common.tokenFallbackInitial"))[0]}</span>
                          <span>
                            <strong>{tok.name}</strong>
                            <small className="billing-mono">
                              #{tok.seq_id} · {tok.key_preview}
                            </small>
                          </span>
                        </button>
                      </td>
                      <td>
                        <span className={`billing-badge ${st.tone}`}>{st.label}</span>
                      </td>
                      <td className="billing-mono">
                        {multiple(tok.multiplier_units)}
                        {tok.rpm > 0 && <small>RPM {tok.rpm}</small>}
                      </td>
                      <td className="billing-mono">
                        {usd(tok.used_micro_usd)} / {usd(tok.limit_micro_usd)}
                        <small>
                          {t("common.billedRequests", {
                            count: formatNum(tok.weekly_requests),
                            tokens: formatCompact(tok.weekly_tokens),
                          })}
                        </small>
                        {tok.limit_micro_usd !== null && (
                          <div className={`billing-meter ${st.tone}`}>
                            <span style={{ width: `${percentage(tok)}%` }} />
                          </div>
                        )}
                      </td>
                      <td className="billing-mono">
                        {usd(tok.remaining_micro_usd)}
                        {tok.overage_micro_usd > 0 && (
                          <small>{t("common.overage", { amount: usd(tok.overage_micro_usd) })}</small>
                        )}
                      </td>
                      <td>
                        <span className="billing-badge">{formatScopeLabel(tok)}</span>
                      </td>
                      <td>
                        <div className="token-actions">
                          <button type="button" className="billing-button text" onClick={() => openForm(tok)}>
                            {t("common.edit")}
                          </button>
                          <button
                            type="button"
                            className="billing-button text"
                            disabled={!tok.copyable}
                            title={tok.copyable ? t("tokens.copyKeyTitle") : t("tokens.noPlaintextTitle")}
                            onClick={() => copyToken(tok)}
                          >
                            {tok.copyable ? t("common.copy") : t("tokens.noPlaintext")}
                          </button>
                          <button type="button" className="billing-button text" disabled={saving} onClick={() => toggleStatus(tok)}>
                            {tok.status === "active" ? t("common.disable") : t("common.enable")}
                          </button>
                          <button
                            type="button"
                            className="billing-button text danger-text"
                            onClick={() => {
                              deleteInstanceRef.current += 1;
                              savingOpRef.current += 1;
                              setSaving(false);
                              setDeleting(tok);
                              deleteDialogRef.current?.showModal();
                            }}
                          >
                            {t("common.delete")}
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}

        <div className="billing-pagination">
          <span>{t("tokens.resetSchedule")}</span>
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <button type="button" className="billing-button" disabled={safePage <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>
              {t("common.prevPage")}
            </button>
            <span className="billing-mono">
              {safePage} / {pageCount}
            </span>
            <button type="button" className="billing-button" disabled={safePage >= pageCount} onClick={() => setPage((p) => Math.min(pageCount, p + 1))}>
              {t("common.nextPage")}
            </button>
          </div>
        </div>
      </section>

      <TokenDetailDrawer
        token={selected}
        onClose={() => setSelected(null)}
        onEdit={(tok) => openForm(tok)}
        onChanged={load}
        toast={toast}
      />

      <TokenFormDialog
        open={formOpen}
        editing={editing}
        baseMicroUsd={baseMicroUsd}
        onClose={() => setFormOpen(false)}
        onReloadTokens={load}
        onCreated={setCreatedPlain}
        onReplaceEditing={(latest) => setEditing(latest)}
        toast={toast}
      />

      {/* Delete Confirmation Modal */}
      <dialog
        ref={deleteDialogRef}
        className="billing-dialog"
        style={{ width: "min(440px, calc(100% - 28px))" }}
        aria-labelledby="delete-title"
        onClose={() => {
          deleteInstanceRef.current += 1;
          savingOpRef.current += 1;
          setSaving(false);
          setDeleting(null);
        }}
      >
        <h2 id="delete-title">{t("tokens.deleteTitle", { name: deleting?.name || t("tokens.deleteFallbackName") })}</h2>
        <p className="billing-note">{t("tokens.deleteHint")}</p>
        <div className="billing-actions">
          <button type="button" className="billing-button" disabled={saving} onClick={() => deleteDialogRef.current?.close()}>
            {t("common.cancel")}
          </button>
          <button type="button" className="billing-button danger" disabled={saving} onClick={confirmDelete}>
            {t("tokens.deleteConfirm")}
          </button>
        </div>
      </dialog>
    </div>
  );
}
