import { describe, expect, it } from "vitest";
import { decimalUnits, formatCompact, multiple, percentage, quotaLimit, quotaStatus, usd } from "./format";

describe("format helpers", () => {
  it("formats micro-USD and unlimited values", () => {
    expect(usd(50_000_000)).toBe("$50.00");
    expect(usd(12_345_678)).toBe("$12.35");
    expect(usd(null)).toBe("不限额");
  });

  it("computes exact multiplier limits and status tones", () => {
    expect(multiple(10_000)).toBe("1x");
    expect(multiple(0)).toBe("0x");
    expect(multiple(15_000)).toBe("1.5x");
    expect(quotaLimit(50_000_000, 15_000)).toBe(75_000_000);
    expect(quotaLimit(50_000_000, 0)).toBeNull();

    expect(quotaStatus({ status: "disabled", limit_micro_usd: 50_000_000, used_micro_usd: 0, remaining_micro_usd: 50_000_000 }).tone).toBe("neutral");
    expect(quotaStatus({ status: "active", limit_micro_usd: 50_000_000, used_micro_usd: 50_000_000, remaining_micro_usd: 0 }).tone).toBe("danger");
    expect(quotaStatus({ status: "active", limit_micro_usd: 50_000_000, used_micro_usd: 41_000_000, remaining_micro_usd: 9_000_000 }).tone).toBe("warning");
    expect(quotaStatus({ status: "active", limit_micro_usd: 50_000_000, used_micro_usd: 10_000_000, remaining_micro_usd: 40_000_000 }).tone).toBe("success");
    expect(percentage({ limit_micro_usd: 50_000_000, used_micro_usd: 40_000_000 })).toBe(80);
  });

  it("parses decimal units strictly and formats compact tokens", () => {
    expect(decimalUnits("1.25", 10_000, 1000)).toBe(12_500);
    expect(decimalUnits("0", 10_000, 1000)).toBe(0);
    expect(() => decimalUnits("-1", 10_000, 1000)).toThrow();
    expect(() => decimalUnits("1.12345", 10_000, 1000)).toThrow();
    expect(formatCompact(1_540_000)).toBe("1.54M");
    expect(formatCompact(82_400)).toBe("82.4K");
  });
});
