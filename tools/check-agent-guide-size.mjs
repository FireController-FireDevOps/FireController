// Every agent session loads AGENTS.md, so it stays about a page. To add a rule,
// replace one, move the detail to a skill or doc, or enforce it in code.
import { readFileSync } from "node:fs";

const limit = 900;
const words = readFileSync("AGENTS.md", "utf8")
  .split(/\s+/)
  .filter(Boolean).length;
if (words > limit) {
  console.error(`AGENTS.md has ${words} words; the limit is ${limit}.`);
  process.exit(1);
}
console.log(`AGENTS.md: ${words} of ${limit} words.`);
