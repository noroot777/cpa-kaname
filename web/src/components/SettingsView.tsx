import { useCallback, useEffect, useMemo, useState } from "react";
import type { BillingSettings, LegacyImportResult, ModelPrice, QuotaView } from "../types";
import { dashboardApi } from "../api/client";
import { decimalUnits, multiple, quotaLimit, usd } from "../lib/format";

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
  const [importing, setImporting] = useState(false);
  const [importRes, setImportRes] = useState<LegacyImportResult | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    try {
      const [cfg, snap] = await Promise.all([dashboardApi.settings(), dashboardApi.listTokens()]);
      setSettings(cfg);
      setBaseStr(String(cfg.base_micro_usd / 1_000_000));
      setDefaultGroup(cfg.default_credential_group || "");
      setGlobalWRR(cfg.global_weighted_round_robin);
      setModels(JSON.parse(JSON.stringify(cfg.models || [])) as ModelPrice[]);
      setTokens(snap.data);
      setError("");
    } catch (e) {
      setError(e instanceof Error ? e.message : "读取设置失败");
    } finally {
      setLoading(false);
    }
  }, []);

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
      setSettings(saved);
      const snap = await dashboardApi.listTokens();
      setTokens(snap.data);
      toast("周额度基准与调度规则已生效");
    } catch (err) {
      setError(err instanceof Error ? err.message : "保存失败");
    } finally {
      setSaving(false);
    }
  }

  async function savePrices(e: React.FormEvent) {
    e.preventDefault();
    if (!settings || saving) return;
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
      setSettings(saved);
      setModels(JSON.parse(JSON.stringify(saved.models || [])) as ModelPrice[]);
      toast("模型计价表已保存，后续请求按新单价计费");
    } catch (err) {
      setError(err instanceof Error ? err.message : "保存模型价表失败");
    } finally {
      setSaving(false);
    }
  }

  async function runImport(e: React.FormEvent) {
    e.preventDefault();
    if (importing) return;
    setImporting(true);
    setError("");
    setImportRes(null);
    try {
      const res = await dashboardApi.importLegacy({
        state_file_path: legacyJson.trim() ? undefined : legacyPath.trim(),
        raw_json: legacyJson.trim() || undefined,
      });
      setImportRes(res);
      const snap = await dashboardApi.listTokens();
      setTokens(snap.data);
      toast(`已导入 ${res.imported_keys} 个令牌`);
    } catch (err) {
      setError(err instanceof Error ? err.message : "导入失败");
    } finally {
      setImporting(false);
    }
  }

  function updatePrice(idx: number, patch: Partial<ModelPrice>) {
    setModels((prev) => prev.map((m, i) => (i === idx ? { ...m, ...patch } : m)));
  }

  return (
    <div className="billing-page">
      <div className="billing-heading">
        <h1>计费与调度设置</h1>
        <button type="button" className="billing-button" disabled={saving} onClick={load}>
          重新读取
        </button>
      </div>

      {error && <div className="billing-error" role="alert">{error}</div>}
      {loading && !settings ? (
        <div className="billing-panel"><p className="billing-empty">正在读取配置…</p></div>
      ) : settings ? (
        <>
          <div className="billing-two-columns">
            <form className="billing-panel" onSubmit={saveQuotaAndSchedule}>
              <h2>每周额度基准</h2>
              <label className="billing-field">
                1x 对应的美元额度 / 周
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
                        <th>人员</th>
                        <th>倍数</th>
                        <th>新周额度</th>
                        <th>新剩余</th>
                      </tr>
                    </thead>
                    <tbody>
                      {tokens.map((t) => {
                        const lim = baseMicroUsd ? quotaLimit(baseMicroUsd, t.multiplier_units) : null;
                        const rem = lim === null ? null : Math.max(0, lim - t.used_micro_usd);
                        return (
                          <tr key={t.token_id}>
                            <td>{t.name}</td>
                            <td className="billing-mono">{multiple(t.multiplier_units)}</td>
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
                  应用额度调整
                </button>
              </div>
            </form>

            <form className="billing-panel" onSubmit={saveQuotaAndSchedule}>
              <h2>周期与默认调度</h2>
              <div className="billing-summary-row">
                <span className="billing-note">统一重置</span>
                <strong>每周一 00:00</strong>
              </div>
              <div className="billing-summary-row">
                <span className="billing-note">时区</span>
                <strong>Asia/Shanghai</strong>
              </div>
              <div className="billing-summary-row">
                <span className="billing-note">新令牌默认</span>
                <strong>1x（0x 为不限额）</strong>
              </div>

              <label className="billing-field" style={{ marginTop: 14 }}>
                新令牌默认凭证档位
                <input
                  className="billing-input"
                  placeholder="留空不限（例如 pro）"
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
                全局平滑加权轮询
              </label>

              <div className="billing-actions">
                <button type="submit" className="billing-button primary" disabled={saving || !baseMicroUsd}>
                  保存调度设置
                </button>
              </div>
            </form>
          </div>

          <form className="billing-panel" onSubmit={savePrices}>
            <div className="billing-panel-header">
              <div>
                <h2 style={{ margin: 0 }}>模型计价表</h2>
                <p className="billing-note">支持精确 ID、去日期匹配及前缀通配符（如 gpt-5*）；单价为每百万 Token 美元。</p>
              </div>
              <button
                type="button"
                className="billing-button"
                onClick={() => setModels((prev) => [...prev, emptyPrice()])}
              >
                ＋ 添加模型
              </button>
            </div>

            <div className="billing-table-wrap price-table">
              <table className="billing-table">
                <thead>
                  <tr>
                    <th style={{ minWidth: 180 }}>模型规则</th>
                    <th style={{ width: 110 }}>方式</th>
                    <th style={{ width: 105 }}>普通输入</th>
                    <th style={{ width: 105 }}>输出</th>
                    <th style={{ width: 105 }}>缓存读取</th>
                    <th style={{ width: 105 }}>缓存写入</th>
                    <th style={{ width: 100 }}>按次 USD</th>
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
                          placeholder="gpt-5* 或 claude-sonnet*"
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
                          <option value="tokens">按 Token</option>
                          <option value="per_call">按次</option>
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
                          移除
                        </button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            <div className="billing-actions">
              <span className="billing-note" style={{ marginRight: "auto" }}>
                配置版本 v{settings.revision}
              </span>
              <button type="submit" className="billing-button primary" disabled={saving}>
                保存模型价表
              </button>
            </div>
          </form>

          <form className="billing-panel" onSubmit={runImport}>
            <h2>从 cpa-key-policy 迁移现有密钥</h2>
            <p className="billing-note">
              无损导入原状态文件中的密钥哈希与启用状态，现有客户端的 cpa_… 密钥无需更换即可继续鉴权。
            </p>
            <label className="billing-field">
              容器内旧状态文件路径
              <input
                className="billing-input billing-mono"
                value={legacyPath}
                onChange={(e) => setLegacyPath(e.target.value)}
              />
            </label>
            <label className="billing-field">
              或直接粘贴 cpa-key-policy-state.json 内容（填写此项时优先使用）
              <textarea
                className="billing-textarea"
                rows={4}
                placeholder='{"version":1,"keys":[...]}'
                value={legacyJson}
                onChange={(e) => setLegacyJson(e.target.value)}
              />
            </label>
            {importRes && (
              <div className="billing-callout">
                已导入 <strong>{importRes.imported_keys}</strong> 个令牌（跳过 {importRes.skipped_keys} 个）
                {importRes.detected_group ? ` · 自动识别凭证档位：${importRes.detected_group}` : ""}
                {importRes.notes?.length ? ` · ${importRes.notes.join(" ")}` : ""}
              </div>
            )}
            <div className="billing-actions">
              <button type="submit" className="billing-button primary" disabled={importing}>
                {importing ? "导入中…" : "一键导入"}
              </button>
            </div>
          </form>
        </>
      ) : null}
    </div>
  );
}
