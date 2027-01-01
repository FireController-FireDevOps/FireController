// Disposable fixture only. Keep the browser cache enabled. In particular,
// Playwright request routing would silently defeat the post-deploy measurement.
const visibleContent = {
  start: '.job-list .job-title',
  queue: 'ul.review-queue > li[id^="review-queue-pr-"]',
  pull: '.review-pull-facts',
  review: '.review-run-summary',
  jobs: '.job-list .job-title',
  job: '.page-heading h2',
  workers: '.worker-list .worker-detail-link',
  // A binding without a selected worker legitimately opens the chooser.
  inbox: ':is([data-reading-region="delivery"][data-reading-ready="true"], section.panel.empty > h3)',
  health: '.health-board .health-note-line',
};

export async function warmPreviousBuild(context, url) {
  const name = 'traffic_prior';
  await context.addCookies([{ name, value: '1', url: new URL(url).origin, httpOnly: true }]);
  const old = await context.newPage();
  await old.goto(url);
  await old.waitForSelector('nav.navigation', { state: 'attached' });
  await old.locator('.page-skeleton:visible').first().waitFor({ state: 'hidden' });
  await old.waitForTimeout(700);
  await old.close();
  await context.clearCookies({ name });
}

export async function slowPhone(page, cdp, name) {
  // 150 ms round trip, 1.6 Mbps down, 750 kbps up, fourfold CPU slowdown.
  await cdp.send('Network.emulateNetworkConditions', {
    offline: false,
    latency: 150,
    downloadThroughput: 1_600_000 / 8,
    uploadThroughput: 750_000 / 8,
  });
  await cdp.send('Emulation.setCPUThrottlingRate', { rate: 4 });
  await page.addInitScript((selector) => {
    // Record the first frame after the page's own data can be painted.
    const observer = new MutationObserver(() => {
      const target = document.querySelector('.main-content ' + selector);
      if (!target || !target.getClientRects().length) return;
      observer.disconnect();
      requestAnimationFrame(() => requestAnimationFrame(() => (window.usefulAt = performance.now())));
    });
    observer.observe(document, {
      subtree: true,
      attributes: true,
      childList: true,
    });
  }, visibleContent[name]);
}

export async function measurePopup(page) {
  await page.evaluate(() => {
    document.addEventListener(
      'click',
      () => {
        const start = performance.now();
        window.popupStart = start;
        const observer = new MutationObserver(() => {
          if (!document.querySelector('.review-rounds-editor')) return;
          observer.disconnect();
          requestAnimationFrame(() => requestAnimationFrame(() => (window.popupMS = performance.now() - start)));
        });
        observer.observe(document, { subtree: true, childList: true });
      },
      { once: true, capture: true },
    );
  });
}
