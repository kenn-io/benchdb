import { expect, test } from "@playwright/test";

const baseURL = process.env.BENCHDB_E2E_BASE_URL ?? "http://localhost:8099";

test("a dashboard shows a suite, one commit in every chart, and a second machine", async ({ page }) => {
  await page.goto(baseURL);
  await page.getByRole("link", { name: "Dashboards" }).click();
  await page.getByRole("link", { name: /query suite/i }).click();
  await expect(page).toHaveURL(/\/dashboards\/queries$/);
  const queries = page.getByRole("region", { name: "Queries", exact: true });
  const charts = queries.getByRole("img", { name: /lasting changes/ });
  await expect(charts).toHaveCount(9);

  // The list of changes and the charts lead to the same commit.
  const change = page.getByRole("region", { name: "Changes on runner-arm64" }).getByRole("listitem")
    .filter({ hasText: "Choose the smaller side of a join" });
  await change.getByRole("button", { name: "Show" }).click();
  const commit = page.getByRole("region", { name: "Commit" });
  await expect(commit).toContainText("Choose the smaller side of a join");
  const third = queries.getByRole("article", { name: "q03" });
  const atChange = await third.locator(".value").textContent();
  await page.keyboard.press("ArrowLeft");
  await expect(commit).toContainText("Print row counts with a separator");
  await expect(third.locator(".value")).not.toHaveText(atChange!);

  await expect(charts.first()).toHaveAccessibleName(/, releases v1\.8, v1\.9, v1\.10, v2\.0$/);
  await page.getByRole("button", { name: "Releases" }).click();
  await expect(charts.first()).not.toHaveAccessibleName(/releases/);
  await page.getByRole("button", { name: "Releases" }).click();

  // The address keeps the choices.
  await commit.getByRole("button", { name: "Measure change from here" }).click();
  await page.getByRole("button", { name: "Largest change" }).click();
  await expect(page).toHaveURL(/base=query-11/);
  await expect(page).toHaveURL(/sort=change/);
  await page.goto(`${baseURL}/dashboards/queries?hardware=runner-arm64&hardware=runner-x86-64`);
  await expect(charts).toHaveCount(18);
  await expect(page.getByRole("region", { name: "Changes on runner-x86-64" })).toBeVisible();
});

test("a dashboard compares releases in a table that sorts and leads to the results", async ({ page }) => {
  await page.goto(`${baseURL}/dashboards/releases`);
  const queries = page.getByRole("region", { name: "Each query", exact: true }).first();
  await expect(queries.getByRole("columnheader")).toHaveText(["Version", /Benchmark/, /1\.8/, /1\.9/, /1\.10/, /2\.0/]);
  await expect(queries.getByRole("rowheader").first()).toHaveText("q01");
  await queries.getByRole("button", { name: "2.0" }).click();
  await expect(queries.getByRole("rowheader").first()).toHaveText("q04");
  await expect(queries.getByRole("row", { name: /^q03/ })).toContainText("improved");

  // Every machine is in the first table, whatever the page has selected.
  const together = page.getByRole("region", { name: "All queries together", exact: true }).first();
  await expect(together.getByRole("rowheader")).toHaveText(["runner-arm64", "runner-x86-64"]);
  await together.getByRole("link").filter({ hasText: / s$/ }).first().click();
  await expect(page).toHaveURL(/\/results\//);
});

test("in a crowded chart, a click picks the release that the pointer shows", async ({ page }) => {
  const sha = (i: number) => `crowded-${i}`;
  const at = (i: number) => new Date(Date.UTC(2026, 0, 1, i)).toISOString();
  const commits = Array.from({ length: 500 }, (_, i) => ({ sha: sha(i), timestamp: at(i), title: `Change ${i}` }));
  const points = commits.map((_, i) => ({ commit: i, value: 1 + i / 500, result_id: `r${i}` }));
  const series = ["queries-total", "queries-q01"].map((name) => ({
    history_fingerprint: name, name, tags: {}, context: {}, unit: "s", less_is_better: true, points, steps: [],
  }));
  // The lines of the first three are one and two pixels apart, or less.
  const releases = [["v1.0", 250], ["v1.1", 251], ["v1.2", 253], ["v2.0", 400]] as const;
  await page.route("**/api/trends?*", (route) => route.fulfill({
    json: { repository: "", hardware: new URL(route.request().url()).searchParams.get("hardware"), older_commits: false, commits, series },
  }));
  await page.route("**/api/releases?*", (route) => route.fulfill({
    json: { repository: "", releases: releases.map(([version, i]) => ({ version, commit_sha: sha(i), committed_at: at(i) })) },
  }));
  await page.goto(`${baseURL}/dashboards/queries`);
  const chart = page.getByRole("region", { name: "Queries", exact: true }).getByRole("img", { name: /^queries-q01/ });
  await expect(chart).toHaveAccessibleName(/v1\.0, v1\.1, v1\.2, v2\.0$/);
  await chart.scrollIntoViewIfNeeded();
  const box = (await chart.boundingBox())!;
  const first = Number(await chart.locator(".release line").first().getAttribute("x1"));
  const slider = page.getByRole("slider", { name: "Commit" });

  const seen = new Set<string>();
  for (let place = first - 5; place <= first + 8; place += 0.25) {
    const [x, y] = [box.x + place, box.y + box.height / 2];
    await page.mouse.move(x, y);
    const hint = await page.evaluate(([left, top]) =>
      document.elementFromPoint(left!, top!)?.closest(".release")?.querySelector("title")?.textContent ?? "", [x, y]);
    const shown = () => slider.getAttribute("aria-valuetext").then((text) => /v\d.*$/.exec(text ?? "")?.[0] ?? "");
    expect(await shown(), `hovering at ${place}`).toBe(hint);
    await page.mouse.down();
    await page.mouse.up();
    await expect(slider).toBeFocused();
    expect(await shown(), `clicking at ${place}`).toBe(hint);
    await page.keyboard.press("Escape");
    seen.add(hint);
  }
  expect([...seen].sort()).toEqual(["", "v1.0 · crowded-", "v1.1 · crowded-", "v1.2 · crowded-"]);
});
