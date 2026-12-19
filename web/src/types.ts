export type TokenStatus = "active" | "disabled";

export interface QuotaView {
  token_id: string;
  seq_id: number;
  name: string;
  status: TokenStatus;
  revision: number;
  key_preview: string;
  plain_key?: string;
  copyable: boolean;
  multiplier_units: number;
  base_micro_usd: number;
  limit_micro_usd: number | null;
  used_micro_usd: number;
  remaining_micro_usd: number | null;
  overage_micro_usd: number;
  weekly_requests: number;
  weekly_failed: number;
  weekly_tokens: number;
  weekly_input_tokens: number;
  weekly_output_tokens: number;
  weekly_cache_read_tokens: number;
  weekly_cache_write_tokens: number;
  week_start: number;
  resets_at: number;
  rpm: number;
  credential_group?: string;
  allowed_models?: string[];
  blocked_models?: string[];
  allowed_accounts?: string[];
  blocked_accounts?: string[];
  allow_models_endpoint: boolean;
  created_at: string;
  updated_at: string;
}

export interface TokensSnapshot {
  data: QuotaView[];
  base_micro_usd: number;
  timezone: string;
}

export interface ModelUsageStats {
  model: string;
  requests: number;
  failed?: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens?: number;
  cost_micro_usd: number;
}

export interface TokenDetailView {
  quota: QuotaView;
  model_costs: ModelUsageStats[];
}

export interface TimeBucket {
  start_ts: number;
  total: number;
  success: number;
  failed?: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens?: number;
  cost_micro_usd: number;
}

export interface KeyUsageSeries {
  token_id: string;
  seq_id: number;
  token_name: string;
  total: number;
  success: number;
  failed: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens: number;
  cost_micro_usd: number;
  buckets: TimeBucket[];
  models: ModelUsageStats[];
}

export interface LegacyWeeklyUsageItem {
  token_id: string;
  seq_id: number;
  token_name: string;
  week_start: number;
  source?: "legacy_migration" | "unattributed";
  requests: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  cost_micro_usd: number;
  overlap_uncertain?: boolean;
  overlap_bucket_cost_micro_usd?: number;
  models?: ModelUsageStats[];
}

export interface UsageReportResponse {
  start_ts: number;
  end_ts: number;
  interval_secs: number;
  keys: KeyUsageSeries[];
  legacy_weekly?: LegacyWeeklyUsageItem[];
}

export interface ModelPrice {
  model: string;
  billing_mode: "tokens" | "per_call";
  input_per_million: number;
  output_per_million: number;
  cache_read_per_million: number;
  cache_write_per_million: number;
  per_call_usd: number;
}

export interface AliasTarget {
  provider: string;
  target_model: string;
  group?: string;
}

export interface AliasMapping {
  alias: string;
  dispatch?: string;
  targets: AliasTarget[];
}

export interface BillingSettings {
  revision: number;
  base_micro_usd: number;
  timezone: string;
  default_credential_group?: string;
  global_weighted_round_robin: boolean;
  models: ModelPrice[];
  aliases?: AliasMapping[];
}

export interface LegacyImportResult {
  imported_keys: number;
  skipped_keys: number;
  imported_aliases: number;
  imported_usage?: number;
  skipped_usage?: number;
  skipped_window_usage?: number;
  skipped_conflict_usage?: number;
  detected_group?: string;
  notes?: string[];
}

export interface CpaAccountOption {
  id: string;
  email: string;
  provider: string;
  group: string;
  status: string;
}

export interface PersonalUsageResponse {
  detail: TokenDetailView;
  activity: UsageReportResponse;
}
