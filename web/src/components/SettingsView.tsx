import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { BillingSettings, LegacyImportResult, ModelPrice, QuotaView } from "../types";
import { dashboardApi } from "../api/client";
import { getSessionGeneration } from "../store/session";
import { decimalUnits, multiple, quotaLimit, usd } from "../lib/format";
import { useT } from "../i18n";

interface Props {
  toast: (msg: string) => void;
}

function emptyPrice(): ModelPrice {
  return {
    model: "",
    billing_mode: "tokens",
    input_per_million: 0,
    output_per_million: 0,
    cache_read_per_million: 0,
    cache_write_per_million: 0,
    per_call_usd: 0,
  };
}

export default function SettingsView({ toast }: Props) {
  const t = useT();
  const [settings, setSettings] = useState<BillingSettings | null>(null);
  const [tokens, setTokens] = useState<QuotaView[]>([]);
  const [baseStr, setBaseStr] = useState("50");
  const [defaultGroup, setDefaultGroup] = useState("");
  const [globalWRR, setGlobalWRR] = useState(true);
  const [models, setModels] = useState<ModelPrice[]>([]);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");

  // Legacy migration state
  const [legacyPath, setLegacyPath] = useState("/data/state/cpa-key-policy-state.json");
  const [legacyJson, setLegacyJson] = useState("");
  const [forceUnverifiedUsage, setForceUnverifiedUsage] = useState(false);
  const [overwriteExisting, setOverwriteExisting] = useState(false);
  const [importing, setImporting] = useState(false);
  const [importRes, setImportRes] = useState<LegacyImportResult | null>(null);
  const mountedRef = useRef(true);
  // Separate data-ordering sequences for settings vs. token list, paired with monotonic
  // server revision tracking and per-channel busy op IDs so concurrent Save + Import never
  // drop a committed settings.revision or strand a busy button.
  const settingsSeqRef = useRef(0);
  const tokensSeqRef = useRef(0);
  const latestRevRef = useRef(0);
  const loadOpRef = useRef(0);
  const saveOpRef = useRef(0);
  const importOpRef = useRef(0);
  const loadAbortRef = useRef<AbortController | null>(null);
  const tokensAbortRef = useRef<AbortController | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      settingsSeqRef.current += 1;
      tokensSeqRef.current += 1;
      loadOpRef.current += 1;
      saveOpRef.current += 1;
      importOpRef.current += 1;
      loadAbortRef.current?.abort();
      tokensAbortRef.current?.abort();
    };
  }, []);

  const refreshTokens = useCallback(async (startGen: number) => {
    const tSeq = ++tokensSeqRef.current;
    tokensAbortRef.current?.abort();
    const ac = new AbortController();
    tokensAbortRef.current = ac;
    const snap = await dashboardApi.listTokens(ac.signal);
    if (!mountedRef.current || ac.signal.aborted || tSeq !== tokensSeqRef.current || getSessionGeneration() !== startGen) {
      return;
    }
    setTokens(snap.data);
  }, []);

  const load = useCallback(async () => {
    const sSeq = ++settingsSeqRef.current;
    const tSeq = ++tokensSeqRef.current;
    const loadOp = ++loadOpRef.current;
    const startGen = getSessionGeneration();
    loadAbortRef.current?.abort();
    tokensAbortRef.current?.abort();
    const ac = new AbortController();
    loadAbortRef.current = ac;

    setLoading(true);
    try {
      const [cfg, snap] = await Promise.all([
        dashboardApi.settings(ac.signal),
        dashboardApi.listTokens(ac.signal),
      ]);
      if (!mountedRef.current || ac.signal.aborted || getSessionGeneration() !== startGen) return;
      if (sSeq === settingsSeqRef.current && cfg.revision >= latestRevRef.current) {
        latestRevRef.current = cfg.revision;
        setSettings(cfg);
        setBaseStr(String(cfg.base_micro_usd / 1_000_000));
        setDefaultGroup(cfg.default_credential_group || "");
        setGlobalWRR(cfg.global_weighted_round_robin);
        setModels(JSON.parse(JSON.stringify(cfg.models || [])) as ModelPrice[]);
        setError("");
      }
      if (tSeq === tokensSeqRef.current) {
        setTokens(snap.data);
      }
    } catch (e) {
      if (!mountedRef.current || ac.signal.aborted || sSeq !== settingsSeqRef.current || getSessionGeneration() !== startGen) return;
      setError(e instanceof Error ? e.message : t("settings.loadFailed"));
    } finally {
      if (mountedRef.current && loadOpRef.current === loadOp) {
        setLoading(false);
      }
    }
  }, [t]);

  useEffect(() => {
    void load();
  }, [load]);

  const baseMicroUsd = useMemo(() => {
    try {
      const u = decimalUnits(baseStr, 1_000_000, 1_000_000);
      return u > 0 ? u : null;
    } catch {
      return null;
    }
  }, [baseStr]);

  async function saveQuotaAndSchedule(e: React.FormEvent) {
    e.preventDefault();
    if (!settings || saving || !baseMicroUsd) return;
    const sSeq = ++settingsSeqRef.current;
    const saveOp = ++saveOpRef.current;
    const startGen = getSessionGeneration();
    loadAbortRef.current?.abort();
    const isSameSession = () => mountedRef.current && getSessionGeneration() === startGen;

    setSaving(true);
    setError("");
    try {
      const saved = await dashboardApi.saveSettings(
        {
          ...settings,
          base_micro_usd: baseMicroUsd,
          default_credential_group: defaultGroup.trim(),
          global_weighted_round_robin: globalWRR,
        },
        settings.revision,
      );
      if (!isSameSession()) return;
      if (sSeq === settingsSeqRef.current || saved.revision > latestRevRef.current) {
        latestRevRef.current = Math.max(latestRevRef.current, saved.revision);
        setSettings(saved);
        setBaseStr(String(saved.base_micro_usd / 1_000_000));
        setDefaultGroup(saved.default_credential_group || "");
        setGlobalWRR(saved.global_weighted_round_robin);
      }
      await refreshTokens(startGen);
      if (isSameSession()) toast(t("settings.toastQuotaSaved"));
    } catch (err) {
      if (isSameSession() && sSeq === settingsSeqRef.current) {
        setError(err instanceof Error ? err.message : t("common.saveFailed"));
      }
    } finally {
      if (mountedRef.current && saveOpRef.current === saveOp) {
        setSaving(false);
      }
    }
  }

  async function savePrices(e: React.FormEvent) {
    e.preventDefault();
    if (!settings || saving) return;
    const sSeq = ++settingsSeqRef.current;
    const saveOp = ++saveOpRef.current;
    const startGen = getSessionGeneration();
    loadAbortRef.current?.abort();
    const isSameSession = () => mountedRef.current && getSessionGeneration() === startGen;

    setSaving(true);
    setError("");
    try {
      const saved = await dashboardApi.saveSettings(
        {
          ...settings,
          models,
        },
        settings.revision,
      );
      if (!isSameSession()) return;
      if (sSeq === settingsSeqRef.current || saved.revision > latestRevRef.current) {
        latestRevRef.current = Math.max(latestRevRef.current, saved.revision);
        setSettings(saved);
        setModels(JSON.parse(JSON.stringify(saved.models || [])) as ModelPrice[]);
      }
      toast(t("settings.toastPricesSaved"));
    } catch (err) {
      if (isSameSession() && sSeq === settingsSeqRef.current) {
        setError(err instanceof Error ? err.message : t("settings.savePricesFailed"));
      }
    } finally {
      if (mountedRef.current && saveOpRef.current === saveOp) {
        setSaving(false);
      }
    }
  }

  async function runImport(e: React.FormEvent) {
    e.preventDefault();
    if (importing) return;
    const importOp = ++importOpRef.current;
    const startGen = getSessionGeneration();
    const isSameSession = () => mountedRef.current && getSessionGeneration() === startGen;

    setImporting(true);
    setError("");
    setImportRes(null);
    try {
      const res = await dashboardApi.importLegacy({
        state_file_path: legacyJson.trim() ? undefined : legacyPath.trim(),
        raw_json: legacyJson.trim() || undefined,
        overwrite_existing: overwriteExisting,
        force_import_unverified_usage: forceUnverifiedUsage,
      });
      if (!isSameSession()) return;
      if (importOpRef.current === importOp) {
        setImportRes(res);
      }
      await refreshTokens(startGen);
      if (!isSameSession()) return;
      const skippedWin = res.skipped_window_usage ?? 0;
      const skippedConf = res.skipped_conflict_usage ?? 0;
      const skippedTotal = res.skipped_usage ?? 0;
      if (skippedConf > 0 && skippedWin > 0) {
        toast(t("settings.toastImportedMixedSkippedUsage", { count: res.imported_keys, skipped: skippedTotal }));
      } else if (skippedConf > 0) {
        toast(t("settings.toastImportedConflictUsage", { count: res.imported_keys, skipped: skippedConf }));
      } else if (skippedWin > 0 || skippedTotal > 0) {
        toast(t("settings.toastImportedSkippedUsage", { count: res.imported_keys, skipped: skippedWin || skippedTotal }));
      } else {
        toast(t("settings.toastImported", { count: res.imported_keys }));
      }
    } catch (err) {
      if (isSameSession() && importOpRef.current === importOp) {
        setError(err instanceof Error ? err.message : t("settings.migrateFailed"));
      }
    } finally {
      if (mountedRef.current && importOpRef.current === importOp) {
        setImporting(false);
      }
    }
  }

  function updatePrice(idx: number, patch: Partial<ModelPrice>) {
    setModels((prev) => prev.map((m, i) => (i === idx ? { ...m, ...patch } : m)));
  }

  return (
    <div className="billing-page">
      <div className="billing-heading">
        <h1>{t("settings.title")}</h1>
        <button type="button" className="billing-button" disabled={saving} onClick={load}>
          {t("settings.reload")}
        </button>
      </div>

      {error && <div className="billing-error" role="alert">{error}</div>}
      {loading && !settings ? (
        <div className="billing-panel"><p className="billing-empty">{t("settings.loadingConfig")}</p></div>
      ) : settings ? (
        <>
          <div className="billing-two-columns">
            <form className="billing-panel" onSubmit={saveQuotaAndSchedule}>
              <h2>{t("settings.weeklyBaseTitle")}</h2>
              <label className="billing-field">
                {t("settings.baseField")}
                <input
                  className="billing-input billing-mono"
                  style={{ fontSize: 22, fontWeight: 650, maxWidth: 220, minHeight: 46 }}
                  type="number"
                  required
                  min="0.000001"
                  max="1000000"
                  step="0.000001"
                  value={baseStr}
                  onChange={(e) => setBaseStr(e.target.value)}
                />
              </label>

              {tokens.length > 0 && (
                <div className="billing-table-wrap" style={{ marginTop: 14, maxHeight: 320, overflowY: "auto" }}>
                  <table className="billing-table">
                    <thead>
                      <tr>
                        <th>{t("settings.colUser")}</th>
                        <th>{t("settings.colMult")}</th>
                        <th>{t("settings.colNewLimit")}</th>
                        <th>{t("settings.colNewRemaining")}</th>
                      </tr>
                    </thead>
                    <tbody>
                      {tokens.map((tok) => {
                        const lim = baseMicroUsd ? quotaLimit(baseMicroUsd, tok.multiplier_units) : null;
                        const rem = lim === null ? null : Math.max(0, lim - tok.used_micro_usd);
                        return (
                          <tr key={tok.token_id}>
                            <td>{tok.name}</td>
                            <td className="billing-mono">{multiple(tok.multiplier_units)}</td>
                            <td className="billing-mono">{usd(lim)}</td>
                            <td className="billing-mono">{usd(rem)}</td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}

              <div className="billing-actions">
                <button type="submit" className="billing-button primary" disabled={saving || !baseMicroUsd}>
                  {t("settings.applyQuota")}
                </button>
              </div>
            </form>

            <form className="billing-panel" onSubmit={saveQuotaAndSchedule}>
              <h2>{t("settings.scheduleTitle")}</h2>
              <div className="billing-summary-row">
                <span className="billing-note">{t("settings.resetCycle")}</span>
                <strong>{t("settings.resetValue")}</strong>
              </div>
              <div className="billing-summary-row">
                <span className="billing-note">{t("settings.timezone")}</span>
                <strong>Asia/Shanghai</strong>
              </div>
              <div className="billing-summary-row">
                <span className="billing-note">{t("settings.defaultMult")}</span>
                <strong>{t("settings.defaultMultValue")}</strong>
              </div>

              <label className="billing-field" style={{ marginTop: 14 }}>
                {t("settings.defaultGroup")}
                <input
                  className="billing-input"
                  placeholder={t("settings.defaultGroupPlaceholder")}
                  value={defaultGroup}
                  onChange={(e) => setDefaultGroup(e.target.value)}
                />
              </label>

              <label className="billing-member-check" style={{ marginTop: 10 }}>
                <input
                  type="checkbox"
                  checked={globalWRR}
                  onChange={(e) => setGlobalWRR(e.target.checked)}
                />
                {t("settings.globalWrr")}
              </label>

              <div className="billing-actions">
                <button type="submit" className="billing-button primary" disabled={saving || !baseMicroUsd}>
                  {t("settings.saveSchedule")}
                </button>
              </div>
            </form>
          </div>

          <form className="billing-panel" onSubmit={savePrices}>
            <div className="billing-panel-header">
              <div>
                <h2 style={{ margin: 0 }}>{t("settings.pricingTitle")}</h2>
                <p className="billing-note">{t("settings.pricingNote")}</p>
              </div>
              <button
                type="button"
                className="billing-button"
                onClick={() => setModels((prev) => [...prev, emptyPrice()])}
              >
                {t("settings.addModel")}
              </button>
            </div>

            <div className="billing-table-wrap price-table">
              <table className="billing-table">
                <thead>
                  <tr>
                    <th style={{ minWidth: 180 }}>{t("settings.colModelRule")}</th>
                    <th style={{ width: 110 }}>{t("settings.colBillingMode")}</th>
                    <th style={{ width: 105 }}>{t("usage.statInput")}</th>
                    <th style={{ width: 105 }}>{t("usage.statOutput")}</th>
                    <th style={{ width: 105 }}>{t("usage.statCacheRead")}</th>
                    <th style={{ width: 105 }}>{t("usage.statCacheWrite")}</th>
                    <th style={{ width: 100 }}>{t("settings.colPerCallUsd")}</th>
                    <th style={{ width: 64 }}></th>
                  </tr>
                </thead>
                <tbody>
                  {models.map((m, idx) => (
                    <tr key={idx}>
                      <td>
                        <input
                          className="billing-input billing-mono"
                          required
                          placeholder={t("settings.modelPlaceholder")}
                          value={m.model}
                          onChange={(e) => updatePrice(idx, { model: e.target.value })}
                        />
                      </td>
                      <td>
                        <select
                          className="billing-input"
                          value={m.billing_mode || "tokens"}
                          onChange={(e) => updatePrice(idx, { billing_mode: e.target.value as "tokens" | "per_call" })}
                        >
                          <option value="tokens">{t("settings.modeTokens")}</option>
                          <option value="per_call">{t("settings.modePerCall")}</option>
                        </select>
                      </td>
                      <td>
                        <input
                          className="billing-input billing-mono"
                          type="number"
                          min="0"
                          step="0.0001"
                          disabled={m.billing_mode === "per_call"}
                          value={m.input_per_million}
                          onChange={(e) => updatePrice(idx, { input_per_million: Number(e.target.value) })}
                        />
                      </td>
                      <td>
                        <input
                          className="billing-input billing-mono"
                          type="number"
                          min="0"
                          step="0.0001"
                          disabled={m.billing_mode === "per_call"}
                          value={m.output_per_million}
                          onChange={(e) => updatePrice(idx, { output_per_million: Number(e.target.value) })}
                        />
                      </td>
                      <td>
                        <input
                          className="billing-input billing-mono"
                          type="number"
                          min="0"
                          step="0.0001"
                          disabled={m.billing_mode === "per_call"}
                          value={m.cache_read_per_million}
                          onChange={(e) => updatePrice(idx, { cache_read_per_million: Number(e.target.value) })}
                        />
                      </td>
                      <td>
                        <input
                          className="billing-input billing-mono"
                          type="number"
                          min="0"
                          step="0.0001"
                          disabled={m.billing_mode === "per_call"}
                          value={m.cache_write_per_million}
                          onChange={(e) => updatePrice(idx, { cache_write_per_million: Number(e.target.value) })}
                        />
                      </td>
                      <td>
                        <input
                          className="billing-input billing-mono"
                          type="number"
                          min="0"
                          step="0.0001"
                          disabled={m.billing_mode !== "per_call"}
                          value={m.per_call_usd}
                          onChange={(e) => updatePrice(idx, { per_call_usd: Number(e.target.value) })}
                        />
                      </td>
                      <td>
                        <button
                          type="button"
                          className="billing-button text danger-text"
                          onClick={() => setModels((prev) => prev.filter((_, i) => i !== idx))}
                        >
                          {t("common.remove")}
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <div className="billing-actions">
              <span className="billing-note" style={{ marginRight: "auto" }}>
                {t("settings.revision", { rev: settings.revision })}
              </span>
              <button type="submit" className="billing-button primary" disabled={saving}>
                {t("settings.savePrices")}
              </button>
            </div>
          </form>

          <form className="billing-panel" onSubmit={runImport}>
            <h2>{t("settings.migrateTitle")}</h2>
            <p className="billing-note">{t("settings.migrateNote")}</p>
            <label className="billing-field">
              {t("settings.migratePath")}
              <input
                className="billing-input billing-mono"
                value={legacyPath}
                onChange={(e) => setLegacyPath(e.target.value)}
              />
            </label>
            <label className="billing-field">
              {t("settings.migrateJson")}
              <textarea
                className="billing-textarea"
                rows={4}
                placeholder='{"version":1,"keys":[...]}'
                value={legacyJson}
                onChange={(e) => setLegacyJson(e.target.value)}
              />
            </label>
            <div style={{ display: "grid", gap: 8, marginTop: 12 }}>
              <label className="billing-member-check">
                <input
                  type="checkbox"
                  checked={forceUnverifiedUsage}
                  onChange={(e) => setForceUnverifiedUsage(e.target.checked)}
                />
                {t("settings.migrateForceUnverified")}
              </label>
              <label className="billing-member-check">
                <input
                  type="checkbox"
                  checked={overwriteExisting}
                  onChange={(e) => setOverwriteExisting(e.target.checked)}
                />
                {t("settings.migrateOverwrite")}
              </label>
            </div>
            {importRes && (
              <div style={{ display: "grid", gap: 8, marginTop: 12 }}>
                <div className="billing-callout">
                  {t("settings.migrateSummary", {
                    imported: importRes.imported_keys,
                    skipped: importRes.skipped_keys,
                  })}
                  {(importRes.imported_usage ?? 0) > 0
                    ? ` · ${t("settings.migrateUsageImported", { count: importRes.imported_usage ?? 0 })}`
                    : ""}
                  {importRes.detected_group
                    ? ` · ${t("settings.migrateDetectedGroup", { group: importRes.detected_group })}`
                    : ""}
                  {importRes.imported_keys > 0 ? ` · ${t("settings.migrateHint")}` : ""}
                </div>
                {((importRes.skipped_window_usage ?? 0) > 0 ||
                  ((importRes.skipped_usage ?? 0) > 0 && (importRes.skipped_conflict_usage ?? 0) === 0)) && (
                  <div className="billing-error" role="status" style={{ display: "grid", gap: 4 }}>
                    <strong>
                      {t("settings.migrateUsageSkipped", {
                        count: importRes.skipped_window_usage ?? importRes.skipped_usage ?? 0,
                      })}
                    </strong>
                    <span>{t("settings.migrateUsageSkippedHint")}</span>
                  </div>
                )}
                {(importRes.skipped_conflict_usage ?? 0) > 0 && (
                  <div className="billing-error" role="status" style={{ display: "grid", gap: 4 }}>
                    <strong>
                      {t("settings.migrateUsageConflict", { count: importRes.skipped_conflict_usage ?? 0 })}
                    </strong>
                    <span>{t("settings.migrateUsageConflictHint")}</span>
                  </div>
                )}
              </div>
            )}
            <div className="billing-actions">
              <button type="submit" className="billing-button primary" disabled={importing}>
                {importing ? t("settings.migrating") : t("settings.migrateBtn")}
              </button>
            </div>
          </form>
        </>
      ) : null}
    </div>
  );
}
