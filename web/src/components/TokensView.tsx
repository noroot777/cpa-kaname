import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { CpaAccountOption, QuotaView } from "../types";
import { dashboardApi } from "../api/client";
import {
  decimalUnits,
  formatCompact,
  formatNum,
  formatScopeLabel,
  multiple,
  parseCsvList,
  percentage,
  quotaLimit,
  quotaStatus,
  usd,
} from "../lib/format";
import { useT } from "../i18n";
import TokenDetailDrawer from "./TokenDetailDrawer";

interface Props {
  toast: (msg: string) => void;
}

const PAGE_SIZE = 25;

interface FormState {
  name: string;
  multiplier: string;
  rpm: string;
  credentialGroup: string;
  allowedModels: string;
  blockedModels: string;
  allowedAccounts: string;
}

const EMPTY_FORM: FormState = {
  name: "",
  multiplier: "1",
  rpm: "",
  credentialGroup: "",
  allowedModels: "",
  blockedModels: "",
  allowedAccounts: "",
};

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
  const [editing, setEditing] = useState<QuotaView | null>(null);
  const [deleting, setDeleting] = useState<QuotaView | null>(null);
  const [form, setForm] = useState<FormState>(EMPTY_FORM);
  const [formError, setFormError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [saving, setSaving] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);

  const [cpaAccounts, setCpaAccounts] = useState<CpaAccountOption[]>([]);
  const [cpaGroups, setCpaGroups] = useState<string[]>([]);
  const [cpaModels, setCpaModels] = useState<string[]>([]);
  const [createdPlain, setCreatedPlain] = useState<{ name: string; key: string } | null>(null);

  const formDialogRef = useRef<HTMLDialogElement>(null);
  const deleteDialogRef = useRef<HTMLDialogElement>(null);

  const load = useCallback(async () => {
    try {
      const snap = await dashboardApi.listTokens();
      setTokens(snap.data);
      setBaseMicroUsd(snap.base_micro_usd);
      setError("");
    } catch (e) {
      setError(e instanceof Error ? e.message : t("common.loadFailed"));
    } finally {
      setLoading(false);
    }
  }, [t]);

  useEffect(() => {
    void load();
  }, [load]);

  const loadDiscovery = useCallback(async () => {
    const [{ accounts, groups }, models] = await Promise.all([
      dashboardApi.fetchCpaAccounts(),
      dashboardApi.fetchCpaModels(),
    ]);
    setCpaAccounts(accounts);
    setCpaGroups(groups);
    setCpaModels(models);
  }, []);

  const openForm = useCallback(
    (tok: QuotaView | null) => {
      setSelected(null);
      setEditing(tok);
      setFormError("");
      setConflict(false);
      if (tok) {
        const hasAdv = Boolean(
          tok.rpm > 0 ||
            tok.credential_group ||
            tok.allowed_models?.length ||
            tok.blocked_models?.length ||
            tok.allowed_accounts?.length,
        );
        setShowAdvanced(hasAdv);
        setForm({
          name: tok.name,
          multiplier: String(tok.multiplier_units / 10_000),
          rpm: tok.rpm > 0 ? String(tok.rpm) : "",
          credentialGroup: tok.credential_group || "",
          allowedModels: (tok.allowed_models || []).join(", "),
          blockedModels: (tok.blocked_models || []).join(", "),
          allowedAccounts: (tok.allowed_accounts || []).join(", "),
        });
      } else {
        setShowAdvanced(false);
        setForm(EMPTY_FORM);
      }
      formDialogRef.current?.showModal();
      void loadDiscovery();
    },
    [loadDiscovery],
  );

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

  const preview = useMemo(() => {
    try {
      const units = decimalUnits(form.multiplier, 10_000, 1000);
      const limit = quotaLimit(editing?.base_micro_usd ?? baseMicroUsd, units);
      const used = editing?.used_micro_usd ?? 0;
      return {
        limit,
        used,
        remaining: limit === null ? null : Math.max(0, limit - used),
      };
    } catch {
      return null;
    }
  }, [form.multiplier, editing, baseMicroUsd]);

  function toggleCsvToken(field: "allowedModels" | "blockedModels" | "allowedAccounts", value: string) {
    setForm((prev) => {
      const cur = parseCsvList(prev[field]);
      const exists = cur.some((x) => x.toLowerCase() === value.toLowerCase());
      const next = exists
        ? cur.filter((x) => x.toLowerCase() !== value.toLowerCase())
        : [...cur, value];
      return { ...prev, [field]: next.join(", ") };
    });
  }

  async function handleSave(e: React.FormEvent) {
    e.preventDefault();
    if (saving) return;
    setSaving(true);
    setFormError("");
    setConflict(false);
    try {
      const units = decimalUnits(form.multiplier, 10_000, 1000);
      const rpm = form.rpm.trim() ? Number(form.rpm.trim()) : 0;
      if (!Number.isInteger(rpm) || rpm < 0) {
        throw new Error(t("error.rpmInteger"));
      }
      const allowedModels = parseCsvList(form.allowedModels);
      const blockedModels = parseCsvList(form.blockedModels);
      const allowedAccounts = parseCsvList(form.allowedAccounts);

      if (editing) {
        await dashboardApi.updateToken({
          id: editing.token_id,
          expected_revision: editing.revision,
          name: form.name.trim(),
          multiplier_units: units,
          rpm,
          credential_group: form.credentialGroup.trim(),
          allowed_models: allowedModels,
          blocked_models: blockedModels,
          allowed_accounts: allowedAccounts,
          allow_models_endpoint: true,
        });
        formDialogRef.current?.close();
        await load();
        toast(t("tokens.toastSaved"));
      } else {
        const res = await dashboardApi.createToken({
          name: form.name.trim(),
          multiplier_units: units,
          rpm,
          credential_group: form.credentialGroup.trim(),
          allowed_models: allowedModels,
          blocked_models: blockedModels,
          allowed_accounts: allowedAccounts,
          allow_models_endpoint: true,
        });
        formDialogRef.current?.close();
        await load();
        setCreatedPlain({ name: res.token.name, key: res.plain_key });
        try {
          await navigator.clipboard.writeText(res.plain_key);
          toast(t("tokens.toastCreatedCopied"));
        } catch {
          toast(t("tokens.toastCreated"));
        }
      }
    } catch (err) {
      const e2 = err as Error & { status?: number };
      if (e2.status === 409) setConflict(true);
      setFormError(e2.message || t("common.saveFailed"));
    } finally {
      setSaving(false);
    }
  }

  async function toggleStatus(tok: QuotaView) {
    if (saving) return;
    setSaving(true);
    try {
      await dashboardApi.updateToken({
        id: tok.token_id,
        expected_revision: tok.revision,
        status: tok.status === "active" ? "disabled" : "active",
      });
      await load();
      toast(
        tok.status === "active"
          ? t("tokens.toastDisabled", { name: tok.name })
          : t("tokens.toastEnabled", { name: tok.name }),
      );
    } catch (e) {
      toast(e instanceof Error ? e.message : t("common.actionFailed"));
    } finally {
      setSaving(false);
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
    setSaving(true);
    try {
      await dashboardApi.deleteToken(deleting.token_id);
      deleteDialogRef.current?.close();
      setDeleting(null);
      await load();
      toast(t("tokens.toastDeleted"));
    } catch (e) {
      toast(e instanceof Error ? e.message : t("common.deleteFailed"));
    } finally {
      setSaving(false);
    }
  }

  async function reloadEditing() {
    const id = editing?.token_id;
    await load();
    const snap = await dashboardApi.listTokens();
    const latest = snap.data.find((tok) => tok.token_id === id);
    if (!latest) {
      setFormError(t("tokens.deletedDuringEdit"));
      return;
    }
    formDialogRef.current?.close();
    openForm(latest);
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

      {/* Create / Edit Modal */}
      <dialog ref={formDialogRef} className="billing-dialog" aria-labelledby="token-form-title">
        <h2 id="token-form-title">{editing ? t("tokens.modalEditTitle") : t("tokens.modalCreateTitle")}</h2>
        <form onSubmit={handleSave}>
          <div className="billing-grid-2">
            <label className="billing-field" style={{ margin: 0 }}>
              {t("tokens.fieldName")}
              <input
                className="billing-input"
                required
                maxLength={120}
                value={form.name}
                placeholder={t("tokens.fieldNamePlaceholder")}
                onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
              />
            </label>
            <label className="billing-field" style={{ margin: 0 }}>
              {t("tokens.fieldMultiplier")}
              <input
                className="billing-input billing-mono"
                required
                type="number"
                min="0"
                max="1000"
                step="0.0001"
                value={form.multiplier}
                onChange={(e) => setForm((f) => ({ ...f, multiplier: e.target.value }))}
              />
              <small>{t("tokens.fieldMultiplierHint")}</small>
            </label>
          </div>

          {preview && (
            <div className="billing-callout" style={{ marginTop: 14 }}>
              {t("tokens.previewLimit")} <strong className="billing-mono">{usd(preview.limit)}</strong> ·{" "}
              {t("tokens.previewUsed")} <strong className="billing-mono">{usd(preview.used)}</strong> ·{" "}
              {t("tokens.previewRemaining")} <strong className="billing-mono">{usd(preview.remaining)}</strong>
            </div>
          )}

          <div style={{ marginTop: 14 }}>
            <button
              type="button"
              className="billing-button text"
              style={{ paddingLeft: 0 }}
              onClick={() => setShowAdvanced((v) => !v)}
            >
              {showAdvanced ? t("tokens.advancedHide") : t("tokens.advancedShow")}
            </button>
          </div>

          {showAdvanced && (
            <div style={{ marginTop: 6, paddingTop: 10, borderTop: "1px solid var(--border-color)" }}>
              <div className="billing-grid-2">
                <label className="billing-field" style={{ margin: 0 }}>
                  {t("tokens.fieldRpm")}
                  <input
                    className="billing-input billing-mono"
                    type="number"
                    min="0"
                    step="1"
                    placeholder={t("tokens.fieldRpmPlaceholder")}
                    value={form.rpm}
                    onChange={(e) => setForm((f) => ({ ...f, rpm: e.target.value }))}
                  />
                </label>
                <label className="billing-field" style={{ margin: 0 }}>
                  {t("tokens.fieldGroup")}
                  <input
                    className="billing-input"
                    list="cpa-group-options"
                    placeholder={t("tokens.fieldGroupPlaceholder")}
                    value={form.credentialGroup}
                    onChange={(e) => setForm((f) => ({ ...f, credentialGroup: e.target.value }))}
                  />
                  <datalist id="cpa-group-options">
                    {cpaGroups.map((g) => (
                      <option key={g} value={g} />
                    ))}
                  </datalist>
                </label>
              </div>

              <label className="billing-field">
                {t("tokens.fieldAllowedModels")}
                <input
                  className="billing-input billing-mono"
                  value={form.allowedModels}
                  onChange={(e) => setForm((f) => ({ ...f, allowedModels: e.target.value }))}
                />
                {cpaModels.length > 0 && (
                  <div className="chip-pool">
                    {cpaModels.slice(0, 18).map((m) => {
                      const active = parseCsvList(form.allowedModels).some((x) => x.toLowerCase() === m.toLowerCase());
                      return (
                        <button
                          key={m}
                          type="button"
                          className="chip-btn billing-mono"
                          aria-pressed={active}
                          onClick={() => toggleCsvToken("allowedModels", m)}
                        >
                          {m}
                        </button>
                      );
                    })}
                  </div>
                )}
              </label>

              <label className="billing-field">
                {t("tokens.fieldBlockedModels")}
                <input
                  className="billing-input billing-mono"
                  value={form.blockedModels}
                  onChange={(e) => setForm((f) => ({ ...f, blockedModels: e.target.value }))}
                />
              </label>

              <label className="billing-field">
                {t("tokens.fieldAllowedAccounts")}
                <input
                  className="billing-input"
                  value={form.allowedAccounts}
                  onChange={(e) => setForm((f) => ({ ...f, allowedAccounts: e.target.value }))}
                />
                {cpaAccounts.length > 0 && (
                  <div className="chip-pool">
                    {cpaAccounts.slice(0, 16).map((a) => {
                      const val = a.email || a.id;
                      const active = parseCsvList(form.allowedAccounts).some((x) => x.toLowerCase() === val.toLowerCase());
                      return (
                        <button
                          key={a.id}
                          type="button"
                          className="chip-btn"
                          aria-pressed={active}
                          onClick={() => toggleCsvToken("allowedAccounts", val)}
                        >
                          {val}
                          {a.group ? <span style={{ opacity: 0.65 }}>({a.group})</span> : null}
                        </button>
                      );
                    })}
                  </div>
                )}
              </label>
            </div>
          )}

          {formError && (
            <div className="billing-error" role="alert" style={{ marginTop: 14 }}>
              <span>{formError}</span>
              {conflict && editing && (
                <button type="button" className="billing-button" onClick={reloadEditing}>
                  {t("tokens.reloadBtn")}
                </button>
              )}
            </div>
          )}

          <div className="billing-actions">
            <button type="button" className="billing-button" disabled={saving} onClick={() => formDialogRef.current?.close()}>
              {t("common.cancel")}
            </button>
            <button type="submit" className="billing-button primary" disabled={saving}>
              {saving ? t("tokens.saving") : t("tokens.saveApply")}
            </button>
          </div>
        </form>
      </dialog>

      {/* Delete Confirmation Modal */}
      <dialog ref={deleteDialogRef} className="billing-dialog" style={{ width: "min(440px, calc(100% - 28px))" }} aria-labelledby="delete-title">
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
