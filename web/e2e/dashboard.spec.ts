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
