// The search words as the service reads them (internal/search/words.go): a word
// also matches longer words that start with it, and a quoted phrase is exact.
export type SearchTerm = { words: string[]; phrase: boolean };
type Word = { text: string; start: number; end: number };

// Same default unicode61 Latin accent fold as internal/search/words.go.
// Do not apply broad NFD normalization: multi-accent precomposed forms can
// remain distinct in SQLite's default remove_diacritics=1 mode.
const latinFoldGroups = [
  'aÀÁÂÃÄÅàáâãäåĀāĂăĄąǍǎȀȁȂȃȦȧḀḁẠạẢả',
  'bḂḃḄḅḆḇ',
  'cÇçĆćĈĉĊċČč',
  'dĎďḊḋḌḍḎḏḐḑḒḓ',
  'eÈÉÊËèéêëĒēĔĕĖėĘęĚěȄȅȆȇȨȩḘḙḚḛẸẹẺẻẼẽ',
  'fḞḟ',
  'gĜĝĞğĠġĢģǦǧǴǵḠḡ',
  'hĤĥȞȟḢḣḤḥḦḧḨḩḪḫẖ',
  'iÌÍÎÏìíîïĨĩĪīĬĭĮįİǏǐȈȉȊȋḬḭỈỉỊị',
  'jĴĵǰ',
  'kĶķǨǩḰḱḲḳḴḵ',
  'lĹĺĻļĽľḶḷḺḻḼḽ',
  'mḾḿṀṁṂṃ',
  'nÑñŃńŅņŇňǸǹṄṅṆṇṈṉṊṋ',
  'oÒÓÔÕÖòóôõöŌōŎŏŐőƠơǑǒǪǫȌȍȎȏȮȯỌọỎỏ',
  'pṔṕṖṗ',
  'rŔŕŖŗŘřȐȑȒȓṘṙṚṛṞṟ',
  'sŚśŜŝŞşŠšſȘșṠṡṢṣẛ',
  'tŢţŤťȚțṪṫṬṭṮṯṰṱẗ',
  'uÙÚÛÜùúûüŨũŪūŬŭŮůŰűŲųƯưǓǔȔȕȖȗṲṳṴṵṶṷỤụỦủ',
  'vṼṽṾṿ',
  'wŴŵẀẁẂẃẄẅẆẇẈẉẘ',
  'xẊẋẌẍ',
  'yÝýÿŶŷŸȲȳẎẏẙỲỳỴỵỶỷỸỹ',
  'zŹźŻżŽžẐẑẒẓẔẕ',
];
const latinFold = new Map<string, string>();
for (const group of latinFoldGroups) {
  const [target, ...letters] = [...group];
  for (const letter of letters) latinFold.set(letter, target);
}
// Unicode 6.1 case mappings differ from modern JavaScript lowercasing.
// Exact aliases and identity ranges (first, last, stride) match the Go table
// verified against SQLite's pinned unicode61 vocabulary.
const unicode61CaseOverrides = new Map<string, string>([
  ['µ', 'μ'],
  ['ς', 'σ'],
  ['ϐ', 'β'],
  ['ϑ', 'θ'],
  ['ϕ', 'φ'],
  ['ϖ', 'π'],
  ['ϰ', 'κ'],
  ['ϱ', 'ρ'],
  ['ϵ', 'ε'],
  ['ι', 'ι'],
  ['Å', 'a'],
]);
for (const [first, last, stride] of [
  [0x37f, 0x37f, 1],
  [0x528, 0x52e, 2],
  [0x1c89, 0x1c89, 1],
  [0x1c90, 0x1cba, 1],
  [0x1cbd, 0x1cbf, 1],
  [0x2c2f, 0x2c2f, 1],
  [0xa698, 0xa69a, 2],
  [0xa796, 0xa79e, 2],
  [0xa7ab, 0xa7ae, 1],
  [0xa7b0, 0xa7b4, 1],
  [0xa7b6, 0xa7c4, 2],
  [0xa7c5, 0xa7c7, 1],
  [0xa7c9, 0xa7cb, 2],
  [0xa7cc, 0xa7dc, 2],
  [0xa7f5, 0xa7f5, 1],
  [0x104b0, 0x104d3, 1],
  [0x10570, 0x1057a, 1],
  [0x1057c, 0x1058a, 1],
  [0x1058c, 0x10592, 1],
  [0x10594, 0x10595, 1],
  [0x10c80, 0x10cb2, 1],
  [0x10d50, 0x10d65, 1],
  [0x118a0, 0x118bf, 1],
  [0x16e40, 0x16e5f, 1],
  [0x16ea0, 0x16eb8, 1],
  [0x1e900, 0x1e921, 1],
]) {
  for (let code = first; code <= last; code += stride) {
    const character = String.fromCodePoint(code);
    unicode61CaseOverrides.set(character, character);
  }
}
const diacritic = /[\u0300-\u0304\u0306-\u030c\u030f\u0311\u031b\u0323-\u0328\u032d\u032e\u0330\u0331]/u;
const token = /[\p{L}\p{N}\p{Co}]/u;
// The service uses Go's Unicode 17.0 categories, whereas the supported
// Node 22.22/ICU 77 engine has Unicode 16.0. These are exactly the 26 ranges
// added to L/N/Co between those editions (4,657 code points, no removals),
// checked against Go's pinned tables; holes and new symbols remain separators.
const unicode17TokenAdditions =
  /[\u{088f}\u{0c5c}\u{0cdc}\u{a7ce}-\u{a7cf}\u{a7d2}\u{a7d4}\u{a7f1}\u{10940}-\u{10959}\u{10ec5}-\u{10ec7}\u{11db0}-\u{11ddb}\u{11de0}-\u{11de9}\u{16ea0}-\u{16eb8}\u{16ebb}-\u{16ed3}\u{16ff2}-\u{16ff6}\u{187f8}-\u{187ff}\u{18d09}-\u{18d1e}\u{18d80}-\u{18df2}\u{1e6c0}-\u{1e6de}\u{1e6e0}-\u{1e6e2}\u{1e6e4}-\u{1e6e5}\u{1e6e7}-\u{1e6ed}\u{1e6f0}-\u{1e6f4}\u{1e6fe}-\u{1e6ff}\u{2b73a}-\u{2b73f}\u{2cea2}-\u{2cead}\u{323b0}-\u{33479}]/u;
