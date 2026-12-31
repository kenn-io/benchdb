import { describe, expect, it } from "vitest";

import { axisSize, axisTickLabels } from "./chart-format";

describe("axisTickLabels", () => {
  it("labels sub-millisecond second ticks in microseconds", () => {
    expect(axisTickLabels([0, 0.0001, 0.0002, 0.0003], "s")).toEqual(["0 µs", "100 µs", "200 µs", "300 µs"]);
  });

  it("labels millisecond and nanosecond ranges with one shared scale", () => {
    expect(axisTickLabels([0.002, 0.0025, 0.003], "s")).toEqual(["2 ms", "2.5 ms", "3 ms"]);
    expect(axisTickLabels([0, 2e-8, 4e-8], "s")).toEqual(["0 ns", "20 ns", "40 ns"]);
  });

  it("labels nanosecond ticks like the same times in seconds", () => {
    expect(axisTickLabels([0, 500_000, 1_000_000, 1_500_000], "ns")).toEqual(["0 ms", "0.5 ms", "1 ms", "1.5 ms"]);
    expect(axisTickLabels([0, 20, 40], "ns")).toEqual(["0 ns", "20 ns", "40 ns"]);
    expect(axisTickLabels([1e9, 2e9], "ns")).toEqual(["1 s", "2 s"]);
  });

  it("keeps whole-second ticks in seconds", () => {
    expect(axisTickLabels([0, 0.5, 1, 1.5], "s")).toEqual(["0 s", "0.5 s", "1 s", "1.5 s"]);
  });

  it("keeps narrow observed ranges distinct", () => {
    expect(axisTickLabels([0.00000101, 0.00000102, 0.00000103, 0.00000104], "s"))
      .toEqual(["1.01 µs", "1.02 µs", "1.03 µs", "1.04 µs"]);
    expect(axisTickLabels([1_011_500_000, 1_012_000_000, 1_012_500_000], "B/s"))
      .toEqual(["1.0115 GB/s", "1.012 GB/s", "1.0125 GB/s"]);
    expect(axisTickLabels([0, 0.25, 0.5, 0.75], null)).toEqual(["0", "0.25", "0.5", "0.75"]);
  });

  it("keeps ticks distinct when they differ beyond six decimals of the shared scale", () => {
    expect(axisTickLabels([1_000_000_100, 1_000_000_200, 1_000_000_300], "B"))
      .toEqual(["1.0000001 GB", "1.0000002 GB", "1.0000003 GB"]);
  });

  it("keeps ticks distinct beyond fifteen significant digits", () => {
    const labels = axisTickLabels([1.000000000000001, 1.000000000000002, 1.000000000000003], "s");
    expect(new Set(labels).size).toBe(3);
  });

  it("keeps narrow ranges distinct at large magnitudes", () => {
    expect(axisTickLabels([600_000_000_100, 600_000_000_200, 600_000_000_300], "B"))
      .toEqual(["600.0000001 GB", "600.0000002 GB", "600.0000003 GB"]);
    expect(axisTickLabels([987_654_321_001, 987_654_321_002], "B/s"))
      .toEqual(["987.654321001 GB/s", "987.654321002 GB/s"]);
  });

  it("uses byte units for byte ticks and compact numbers otherwise", () => {
    expect(axisTickLabels([1_000_000, 1_500_000, 2_000_000], "B")).toEqual(["1 MB", "1.5 MB", "2 MB"]);
    expect(axisTickLabels([600_000_000, 605_000_000], "i/s")).toEqual(["600M", "605M"]);
    expect(axisTickLabels([0, 400, 800], null)).toEqual(["0", "400", "800"]);
    expect(axisTickLabels([-40, -20, 0], null)).toEqual(["-40", "-20", "0"]);
  });
});

describe("axisSize", () => {
  it("widens the axis for longer labels and keeps a minimum", () => {
    expect(axisSize(null)).toBe(56);
    expect(axisSize(["0", "1"])).toBe(56);
    const short = axisSize(["1 GB", "2 GB"]);
    const long = axisSize(["1.0000001 GB", "1.0000002 GB"]);
    expect(long).toBeGreaterThan(short);
  });
});

describe("axisTickLabels across magnitudes", () => {
  it("gives distinct ticks distinct labels for steps down to a billionth of the value", () => {
    let seed = 7;
    const random = () => (seed = (seed * 1103515245 + 12345) % 2 ** 31) / 2 ** 31;
    for (let i = 0; i < 2000; i++) {
      const base = 10 ** (random() * 18 - 9) * (1 + random());
      const step = base * 10 ** -(1 + Math.floor(random() * 9));
      const ticks = [0, 1, 2, 3].map((k) => base + k * step);
      for (const unit of ["s", "ns", "B", "B/s", null]) {
        expect(new Set(axisTickLabels(ticks, unit)).size, `${unit}: ${ticks.join(", ")}`).toBe(4);
      }
    }
  });
});
