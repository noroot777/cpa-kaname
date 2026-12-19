import { useMemo, useState } from "react";
import type { KeyUsageSeries, TimeBucket, UsageReportResponse } from "../types";
import { formatCompact, formatDateTime, formatNum, tokenTotal, usd } from "../lib/format";
import { useT, type MessageKey } from "../i18n";

interface Props {
  item: KeyUsageSeries;
  range: Pick<UsageReportResponse, "start_ts" | "end_ts" | "interval_secs">;
  compact?: boolean;
  maxKeyTokens?: number;
}

interface Slot {
  startTs: number;
  bucket?: TimeBucket;
  height: number;
}

const TOKEN_FIELDS: { key: "input_tokens" | "output_tokens" | "cache_read_tokens" | "cache_write_tokens"; labelKey: MessageKey; cls: string }[] = [
  { key: "input_tokens", labelKey: "usage.statInput", cls: "tone-in" },
  { key: "output_tokens", labelKey: "usage.statOutput", cls: "tone-out" },
  { key: "cache_read_tokens", labelKey: "usage.statCacheRead", cls: "tone-cache-r" },
  { key: "cache_write_tokens", labelKey: "usage.statCacheWrite", cls: "tone-cache-w" },
];

export default function UsageHistogram({ item, range, compact = false, maxKeyTokens }: Props) {
  const t = useT();
  const [activeIndex, setActiveIndex] = useState<number | null>(null);
  const totalTok = tokenTotal(item);
  const successRate = item.total > 0 ? ((item.success / item.total) * 100).toFixed(1) : "0.0";
  const hasFailures = item.buckets.some((b) => (b.failed ?? 0) > 0);

  const slots = useMemo<Slot[]>(() => {
    const { start_ts: start, end_ts: end, interval_secs: interval } = range;
    const step = Math.max(60, interval || 300);
    const first = Math.floor(start / step) * step;
    const byStart = new Map(item.buckets.map((b) => [b.start_ts, b]));
    const maxTotal = Math.max(1, ...item.buckets.map((b) => b.total));
    const count = Math.max(1, Math.min(200, Math.floor((end - first) / step) + 1));
    return Array.from({ length: count }, (_, idx) => {
      const startTs = first + idx * step;
      const bucket = byStart.get(startTs);
      return {
        startTs: Math.max(start, startTs),
        bucket,
        height: bucket ? (bucket.total / maxTotal) * 100 : 0,
      };
    });
  }, [item.buckets, range]);

  const paths = useMemo(() => {
    let successPath = "";
    let failedPath = "";
    slots.forEach(({ bucket, height }, idx) => {
      if (!bucket || !height) return;
      const failShare = bucket.total > 0 ? (bucket.failed ?? 0) / bucket.total : 0;
      const top = 100 - height;
      const failH = failShare * height;
      const okH = height - failH;
      if (failH > 0) failedPath += `M${idx * 3} ${top}v${failH}h2v-${failH}z`;
      if (okH > 0) successPath += `M${idx * 3} ${top + failH}v${okH}h2v-${okH}z`;
    });
    return { successPath, failedPath };
  }, [slots]);

  const active = activeIndex !== null ? slots[activeIndex] : undefined;

  const browse = (step: number) => {
    const start = activeIndex ?? (step > 0 ? -1 : slots.length);
    setActiveIndex(Math.min(slots.length - 1, Math.max(0, start + step)));
  };

  const onPointer = (e: React.PointerEvent<SVGSVGElement>) => {
    const rect = e.currentTarget.getBoundingClientRect();
    if (!rect.width) return;
    const idx = Math.floor((((e.clientX - rect.left) / rect.width) * (slots.length * 3 - 1)) / 3);
    setActiveIndex(Math.max(0, Math.min(slots.length - 1, idx)));
  };

  return (
    <div className={`usage-grid ${compact ? "" : "wide"}`}>
      <div style={{ display: "grid", gap: 10, alignContent: "start" }}>
        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
          <div style={{ minWidth: 0 }}>
            {!compact && (
              <div style={{ fontWeight: 600, fontSize: 13 }}>
                {item.token_name || t("usage.tokenFallback", { id: item.seq_id })}
              </div>
            )}
            <div className="billing-note">
              #{item.seq_id} · {t("usage.successRate", { rate: successRate })} · {usd(item.cost_micro_usd)}
            </div>
          </div>
          <div style={{ display: "flex", gap: 6, alignItems: "center", fontSize: 11, fontWeight: 600 }}>
            <span className="billing-badge billing-mono">{t("common.requests", { count: formatNum(item.total) })}</span>
            <span
              className="billing-badge billing-mono"
              style={{ background: "var(--text-primary)", color: "var(--bg-secondary)", borderColor: "transparent" }}
              title={`${formatNum(totalTok)} Token`}
            >
              {formatCompact(totalTok)} Token
            </span>
          </div>
        </div>

        {maxKeyTokens != null && maxKeyTokens > 0 && (
          <div className="billing-meter" style={{ marginTop: 0, height: 6 }}>
            <span style={{ width: `${Math.min(100, (totalTok / maxKeyTokens) * 100)}%` }} />
          </div>
        )}

        <dl className="usage-dl">
          {TOKEN_FIELDS.map((f) => (
            <div key={f.key}>
              <dt>{t(f.labelKey)}</dt>
              <dd className={f.cls} title={`${formatNum(item[f.key])} Token`}>
                {formatCompact(item[f.key])}
              </dd>
            </div>
          ))}
        </dl>
      </div>

      <div style={{ position: "relative", minWidth: 0 }} onMouseLeave={() => setActiveIndex(null)}>
        <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", marginBottom: 6, fontSize: 11, color: "var(--text-secondary)" }}>
          <span style={{ fontWeight: 500 }}>{t("usage.distribution")}</span>
          {hasFailures && (
            <span style={{ display: "inline-flex", alignItems: "center", gap: 4 }}>
              <i style={{ width: 7, height: 7, borderRadius: "50%", background: "var(--viz-failure)", display: "inline-block" }} />
              {t("usage.failed")}
            </span>
          )}
        </div>
        <div
          className="hist-box"
          role="group"
          tabIndex={0}
          aria-label={t("usage.keyboardAria")}
          onKeyDown={(e) => {
            if (e.key === "ArrowLeft") {
              e.preventDefault();
              browse(-1);
            } else if (e.key === "ArrowRight") {
              e.preventDefault();
              browse(1);
            }
          }}
          onBlur={() => setActiveIndex(null)}
        >
          <svg
            aria-hidden="true"
            style={{ display: "block", width: "100%", height: "100%", cursor: "crosshair" }}
            viewBox={`0 0 ${Math.max(3, slots.length * 3 - 1)} 100`}
            preserveAspectRatio="none"
            onPointerMove={onPointer}
            onPointerDown={onPointer}
          >
            {active && activeIndex !== null && (
              <rect x={activeIndex * 3} width={3} height={100} fill="var(--primary-color)" fillOpacity={0.18} />
            )}
            <path d={paths.successPath} fill="var(--viz-bar)" />
            <path d={paths.failedPath} fill="var(--viz-failure)" />
          </svg>
        </div>
        <div style={{ display: "flex", justifyContent: "space-between", marginTop: 4, fontSize: 10, color: "var(--text-tertiary)" }} className="billing-mono">
          <span>{formatDateTime(range.start_ts)}</span>
          <span>{formatDateTime(range.end_ts)}</span>
        </div>

        {active && (
          <div className="hist-tooltip" role="status">
            <div style={{ opacity: 0.75 }}>{formatDateTime(active.startTs)}</div>
            {active.bucket ? (
              <dl>
                <dt>{t("usage.tooltipCalls")}</dt>
                <dd>{t("common.requests", { count: formatNum(active.bucket.total) })}</dd>
                {(active.bucket.failed ?? 0) > 0 && (
                  <>
                    <dt>{t("usage.tooltipFailed")}</dt>
                    <dd style={{ color: "#f87171" }}>{t("common.requests", { count: formatNum(active.bucket.failed) })}</dd>
                  </>
                )}
                <dt>{t("usage.tooltipCost")}</dt>
                <dd>{usd(active.bucket.cost_micro_usd, 4)}</dd>
                <dt>{t("usage.tooltipIO")}</dt>
                <dd>{formatCompact(active.bucket.input_tokens)} / {formatCompact(active.bucket.output_tokens)}</dd>
                <dt>{t("usage.tooltipCacheRead")}</dt>
                <dd>{formatCompact(active.bucket.cache_read_tokens)}</dd>
              </dl>
            ) : (
              <div style={{ marginTop: 4 }}>{t("usage.tooltipEmpty")}</div>
            )}
          </div>
        )}
      </div>

      {item.models.length > 0 && (
        <div style={{ display: "grid", gap: 8, alignContent: "start", minWidth: 0 }}>
          <div style={{ fontSize: 11, fontWeight: 500, color: "var(--text-secondary)" }}>{t("usage.modelSplit")}</div>
          {(compact ? item.models : item.models.slice(0, 4)).map((m) => {
            const mt = tokenTotal(m);
            const pct = (mt / Math.max(1, totalTok)) * 100;
            return (
              <div key={m.model} className="model-bar-row">
                <div className="model-bar-head">
                  <span style={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }} title={m.model}>
                    {m.model}
                  </span>
                  <span className="billing-mono" style={{ color: "var(--text-secondary)", flexShrink: 0 }}>
                    {formatCompact(mt)}
                  </span>
                </div>
                <div className="model-bar-track">
                  <span style={{ width: `${pct}%` }} />
                </div>
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
