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
      setError(e instanceof Error ? e.message : "读取失败");
    } finally {
      setLoading(false);
    }
  }, []);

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
    return tokens.filter((t) => {
      const matchQuery =
        !q ||
        t.name.toLowerCase().includes(q) ||
        `#${t.seq_id}`.includes(q) ||
        t.token_id.toLowerCase().includes(q) ||
        t.key_preview.toLowerCase().includes(q);
      const matchStatus = !statusFilter || quotaStatus(t).tone === statusFilter;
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
        throw new Error("RPM 必须为非负整数");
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
        toast("已保存并立即生效");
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
          toast("已创建并复制密钥");
        } catch {
          toast("已创建令牌");
        }
      }
    } catch (err) {
      const e2 = err as Error & { status?: number };
      if (e2.status === 409) setConflict(true);
      setFormError(e2.message || "保存失败");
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
      toast(tok.status === "active" ? `已停用 ${tok.name}` : `已启用 ${tok.name}`);
    } catch (e) {
      toast(e instanceof Error ? e.message : "操作失败");
    } finally {
      setSaving(false);
    }
  }

  async function copyToken(tok: QuotaView) {
    if (!tok.plain_key) {
      toast("旧版导入密钥无明文，请点开详情执行轮换");
      return;
    }
    try {
      await navigator.clipboard.writeText(tok.plain_key);
      toast("已复制令牌");
    } catch {
      toast("剪贴板不可用");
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
      toast("已删除令牌");
    } catch (e) {
      toast(e instanceof Error ? e.message : "删除失败");
    } finally {
      setSaving(false);
    }
  }

  async function reloadEditing() {
    const id = editing?.token_id;
    await load();
    const snap = await dashboardApi.listTokens();
    const latest = snap.data.find((t) => t.token_id === id);
    if (!latest) {
      setFormError("该令牌已被删除，请关闭窗口。");
      return;
    }
    formDialogRef.current?.close();
    openForm(latest);
  }

  return (
    <div className="billing-page">
      <div className="billing-heading">
        <h1>令牌与额度</h1>
        <button type="button" className="billing-button primary" onClick={() => openForm(null)}>
          ＋ 创建令牌
        </button>
      </div>

      <div className="billing-callout">
        1x = <strong className="billing-mono">{usd(baseMicroUsd)}</strong> / 周 · 0x 不限额但继续记账 · 调额立即生效，已用不清零。
      </div>

      {createdPlain && (
        <div className="billing-callout created-banner">
          <div>
            <strong>{createdPlain.name}</strong> 新密钥：<code className="billing-mono">{createdPlain.key}</code>
          </div>
          <div style={{ display: "flex", gap: 6 }}>
            <button
              type="button"
              className="billing-button"
              onClick={async () => {
                try {
                  await navigator.clipboard.writeText(createdPlain.key);
                  toast("已复制密钥");
                } catch {
                  toast("剪贴板不可用");
                }
              }}
            >
              复制
            </button>
            <button type="button" className="billing-button text" onClick={() => setCreatedPlain(null)}>
              关闭
            </button>
          </div>
        </div>
      )}

      {error && (
        <div className="billing-error" role="alert">
          <span>{error}</span>
          <button type="button" className="billing-button text" onClick={load}>
            重试
          </button>
        </div>
      )}

      <section className="billing-panel">
        <div className="billing-toolbar">
          <input
            className="billing-input"
            style={{ width: 220 }}
            value={search}
            aria-label="搜索人员或令牌"
            placeholder="搜索人员、#ID 或 Key"
            onChange={(e) => {
              setSearch(e.target.value);
              setPage(1);
            }}
          />
          <select
            className="billing-input"
            aria-label="筛选令牌状态"
            value={statusFilter}
            onChange={(e) => {
              setStatusFilter(e.target.value);
              setPage(1);
            }}
          >
            <option value="">所有状态</option>
            <option value="success">使用正常</option>
            <option value="warning">接近上限</option>
            <option value="danger">额度耗尽</option>
            <option value="neutral">已停用</option>
          </select>
          <button type="button" className="billing-button" onClick={load}>
            刷新
          </button>
          <span className="billing-note">{filtered.length} 个令牌</span>
        </div>

        {loading ? (
          <p className="billing-empty">正在读取…</p>
        ) : visible.length === 0 ? (
          <p className="billing-empty">
            {tokens.length === 0 ? "暂无令牌，点击右上角「创建令牌」或在「计费设置」导入旧版密钥。" : "没有符合条件的令牌。"}
          </p>
        ) : (
          <div className="billing-table-wrap">
            <table className="billing-table">
              <thead>
                <tr>
                  <th>令牌 / 使用者</th>
                  <th>使用状态</th>
                  <th>周倍数</th>
                  <th>本周用量 / 周额度</th>
                  <th>剩余额度</th>
                  <th>范围</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {visible.map((tok) => {
                  const st = quotaStatus(tok);
                  return (
                    <tr key={tok.token_id}>
                      <td>
                        <button type="button" className="billing-token-person" onClick={() => setSelected(tok)}>
                          <span className="console-avatar">{(tok.name || "令")[0]}</span>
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
                          计费请求 {formatNum(tok.weekly_requests)} 次 · {formatCompact(tok.weekly_tokens)} tokens
                        </small>
                        {tok.limit_micro_usd !== null && (
                          <div className={`billing-meter ${st.tone}`}>
                            <span style={{ width: `${percentage(tok)}%` }} />
                          </div>
                        )}
                      </td>
                      <td className="billing-mono">
                        {usd(tok.remaining_micro_usd)}
                        {tok.overage_micro_usd > 0 && <small>超额 {usd(tok.overage_micro_usd)}</small>}
                      </td>
                      <td>
                        <span className="billing-badge">{formatScopeLabel(tok)}</span>
                      </td>
                      <td>
                        <div className="token-actions">
                          <button type="button" className="billing-button text" onClick={() => openForm(tok)}>
                            编辑
                          </button>
                          <button
                            type="button"
                            className="billing-button text"
                            disabled={!tok.copyable}
                            title={tok.copyable ? "复制完整 API Key" : "旧版导入密钥暂无明文；成员下次调用后自动同步，或点开详情轮换"}
                            onClick={() => copyToken(tok)}
                          >
                            {tok.copyable ? "复制" : "无明文"}
                          </button>
                          <button type="button" className="billing-button text" disabled={saving} onClick={() => toggleStatus(tok)}>
                            {tok.status === "active" ? "停用" : "启用"}
                          </button>
                          <button
                            type="button"
                            className="billing-button text danger-text"
                            onClick={() => {
                              setDeleting(tok);
                              deleteDialogRef.current?.showModal();
                            }}
                          >
                            删除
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
          <span>每周一 00:00 北京时间重置</span>
          <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
            <button type="button" className="billing-button" disabled={safePage <= 1} onClick={() => setPage((p) => Math.max(1, p - 1))}>
              上一页
            </button>
            <span className="billing-mono">
              {safePage} / {pageCount}
            </span>
            <button type="button" className="billing-button" disabled={safePage >= pageCount} onClick={() => setPage((p) => Math.min(pageCount, p + 1))}>
              下一页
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
        <h2 id="token-form-title">{editing ? "编辑令牌与额度" : "创建令牌"}</h2>
        <form onSubmit={handleSave}>
          <div className="billing-grid-2">
            <label className="billing-field" style={{ margin: 0 }}>
              人员 / 备注名
              <input
                className="billing-input"
                required
                maxLength={120}
                value={form.name}
                placeholder="例如：林知夏"
                onChange={(e) => setForm((f) => ({ ...f, name: e.target.value }))}
              />
            </label>
            <label className="billing-field" style={{ margin: 0 }}>
              个人周倍数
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
              <small>默认 1x；0x 表示不限额，最多四位小数。</small>
            </label>
          </div>

          {preview && (
            <div className="billing-callout" style={{ marginTop: 14 }}>
              周上限 <strong className="billing-mono">{usd(preview.limit)}</strong> · 已用{" "}
              <strong className="billing-mono">{usd(preview.used)}</strong> · 新剩余{" "}
              <strong className="billing-mono">{usd(preview.remaining)}</strong>
            </div>
          )}

          <div style={{ marginTop: 14 }}>
            <button
              type="button"
              className="billing-button text"
              style={{ paddingLeft: 0 }}
              onClick={() => setShowAdvanced((v) => !v)}
            >
              {showAdvanced ? "▾ 收起范围与限速规则" : "▸ 范围与限速规则（默认不限，所有模型与账号可用）"}
            </button>
          </div>

          {showAdvanced && (
            <div style={{ marginTop: 6, paddingTop: 10, borderTop: "1px solid var(--border-color)" }}>
              <div className="billing-grid-2">
                <label className="billing-field" style={{ margin: 0 }}>
                  RPM 上限（每分钟请求数）
                  <input
                    className="billing-input billing-mono"
                    type="number"
                    min="0"
                    step="1"
                    placeholder="留空或 0 不限"
                    value={form.rpm}
                    onChange={(e) => setForm((f) => ({ ...f, rpm: e.target.value }))}
                  />
                </label>
                <label className="billing-field" style={{ margin: 0 }}>
                  凭证档位 / 组
                  <input
                    className="billing-input"
                    list="cpa-group-options"
                    placeholder="留空不限（如 pro / team）"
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
                允许模型（逗号分隔，支持通配符如 gpt-5*，留空不限）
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
                禁用模型（逗号分隔）
                <input
                  className="billing-input billing-mono"
                  value={form.blockedModels}
                  onChange={(e) => setForm((f) => ({ ...f, blockedModels: e.target.value }))}
                />
              </label>

              <label className="billing-field">
                允许账号（邮箱或凭证文件名，留空不额外限制）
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
                  重新加载
                </button>
              )}
            </div>
          )}

          <div className="billing-actions">
            <button type="button" className="billing-button" disabled={saving} onClick={() => formDialogRef.current?.close()}>
              取消
            </button>
            <button type="submit" className="billing-button primary" disabled={saving}>
              {saving ? "保存中…" : "保存并立即生效"}
            </button>
          </div>
        </form>
      </dialog>

      {/* Delete Confirmation Modal */}
      <dialog ref={deleteDialogRef} className="billing-dialog" style={{ width: "min(440px, calc(100% - 28px))" }} aria-labelledby="delete-title">
        <h2 id="delete-title">删除 {deleting?.name || "令牌"}？</h2>
        <p className="billing-note">该令牌将立即失效，此操作不可撤销。</p>
        <div className="billing-actions">
          <button type="button" className="billing-button" disabled={saving} onClick={() => deleteDialogRef.current?.close()}>
            取消
          </button>
          <button type="button" className="billing-button danger" disabled={saving} onClick={confirmDelete}>
            确认删除
          </button>
        </div>
      </dialog>
    </div>
  );
}
