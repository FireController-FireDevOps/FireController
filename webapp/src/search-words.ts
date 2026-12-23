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
const diacritic = /[\u0300-\u0304\u0306-\u030c\u030f\u0311\u031b\u0323-\u0328\u032d\u032e\u0330\u0331]/u;
const token = /[\p{L}\p{N}\p{Co}]/u;
const cherokee = /\p{Script=Cherokee}/u;

function words(text: string): Word[] {
  const result: Word[] = [];
  let at = 0, start = -1, folded = '';
  const finish = () => {
    if (start < 0) return;
    result.push({ text: folded, start, end: at });
    start = -1;
    folded = '';
  };
  for (const character of text) {
    if (token.test(character)) {
      if (start < 0) start = at;
      // Lowercase one code point at a time (not contextual final sigma).
      // Cherokee case was added after Unicode 6.1; preserve it as SQLite does.
      folded += latinFold.get(character) ?? (character === 'ς' ? 'σ' : cherokee.test(character) ? character : character.toLowerCase());
    } else if (!diacritic.test(character)) finish();
    at += character.length;
  }
  finish();
  return result;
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
