// The search words as the service reads them (internal/search/words.go): a word
// also matches longer words that start with it, and a quoted phrase is exact.
export type SearchTerm = { words: string[]; phrase: boolean };
type Word = { text: string; start: number; end: number };

function words(text: string): Word[] {
  return [...text.matchAll(/[\p{L}\p{N}\p{M}\p{Co}]+/gu)].map((match) => ({
    text: match[0].toLowerCase(),
    start: match.index,
    end: match.index + match[0].length,
  }));
}

export function searchTerms(query: string): SearchTerm[] {
  const terms: SearchTerm[] = [];
  const add = (text: string, phrase: boolean) => {
    const found = words(text).map((word) => word.text);
    if (found.length) terms.push({ words: found, phrase });
  };
  const sections = query.split('"');
  sections.forEach((section, index) => {
    // An odd section is inside quotes, unless its closing quote is missing.
    if (index % 2 === 1 && index < sections.length - 1) add(section, true);
    else section.split(/\s+/u).forEach((word) => add(word, false));
  });
  return terms;
}

/** Splits text into runs that match the query's words and runs that don't. */
export function highlightParts(text: string, query: string): { text: string; match: boolean }[] {
  const terms = searchTerms(query);
  const found = words(text);
  const ranges: { start: number; end: number }[] = [];
  for (let i = 0; i < found.length; i++) {
    const length = Math.max(
      0,
      ...terms.map((term) => {
        const last = term.words.length - 1;
        const prefix = !term.phrase && [...term.words[last]].length > 1;
        const matches = term.words.every((want, n) => {
          const got = found[i + n]?.text;
          return got !== undefined && (got === want || (prefix && n === last && got.startsWith(want)));
        });
        return matches ? term.words.length : 0;
      }),
    );
    if (!length) continue;
    const start = found[i].start;
    const end = found[i + length - 1].end;
    const previous = ranges[ranges.length - 1];
    // A later phrase can start inside an earlier one and extend its match.
    // Inspect every word, then join only overlapping ranges.
    if (previous && start < previous.end) previous.end = Math.max(previous.end, end);
    else ranges.push({ start, end });
  }
  const parts: { text: string; match: boolean }[] = [];
  let at = 0;
  for (const range of ranges) {
    if (range.start > at) parts.push({ text: text.slice(at, range.start), match: false });
    parts.push({ text: text.slice(range.start, range.end), match: true });
    at = range.end;
  }
  if (at < text.length) parts.push({ text: text.slice(at), match: false });
  return parts;
}
