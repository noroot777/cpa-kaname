import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { CpaAccountOption, QuotaView } from "../types";
import { dashboardApi } from "../api/client";
import { getSessionGeneration } from "../store/session";
import { decimalUnits, parseCsvList, quotaLimit, usd } from "../lib/format";
import { useT } from "../i18n";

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

interface Props {
  open: boolean;
  editing: QuotaView | null;
  baseMicroUsd: number;
  onClose: () => void;
  onReloadTokens: () => Promise<void>;
  onCreated: (created: { name: string; key: string }) => void;
  onReplaceEditing: (latest: QuotaView) => void;
  toast: (msg: string) => void;
}

export default function TokenFormDialog({
  open,
  editing,
  baseMicroUsd,
  onClose,
  onReloadTokens,
  onCreated,
  onReplaceEditing,
  toast,
}: Props) {
  const t = useT();
  const dialogRef = useRef<HTMLDialogElement>(null);
  const mountedRef = useRef(true);
  // Monotonic identity for each dialog session (open / close / target switch).
  // Late saves or conflict reloads from a closed/replaced form MUST NOT close or mutate the active form.
  const formInstanceRef = useRef(0);
  const saveOpRef = useRef(0);
  const discoveryAbortRef = useRef<AbortController | null>(null);
  const reloadAbortRef = useRef<AbortController | null>(null);

  const [form, setForm] = useState<FormState>(EMPTY_FORM);
  const [formError, setFormError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [saving, setSaving] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [cpaAccounts, setCpaAccounts] = useState<CpaAccountOption[]>([]);
  const [cpaGroups, setCpaGroups] = useState<string[]>([]);
  const [cpaModels, setCpaModels] = useState<string[]>([]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      formInstanceRef.current += 1;
      saveOpRef.current += 1;
      discoveryAbortRef.current?.abort();
      reloadAbortRef.current?.abort();
    };
  }, []);

  const loadDiscovery = useCallback(async (instanceId: number, startGen: number) => {
    discoveryAbortRef.current?.abort();
    const ac = new AbortController();
    discoveryAbortRef.current = ac;
    const [{ accounts, groups }, models] = await Promise.all([
      dashboardApi.fetchCpaAccounts(ac.signal),
      dashboardApi.fetchCpaModels(ac.signal),
    ]);
    if (
      !mountedRef.current ||
      ac.signal.aborted ||
      formInstanceRef.current !== instanceId ||
      getSessionGeneration() !== startGen
    ) {
      return;
    }
    setCpaAccounts(accounts);
    setCpaGroups(groups);
    setCpaModels(models);
  }, []);

  useEffect(() => {
    const dlg = dialogRef.current;
    if (!dlg) return;
    formInstanceRef.current += 1;
    saveOpRef.current += 1;
    const instanceId = formInstanceRef.current;
    const startGen = getSessionGeneration();
    reloadAbortRef.current?.abort();

    if (open) {
      setSaving(false);
      setFormError("");
      setConflict(false);
      if (editing) {
        const hasAdv = Boolean(
          editing.rpm > 0 ||
            editing.credential_group ||
            editing.allowed_models?.length ||
            editing.blocked_models?.length ||
            editing.allowed_accounts?.length,
        );
        setShowAdvanced(hasAdv);
        setForm({
          name: editing.name,
          multiplier: String(editing.multiplier_units / 10_000),
          rpm: editing.rpm > 0 ? String(editing.rpm) : "",
          credentialGroup: editing.credential_group || "",
          allowedModels: (editing.allowed_models || []).join(", "),
          blockedModels: (editing.blocked_models || []).join(", "),
          allowedAccounts: (editing.allowed_accounts || []).join(", "),
        });
      } else {
        setShowAdvanced(false);
        setForm(EMPTY_FORM);
      }
      if (!dlg.open) dlg.showModal();
      void loadDiscovery(instanceId, startGen);
    } else if (dlg.open) {
      dlg.close();
    }
    return () => {
      discoveryAbortRef.current?.abort();
      reloadAbortRef.current?.abort();
    };
  }, [open, editing, loadDiscovery]);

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
    const instanceId = formInstanceRef.current;
    const saveOp = ++saveOpRef.current;
    const startGen = getSessionGeneration();
    const isCurrentForm = () =>
      mountedRef.current &&
      formInstanceRef.current === instanceId &&
      getSessionGeneration() === startGen;
    const isSameSession = () => mountedRef.current && getSessionGeneration() === startGen;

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
        // Omit allow_models_endpoint on edit so pre-existing per-token permission is preserved.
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
        });
        if (isCurrentForm()) {
          dialogRef.current?.close();
        }
        if (isSameSession()) {
          void onReloadTokens();
          toast(t("tokens.toastSaved"));
        }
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
        if (isCurrentForm()) {
          dialogRef.current?.close();
        }
        if (isSameSession()) {
          void onReloadTokens();
          onCreated({ name: res.token.name, key: res.plain_key });
          if (isCurrentForm()) {
            try {
              await navigator.clipboard.writeText(res.plain_key);
              if (isSameSession()) toast(t("tokens.toastCreatedCopied"));
            } catch {
              if (isSameSession()) toast(t("tokens.toastCreated"));
            }
          } else {
            toast(t("tokens.toastCreated"));
          }
        }
      }
    } catch (err) {
      if (!isCurrentForm()) return;
      const e2 = err as Error & { status?: number };
      if (e2.status === 409) setConflict(true);
      setFormError(e2.message || t("common.saveFailed"));
    } finally {
      if (mountedRef.current && saveOpRef.current === saveOp) {
        setSaving(false);
      }
    }
  }

  async function reloadEditing() {
    const id = editing?.token_id;
    const instanceId = formInstanceRef.current;
    const startGen = getSessionGeneration();
    const isCurrentForm = () =>
      mountedRef.current &&
      formInstanceRef.current === instanceId &&
      getSessionGeneration() === startGen;

    reloadAbortRef.current?.abort();
    const ac = new AbortController();
    reloadAbortRef.current = ac;

    try {
      await onReloadTokens();
      if (ac.signal.aborted || !isCurrentForm()) return;
      const snap = await dashboardApi.listTokens(ac.signal);
      if (ac.signal.aborted || !isCurrentForm()) return;
      const latest = snap.data.find((tok) => tok.token_id === id);
      if (!latest) {
        setFormError(t("tokens.deletedDuringEdit"));
        return;
      }
      onReplaceEditing(latest);
    } catch (err) {
      if (ac.signal.aborted || !isCurrentForm()) return;
      setFormError(err instanceof Error ? err.message : t("common.loadFailed"));
    }
  }

  function handleDialogClose() {
    formInstanceRef.current += 1;
    saveOpRef.current += 1;
    setSaving(false);
    onClose();
  }

  return (
    <dialog ref={dialogRef} className="billing-dialog" aria-labelledby="token-form-title" onClose={handleDialogClose}>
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
          <button type="button" className="billing-button" disabled={saving} onClick={() => dialogRef.current?.close()}>
            {t("common.cancel")}
          </button>
          <button type="submit" className="billing-button primary" disabled={saving}>
            {saving ? t("tokens.saving") : t("tokens.saveApply")}
          </button>
        </div>
      </form>
    </dialog>
  );
}
