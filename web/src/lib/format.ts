import type { QuotaView } from "../types";

const currencyFormatters = new Map<number, Intl.NumberFormat>();

export function usd(microUsd: number | null | undefined, digits = 2): string {
  if (microUsd == null) return "不限额";
  let fmt = currencyFormatters.get(digits);
  if (!fmt) {
    fmt = new Intl.NumberFormat("en-US", {
      style: "currency",
      currency: "USD",
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
    });
    currencyFormatters.set(digits, fmt);
  }
  return fmt.format(microUsd / 1_000_000);
}

export function multiple(units: number): string {
  if (units === 0) return "0x";
  const val = units / 10_000;
  return `${Number(val.toFixed(4))}x`;
}

export function quotaLimit(baseMicroUsd: number, units: number): number | null {
  if (units <= 0) return null;
  return Number((BigInt(baseMicroUsd) * BigInt(units)) / 10_000n);
}

export function percentage(quota: Pick<QuotaView, "limit_micro_usd" | "used_micro_usd">): number {
  if (quota.limit_micro_usd === null) return 0;
  if (quota.limit_micro_usd === 0) return 100;
  return Math.min(100, (quota.used_micro_usd / quota.limit_micro_usd) * 100);
}

export type StatusTone = "success" | "warning" | "danger" | "neutral";

export function quotaStatus(
  quota: Pick<QuotaView, "status" | "limit_micro_usd" | "used_micro_usd" | "remaining_micro_usd">,
): { label: string; tone: StatusTone } {
  if (quota.status !== "active") return { label: "已停用", tone: "neutral" };
  if (quota.remaining_micro_usd === 0) return { label: "额度耗尽", tone: "danger" };
  if (quota.limit_micro_usd !== null && percentage(quota) >= 80) {
    return { label: "接近上限", tone: "warning" };
  }
  return { label: "使用正常", tone: "success" };
}

export function decimalUnits(value: string | number, scale: number, max: number): number {
  const digits = String(scale).length - 1;
  const text = String(value).trim();
  if (!new RegExp(`^\\d+(?:\\.\\d{1,${digits}})?$`).test(text)) {
    throw new Error(`请输入非负数字，最多 ${digits} 位小数`);
  }
  const [whole = "0", fraction = ""] = text.split(".");
  const units = Number(whole) * scale + Number(fraction.padEnd(digits, "0"));
  if (!Number.isSafeInteger(units) || units > max * scale) {
    throw new Error(`数值不能超过 ${max}`);
  }
  return units;
}

export function formatNum(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n)) return "0";
  return Math.round(n).toLocaleString("en-US");
}

export function formatCompact(n: number | null | undefined): string {
  if (n == null || !Number.isFinite(n) || n === 0) return "0";
  const abs = Math.abs(n);
  if (abs >= 1_000_000_000) return `${(n / 1_000_000_000).toFixed(2)}B`;
  if (abs >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`;
  if (abs >= 1_000) return `${(n / 1_000).toFixed(1)}K`;
  return String(Math.round(n));
}

const shortDateFmt = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  hour12: false,
});

export function formatDateTime(unixSec: number): string {
  if (!unixSec) return "—";
  return shortDateFmt.format(unixSec * 1000);
}

export function tokenTotal(u: {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
}): number {
  return (
    (u.input_tokens || 0) +
    (u.output_tokens || 0) +
    (u.cache_read_tokens || 0) +
    (u.cache_write_tokens || 0)
  );
}

export function formatScopeLabel(q: Pick<QuotaView, "credential_group" | "allowed_models" | "blocked_models" | "allowed_accounts" | "blocked_accounts">): string {
  const parts: string[] = [];
  if (q.credential_group) parts.push(q.credential_group);
  if (q.allowed_models?.length) parts.push(`${q.allowed_models.length} 模型`);
  if (q.blocked_models?.length) parts.push(`禁 ${q.blocked_models.length} 模型`);
  if (q.allowed_accounts?.length) parts.push(`${q.allowed_accounts.length} 账号`);
  if (q.blocked_accounts?.length) parts.push(`禁 ${q.blocked_accounts.length} 账号`);
  return parts.length ? parts.join(" · ") : "全部";
}

export function parseCsvList(raw: string): string[] {
  return raw
    .split(/[\n,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}