const cherokee = /\p{Script=Cherokee}/u;

function words(text: string): Word[] {
  const result: Word[] = [];
  let at = 0,
    start = -1,
    folded = '';
  const finish = () => {
    if (start < 0) return;
    result.push({ text: folded, start, end: at });
    start = -1;
    folded = '';
  };
  for (const character of text) {
    if (token.test(character) || unicode17TokenAdditions.test(character)) {
      if (start < 0) start = at;
      // Lowercase one code point at a time (not contextual final sigma).
      // Cherokee case was added after Unicode 6.1; preserve it as SQLite does.
      folded +=
        latinFold.get(character) ??
        unicode61CaseOverrides.get(character) ??
        (cherokee.test(character) ? character : character.toLowerCase());
    } else if (!diacritic.test(character)) finish();
    at += character.length;
  }
  finish();
  return result;
}

export function searchTerms(query: string): SearchTerm[] {
  const terms: SearchTerm[] = [];
  const sections = query.split('"');
  sections.forEach((section, index) => {
    const found = words(section).map((word) => word.text);
    if (!found.length) return;
    // Only a closed quoted section groups words into an ordered phrase.
    // The same tokenizer as Go handles punctuation, emoji and all whitespace.
    if (index % 2 === 1 && index < sections.length - 1) terms.push({ words: found, phrase: true });
    else found.forEach((word) => terms.push({ words: [word], phrase: false }));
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
        const prefix = !term.phrase && term.words.length === 1 && [...term.words[0]].length > 1;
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
