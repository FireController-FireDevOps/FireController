import {
  chromium,
  expect,
} from "../../webapp/node_modules/@playwright/test/index.mjs";
import fs from "node:fs/promises";

let server;
let browser;
let phase = "configuration";
const timeout = 6000;
const report = {};
try {
  const config = JSON.parse(await fs.readFile(process.argv[2], "utf8"));
  const credential = (await fs.readFile(config.credential_file, "utf8")).trim();
  const reviewsPath = `/projects/${config.project}/reviews`;
  phase = "login";
  server = await chromium.launchServer({
    headless: true,
    ...(config.executable ? { executablePath: config.executable } : {}),
    timeout,
    proxy: { server: config.proxy, bypass: "127.0.0.1,localhost" },
    args: ["--disable-background-networking", "--no-first-run"],
  });
  console.log(
    JSON.stringify({ event: "browser_started", pid: server.process().pid }),
  );
  browser = await chromium.connect(server.wsEndpoint(), { timeout });
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
  });
  await context.route("**/*", (route) =>
    new URL(route.request().url()).origin === config.origin
      ? route.continue()
      : route.abort(),
  );
  const page = await context.newPage();
  page.setDefaultTimeout(timeout);
  await page.goto(config.origin + reviewsPath);
  await page.getByLabel("Project credential", { exact: true }).fill(credential);
  await page
    .getByRole("button", { name: "Connect to project", exact: true })
    .click();
  const list = page.locator("#review-queue-list");
  await expect(list.locator(".review-queue-row").first()).toBeVisible({
    timeout,
  });

  phase = "first-page";
  report.first_page_rows = await list.locator(".review-queue-row").count();
  report.first_page_merged = await list.locator(".review-row-merged").count();

  phase = "head-jump";
  await page.goto(config.origin + reviewsPath + "#review-queue-head");
  await page.waitForTimeout(1500);
  const head = page.locator("#review-pr-" + config.head);
  report.head_rendered = (await head.count()) === 1;
  report.scroll_y = await page.evaluate(() => scrollY);
  if (report.head_rendered) {
    const box = await head.boundingBox();
    report.head_top = box?.y;
    report.head_in_view = !!box && box.y >= 0 && box.y < 900;
  }
  report.top_row = await page.evaluate(() => {
    const rows = [...document.querySelectorAll(".review-queue-row")];
    return (
      rows.find((row) => row.getBoundingClientRect().bottom > 120)?.id ?? null
    );
  });
  // Everything fits on one page, so no pager renders.
  report.pager = await page.locator(".pager").count();

  phase = "overview-head";
  // The overview reads the same first page, so its head card names the PR.
  await page.goto(config.origin + `/projects/${config.project}`);
  const hero = page.locator(".delivery-merge-head");
  await expect(hero).toContainText("Synthetic queue PR " + config.head, {
    timeout,
  });
  report.hero_undetermined =
    (await hero.getByText("Queue head not determined").count()) > 0;

  phase = "phone-head-retap";
  await page.setViewportSize({ width: 390, height: 844 });
  const phoneTab = page.locator(".phone-tabs").getByRole("link", { name: "Review queue", exact: true });
  const aligned = () => head.evaluate((node) =>
    Math.abs(node.getBoundingClientRect().top - parseFloat(getComputedStyle(node).scrollMarginTop))
  );
  await phoneTab.click();
  await expect.poll(aligned).toBeLessThan(1);
  const anchoredRow = await head.elementHandle();
  const initialY = await page.evaluate(() => {
    const start = scrollY;
    window.queueTapScrolls = [];
    window.queueTargetRetained = false;
    addEventListener("scroll", () => {
      if (scrollY !== start) window.queueTapScrolls.push(scrollY);
    }, { passive: true });
    addEventListener("firecontroller:reading-navigation", (event) => {
      if (event.detail?.anchor?.startsWith("review-pr-")) window.queueTargetRetained = true;
    });
    return scrollY;
  });
  let releaseRefresh;
  const refreshGate = new Promise((resolve) => { releaseRefresh = resolve; });
  const queuePath = new RegExp(`/api/v1/projects/${config.project}/reviews/queue\\?`);
  let refreshHeld = false;
  const holdRefresh = async (route) => {
    refreshHeld = true;
    await refreshGate;
    await route.continue();
  };
  await page.route(queuePath, holdRefresh);
  try {
    await phoneTab.click();
    await expect.poll(() => refreshHeld).toBe(true);
    // WebKit can select a different native scroll anchor if a tap unmounts this row.
    expect(await head.evaluate((node, original) => node === original, anchoredRow)).toBe(true);
    await expect.poll(() => page.evaluate(() => scrollY)).toBe(initialY);
    releaseRefresh();
    await expect.poll(() => page.evaluate(() => window.queueTargetRetained)).toBe(true);
    await expect.poll(aligned).toBeLessThan(1);
    expect(await page.evaluate(() => window.queueTapScrolls)).toEqual([]);
  } finally {
    releaseRefresh();
    await page.unrouteAll({ behavior: "wait" });
    await anchoredRow.dispose();
  }
  await page.setViewportSize({ width: 1440, height: 900 });

  // How many reads one visit costs, counted rather than timed, so a busy
  // computer cannot fail it. A page that asks for each row separately does.
  phase = "request-count";
  report.reads = {};
  for (const [name, path] of [
    ["overview", `/projects/${config.project}`],
    ["queue", reviewsPath],
  ]) {
    let reads = 0;
    let last = Date.now();
    const count = (request) => {
      if (!new URL(request.url()).pathname.startsWith("/api/")) return;
      reads += 1;
      last = Date.now();
    };
    page.on("request", count);
    await page.goto(config.origin + path);
    await expect(page.locator(".review-row-merged, .delivery-merge-head").first()).toBeVisible({ timeout });
    while (Date.now() - last < 1000) await page.waitForTimeout(100);
    page.off("request", count);
    report.reads[name] = reads;
  }
  await context.close();
  const pass =
    Object.values(report.reads).every((reads) => reads <= config.reads_limit) &&
    report.first_page_merged === config.shown &&
    report.head_rendered &&
    report.head_in_view &&
    report.pager === 0 &&
    !report.hero_undetermined;
  console.log(JSON.stringify({ ...report, state: pass ? "PASS" : "FAIL" }));
} catch (error) {
  console.log(
    JSON.stringify({
      ...report,
      state: "FAIL",
      phase,
      error: String(error).slice(0, 300),
    }),
  );
  process.exitCode = 1;
} finally {
  await browser?.close();
  await server?.close();
}
