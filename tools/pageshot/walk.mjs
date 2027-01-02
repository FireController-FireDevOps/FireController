// Opens real pages of a trial copy during a deploy (docs/hosting.md#trial-start)
// and reports every page that could not use an answer. It runs in the page
// picture image, beside that image's own capture.mjs, and prints one JSON line.
import { readFile } from "node:fs/promises";
import { capture, launch } from "./capture.mjs";

const { origin, seconds, pages } = JSON.parse(
  await readFile(process.argv[2], "utf8"),
);
const deadline = Date.now() + seconds * 1000;
// A browser that hangs must not hold up the deploy.
setTimeout(() => process.exit(3), (seconds + 40) * 1000).unref();

const browser = await launch(["--disable-dev-shm-usage"]);
console.log("walk-started");
const broken = [];
const slow = [];
let opened = 0;
for (const { path, cookie, binding } of pages) {
  if (Date.now() > deadline) break;
  const faults = new Set();
  const watched = {
    async newContext(options) {
      const context = await browser.newContext(options);
      context.on("weberror", (event) =>
        faults.add(`crashed: ${event.error()?.message ?? "unknown"}`),
      );
      context.on("console", (message) => {
        // Retain the legacy diagnostic for older browser builds.
        if (
          message.type() === "error" &&
          message.text().startsWith("Unreadable answer:")
        )
          faults.add("The page reported a read error.");
      });
      return context;
    },
  };
  try {
    const { state } = await capture(watched, {
      origin,
      target: path,
      size: "desktop",
      scale: 1,
      cookie,
      binding,
      settleBudget: 20000,
      rejectReadErrors: true,
    });
    if (state !== "ready") slow.push(path);
  } catch (error) {
    faults.add(error?.message ?? "The page could not be opened.");
  }
  opened += 1;
  if (faults.size)
    broken.push({
      path,
      faults: [...faults].slice(0, 3).map((fault) => fault.slice(0, 200)),
    });
}
await browser.close();
console.log(
  JSON.stringify({ opened, not_opened: pages.length - opened, slow, broken }),
);
process.exit(0);
