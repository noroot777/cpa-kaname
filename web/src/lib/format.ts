import type { QuotaView } from "../types";
import { getLocale, translate } from "../i18n";

const currencyFormatters = new Map<number, Intl.NumberFormat>();
const dateFormatters = new Map<string, Intl.DateTimeFormat>();

export function usd(microUsd: number | null | undefined, digits = 2): string {
  if (microUsd == null) return translate("common.unlimited");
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
  if (quota.status !== "active") return { label: translate("status.disabled"), tone: "neutral" };
  if (quota.remaining_micro_usd === 0) return { label: translate("status.exhausted"), tone: "danger" };
  if (quota.limit_micro_usd !== null && percentage(quota) >= 80) {
    return { label: translate("status.nearLimit"), tone: "warning" };
  }
  return { label: translate("status.active"), tone: "success" };
}

export function decimalUnits(value: string | number, scale: number, max: number): number {
  const digits = String(scale).length - 1;
  const text = String(value).trim();
  if (!new RegExp(`^\\d+(?:\\.\\d{1,${digits}})?$`).test(text)) {
    throw new Error(translate("error.decimalFormat", { digits }));
  }
  const [whole = "0", fraction = ""] = text.split(".");
  const units = Number(whole) * scale + Number(fraction.padEnd(digits, "0"));
  if (!Number.isSafeInteger(units) || units > max * scale) {
    throw new Error(translate("error.decimalMax", { max }));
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

export function formatDateTime(unixSec: number): string {
  if (!unixSec) return "—";
  const loc = getLocale();
  let fmt = dateFormatters.get(loc);
  if (!fmt) {
    fmt = new Intl.DateTimeFormat(loc, {
      timeZone: "Asia/Shanghai",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    });
    dateFormatters.set(loc, fmt);
  }
  return fmt.format(unixSec * 1000);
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

export function formatScopeLabel(
  q: Pick<QuotaView, "credential_group" | "allowed_models" | "blocked_models" | "allowed_accounts" | "blocked_accounts">,
): string {
  const parts: string[] = [];
  if (q.credential_group) parts.push(q.credential_group);
  if (q.allowed_models?.length) parts.push(translate("scope.models", { count: q.allowed_models.length }));
  if (q.blocked_models?.length) parts.push(translate("scope.blockedModels", { count: q.blocked_models.length }));
  if (q.allowed_accounts?.length) parts.push(translate("scope.accounts", { count: q.allowed_accounts.length }));
  if (q.blocked_accounts?.length) parts.push(translate("scope.blockedAccounts", { count: q.blocked_accounts.length }));
  return parts.length ? parts.join(" · ") : translate("scope.all");
}

export function parseCsvList(raw: string): string[] {
  return raw
    .split(/[\n,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}
