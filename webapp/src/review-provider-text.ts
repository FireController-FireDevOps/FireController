// Presentation only: retained finding text is never rewritten. Code is protected
// before recognizing provider HTML, including code inside quoted wrappers.
interface ProtectedCode {
  source: string;
  block: boolean;
}

type MarkdownContainer = { kind: 'quote' } | { kind: 'list'; width: number };
interface MarkdownContainers {
  items: MarkdownContainer[];
  firstQuote: number;
}
const noContainers: MarkdownContainers = { items: [], firstQuote: -1 };

const quoteMarker = /^ {0,3}>/u;
const listMarker = /^( {0,3}(?:[-+*]|\d{1,9}[.)]))([ \t]+|$)/u;
const thematicBreak = /^ {0,3}(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/u;
const codeIndent = /^(?: {4}| {0,3}\t)/u;
const equalsSetextUnderline = /^ {0,3}=+[ \t]*$/u;
const dashSetextUnderline = /^ {0,3}-+[ \t]*$/u;

function stripIndent(line: string, wanted: number, column: number) {
  let width = 0,
    offset = 0;
  while (width < wanted && (line[offset] === ' ' || line[offset] === '\t')) {
    width += line[offset++] === '\t' ? 4 - ((column + width) % 4) : 1;
  }
  return width >= wanted ? ' '.repeat(width - wanted) + line.slice(offset) : undefined;
}

function stripQuote(line: string, column: number) {
  const marker = line.match(quoteMarker);
  if (!marker) return;
  column += marker[0].length;
  line = line.slice(marker[0].length);
  if (line[0] === ' ' || line[0] === '\t') {
    // A quote consumes one optional column, not an entire tab.
    const remaining = line[0] === '\t' ? 3 - (column % 4) : 0;
    line = ' '.repeat(remaining) + line.slice(1);
    column++;
  }
  return { body: line, column };
}

function continueMarkdownLine(body: string, containers: MarkdownContainers) {
  // A blank needs no indentation to continue a list, but it cannot continue
  // a quote without a marker. No parser uses a blank line's final column.
  if (!body.trim()) {
    return { body: '', matched: containers.firstQuote < 0 ? containers.items.length : containers.firstQuote,
      column: 0, blank: true };
  }
  let matched = 0,
    column = 0;
  for (const item of containers.items) {
    if (item.kind === 'quote') {
      const quoted = stripQuote(body, column);
      if (!quoted) break;
      ({ body, column } = quoted);
    } else {
      const indented = stripIndent(body, item.width, column);
      if (indented === undefined && body.trim()) break;
      body = indented ?? '';
      column += item.width;
    }
    matched++;
  }
  return { body, matched, column, blank: false };
}

function scanMarkdownLine(line: string, previous: MarkdownContainers) {
  const continuation = continueMarkdownLine(line, previous);
  let { body, column } = continuation;
  const { matched } = continuation;
  if (continuation.blank) {
    const containers = matched === previous.items.length ? previous
      : { items: previous.items.slice(0, matched), firstQuote: -1 };
    return { body, containers, matched, firstLineListCode: false };
  }
  const items = previous.items.slice(0, matched);
  let firstQuote = previous.firstQuote < matched ? previous.firstQuote : -1;
  let firstLineListCode = false;
  for (;;) {
    const quoted = stripQuote(body, column);
    if (quoted) {
      if (firstQuote < 0) firstQuote = items.length;
      items.push({ kind: 'quote' });
      ({ body, column } = quoted);
      continue;
    }
    if (thematicBreak.test(body)) break;
    const item = body.match(listMarker);
    if (!item) break;
    let padding = 0;
    for (const char of item[2]) {
      padding += char === '\t' ? 4 - ((column + item[1].length + padding) % 4) : 1;
    }
    // More than four columns after a marker use one continuation column
    // and leave at least four columns for the literal indented block.
    const width = item[1].length + (padding > 4 ? 1 : Math.max(1, padding));
    items.push({ kind: 'list', width });
    column += width;
    body = body.slice(item[0].length);
    if (padding > 4) {
      body = ' '.repeat(padding - 1) + body;
      firstLineListCode = true;
      break;
    }
  }
  return { body, containers: { items, firstQuote }, matched, firstLineListCode };
}

function protectCode(source: string) {
  const tokenBase = '\uE000review-code-';
  // Pick a namespace absent from the bounded input. Its numeric identifier
  // grows with the number of distinct prefixes, not the length of any one run.
  const namespaces = new Set(Array.from(source.matchAll(/\uE000review-code-(\d+):/gu), (match) => match[1]));
  let namespace = 0;
  while (namespaces.has(String(namespace))) namespace++;
  const prefix = `${tokenBase}${namespace}:`;
  const tokenPattern = () => new RegExp(`${prefix}(\\d+)\uE001`, 'gu');
  const code: ProtectedCode[] = [];
  const protect = (value: string, block: boolean) => {
    const token = `${prefix}${code.length}\uE001`;
    code.push({ source: value, block });
    return token;
  };
  const lines = source.replace(/\r\n?/gu, '\n').split('\n');
  const blocks: string[] = [];
  const heading = /^ {0,3}#{1,6}(?:[ \t]|$)/u;
  const inlineBoundaries = new Set<number>();
  let boundary = true;
  let containers = noContainers;
  let previous: MarkdownContainer | undefined;
  for (let i = 0; i < lines.length; i++) {
    let scan = scanMarkdownLine(lines[i], containers);
    if (!boundary && scan.matched === containers.items.length) {
      const continued = continueMarkdownLine(lines[i], containers);
      if (dashSetextUnderline.test(continued.body)) {
        scan = { ...scan, body: continued.body, containers };
      }
    }
    // Only an already-open paragraph can accept a lazy continuation.
    // Keep explicit sibling markers and block starts as separate chunks.
    if (!boundary && containers.firstQuote >= 0 && scan.matched < containers.items.length) {
      const partial = continueMarkdownLine(lines[i], containers);
      if (scan.containers.items.length === partial.matched && partial.body.trim()
          && !heading.test(partial.body) && !thematicBreak.test(partial.body)
          && !equalsSetextUnderline.test(partial.body) && !listMarker.test(partial.body)
          && !/^ {0,3}(?:`{3,}|~{3,}|<(?:!--|[!/?:]|\/?[a-z]))/iu.test(partial.body)) {
        scan = { ...scan, containers };
      }
    }
    containers = scan.containers;
    const { body, firstLineListCode } = scan;
    const current = containers.items.at(-1);
    if (current !== previous) inlineBoundaries.add(blocks.length);
    // Scan block comments in the same quote/list context as fenced code.
    // Once the container ends, the following lines belong to other blocks.
    if (/^ {0,3}<!--/u.test(body)) {
      let end = i;
      let close = lines[i].indexOf('-->', lines[i].indexOf('<!--') + 4);
      while (close < 0 && end + 1 < lines.length) {
        if (continueMarkdownLine(lines[end + 1], containers).matched < containers.items.length) break;
        end++;
        close = lines[end].indexOf('-->');
      }
      inlineBoundaries.add(blocks.length);
      if (close < 0 && !containers.items.length) {
        blocks.push(protect(lines.slice(i, end + 1).join('\n'), false));
      } else {
        const suffix = close < 0 ? '' : lines[end].slice(close + 3);
        const prefix = lines[i].slice(0, lines[i].indexOf('<!--'));
        blocks.push(suffix.trim() || current ? prefix + suffix : '');
      }
      i = end;
      boundary = true;
      previous = current;
      continue;
    }
    const opening = body.match(/^ {0,3}(`{3,}|~{3,})/u);
    // CommonMark forbids backticks in a backtick fence's info string.
    // Leave such a line for inline-code protection instead of consuming
    // the remaining paragraphs as part of an unfinished fence.
    if (!opening || (opening[1][0] === '`' && body.slice(opening[0].length).includes('`'))) {
      const codeAtBoundary = (boundary || current !== previous) && body.trim() && codeIndent.test(body);
      if (firstLineListCode || codeAtBoundary) {
        // Indented code starts at a block boundary, not in a running paragraph.
        // Keep intervening blanks only when the same block resumes.
        let end = i;
        for (let j = i + 1; j < lines.length; j++) {
          const next = continueMarkdownLine(lines[j], containers);
          if (next.matched < containers.items.length || (next.body.trim() && !codeIndent.test(next.body))) break;
          if (next.body.trim()) end = j;
        }
        blocks.push(protect(lines.slice(i, end + 1).join('\n'), true));
        i = end;
        boundary = true;
      } else {
        // Keep a Setext title's own inline lines together, but stop before the following block.
        const setext: boolean = !boundary && current === previous &&
          (equalsSetextUnderline.test(body) || dashSetextUnderline.test(body));
        const blockBoundary: boolean = heading.test(body) || (!setext && thematicBreak.test(body));
        if (blockBoundary) {
          inlineBoundaries.add(blocks.length);
          inlineBoundaries.add(blocks.length + 1);
        }
        blocks.push(lines[i]);
        if (setext) inlineBoundaries.add(blocks.length);
        boundary = body.trim() === '' || blockBoundary || setext;
      }
      previous = current;
      continue;
    }
    boundary = true;
    previous = current;
    const fence = opening[1];
    const closing = new RegExp(`^ {0,3}${fence[0]}{${fence.length},}[ \\t]*$`, 'u');
    let end = i + 1;
    for (; end < lines.length; end++) {
      const next = continueMarkdownLine(lines[end], containers);
      if (next.matched < containers.items.length) break;
      if (closing.test(next.body)) {
        end++;
        break;
      }
    }
    blocks.push(protect(lines.slice(i, end).join('\n'), true));
    i = end - 1;
  }
  // Backtick spans can cross lines within one paragraph. Match equal-length
  // delimiters so a tag inside an inline example stays literal.
  const protectInline = (text: string) => {
    const spans = Array.from(text.matchAll(/`+/gu));
    // Index the next run of each length once. Unmatched runs are literal,
    // and must not prevent later, differently sized delimiters from pairing.
    const next = new Map<number, number>();
    const closeAt = new Array<number>(spans.length);
    const openAt = new Array<number>(spans.length);
    for (let i = spans.length - 1; i >= 0; i--) {
      const { index } = spans[i];
      const length = spans[i][0].length;
      let slash = index;
      while (slash > 0 && text[slash - 1] === '\\') slash--;
      // An escape consumes just the first opening backtick. Inside an
      // already open span all backticks remain eligible as raw closers.
      const escaped = (index - slash) % 2;
      const openLength = length - escaped;
      openAt[i] = index + escaped;
      closeAt[i] = openLength ? next.get(openLength) ?? -1 : -1;
      next.set(length, i);
    }
    let result = '',
      from = 0;
    for (let i = 0; i < spans.length; i++) {
      const closing = closeAt[i];
      if (closing < 0) continue;
      const start = openAt[i];
      const end = spans[closing].index + spans[closing][0].length;
      result += text.slice(from, start) + protect(text.slice(start, end), false);
      from = end;
      i = closing;
    }
    return result + text.slice(from);
  };
  // Neither a code block nor an empty line (including inside a quote)
  // permits an inline span to cross into the next paragraph.
  const protectInlineBlocks = (value: string) =>
    value
      .split(new RegExp(`(${prefix}\\d+\uE001)`, 'gu'))
      .map((part) =>
        part.startsWith(prefix)
          ? part
          : part
              .split(/(\n[ \t]*(?:>[ \t]*)*\n)/u)
              .map((segment, index) => (index % 2 ? segment : protectInline(segment)))
              .join(''),
      )
      .join('');
  // ATX headings and thematic breaks isolate inline spans even without
  // adjacent blank lines. Use the container-aware scan above.
  const chunks: string[] = [];
  let from = 0;
  for (const i of inlineBoundaries) {
    if (i > from) chunks.push(protectInlineBlocks(blocks.slice(from, i).join('\n')));
    from = i;
  }
  if (from < blocks.length) chunks.push(protectInlineBlocks(blocks.slice(from).join('\n')));
  const text = chunks.join('\n');
  // Outside code, an odd run of backslashes escapes the angle opener.
  // Shield it before disclosure, comment and provider decoration parsing.
  const literalText = text.replace(/\\+<?/gu, (run) =>
    run.endsWith('<') && run.length % 2 === 0 ? run.slice(0, -2) + protect('\\<', false) : run,
  );
  return {
    text: literalText,
    blockSourceLine(value: string) {
      const token = tokenPattern().exec(value);
      const entry = token && token[0] === value ? code[Number(token[1])] : undefined;
      return entry?.block ? entry.source.split('\n', 1)[0] : value;
    },
    restore(value: string, includeBlocks = true) {
      return value.replace(tokenPattern(), (token, index: string) => {
        const entry = code[Number(index)];
        return entry && (includeBlocks || !entry.block) ? entry.source : token;
      });
    },
  };
}

// Strip recognized tag syntax, not ordinary comparisons or autolinks.
function stripHeadingTags(value: string): string {
  const parts: string[] = [];
  let from = 0;
  for (const tag of providerTags(value)) {
    parts.push(value.slice(from, tag.start));
    from = tag.end;
  }
  parts.push(value.slice(from));
  return parts.join('');
}

const trailingHeadingPunctuation = /[\s:.]/u;

function stripTrailingHeadingPunctuation(value: string): string {
  let end = value.length;
  while (end > 0 && trailingHeadingPunctuation.test(value[end - 1])) end--;
  return value.slice(0, end);
}

function headingText(value: string, preserveCode = false): string {
  return stripTrailingHeadingPunctuation(stripHeadingTags(value
    .trim()
    .replace(/^(?:>[ \t]*)+/u, '')
    .replace(/^#{1,6}\s+/u, ''))
    .replace(/[*_`]/gu, '')
    .replace(preserveCode ? /^[^\p{L}\p{N}\uE000]+/u : /^[^\p{L}\p{N}]+/u, '')
  )
    .replace(/\s+/gu, ' ')
    .toLowerCase();
}

function technicalHeading(value: string): boolean {
  return /^(?:prompt for ai agents?|ai (?:agent )?prompt|suggested (?:change|fix|code)|code suggestion|committable suggestion|proposed (?:fix|refactor)|tools?|diagnostics?|analysis chain|verification (?:output|details)|script (?:output|executed)|supported by static analysis|learn more)$/u.test(
    headingText(value),
  );
}

// A section label is a heading or a bare provider label. A plain line that
// ends like a sentence ("Learn more.") is prose and keeps what follows it.
function technicalLabel(value: string): boolean {
  if (!technicalHeading(value)) return false;
  return /^ {0,3}#{1,6}(?:[ \t]|$)/u.test(value) || !/[.!?][*_`]*[ \t]*$/u.test(value);
}

interface ProviderTag {
  name: string;
  start: number;
  end: number;
  closing: boolean;
}

// Advance through input and quoted attributes once. A new opener outside
// quotes abandons the previous candidate without retrying its suffix.
function providerTags(text: string): ProviderTag[] {
  const head = /<(\/?)([a-z][\w-]*)(?=[\s/>])/iyu;
  const tags: ProviderTag[] = [];
  let scan = 0;
  while ((scan = text.indexOf('<', scan)) >= 0) {
    const start = scan++;
    head.lastIndex = start;
    const match = head.exec(text);
    if (!match) continue;
    let quote = '';
    for (scan = head.lastIndex; scan < text.length; scan++) {
      const char = text[scan];
      if (quote) {
        if (char === quote) quote = '';
      } else if (char === '"' || char === "'") {
        quote = char;
      } else if (char === '<') {
        break;
      } else if (char === '>') {
        tags.push({ name: match[2].toLowerCase(), start, end: ++scan, closing: match[1] === '/' });
        break;
      }
    }
  }
  return tags;
}

function withoutClosedComments(text: string): string {
  const parts: string[] = [];
  let from = 0;
  for (;;) {
    const open = text.indexOf('<!--', from);
    if (open < 0) break;
    const close = text.indexOf('-->', open + 4);
    if (close < 0) break;
    parts.push(text.slice(from, open));
    from = close + 3;
  }
  parts.push(text.slice(from));
  return parts.join('');
}

function nextClosingTags(tags: ProviderTag[]): number[] {
  const last = new Map<string, number>();
  const closes: number[] = new Array(tags.length).fill(-1);
  for (let i = tags.length - 1; i >= 0; i--) {
    const tag = tags[i];
    if (tag.closing) last.set(tag.name, i);
    else closes[i] = last.get(tag.name) ?? -1;
  }
  return closes;
}

function rewriteElements(
  text: string,
  replace: (tag: ProviderTag, close: ProviderTag) => string | undefined,
): string {
  const tags = providerTags(text);
  const closes = nextClosingTags(tags);
  const parts: string[] = [];
  let from = 0;
  for (let i = 0; i < tags.length; i++) {
    const close = closes[i];
    if (close < 0) continue;
    const tag = tags[i];
    const replacement = replace(tag, tags[close]);
    if (replacement === undefined) continue;
    parts.push(text.slice(from, tag.start), replacement);
    from = tags[close].end;
    i = close;
  }
  parts.push(text.slice(from));
  return parts.join('');
}

function omitTechnicalDetails(text: string, blockSourceLine: (value: string) => string): string {
  const lineBounds: { start: number; firstTag: number; container: MarkdownContainer | undefined }[] = [];
  const containerEnds = new Map<MarkdownContainer, number>();
  let containers = noContainers;
  let offset = 0;
  for (const line of text.split('\n')) {
    const scan = scanMarkdownLine(blockSourceLine(line), containers);
    for (let i = scan.matched; i < containers.items.length; i++) containerEnds.set(containers.items[i], offset);
    containers = scan.containers;
    lineBounds.push({ start: offset, firstTag: offset + line.indexOf('<'), container: containers.items.at(-1) });
    offset += line.length + 1;
  }
  const tags = providerTags(text);
  const closes = nextClosingTags(tags);
  const stack: { tagStart: number; start: number; limit: number; technical: boolean }[] = [];
  const ends = new Map<number, { start: number; end: number }>();
  const prefix = /^[ \t]*(?:\n[ \t]*(?:>[ \t]*)*)*$/u;
  const nextBoundary: number[] = [];
  let boundary = tags.length;
  for (let i = tags.length - 1; i >= 0; i--) {
    nextBoundary[i] = boundary;
    if (tags[i].name === 'details' || tags[i].name === 'summary') boundary = i;
  }
  let line = 0;
  const finish = (item: (typeof stack)[number] | undefined, end: number) => {
    if (item?.technical) ends.set(item.tagStart, { start: item.start, end });
  };
  for (let i = 0; i < tags.length; i++) {
    const tag = tags[i];
    if (tag.name !== 'details') continue;
    while (stack.length && stack[stack.length - 1].limit <= tag.start) {
      const expired = stack.pop()!;
      finish(expired, expired.limit);
    }
    while (line + 1 < lineBounds.length && lineBounds[line + 1].start <= tag.start) line++;
    const context = lineBounds[line];
    const limit = (context.container && containerEnds.get(context.container)) ?? text.length;
    if (tag.closing) {
      finish(stack.pop(), tag.end);
    } else {
      const label = tags[i + 1];
      const close = closes[i + 1] ?? -1;
      const technical = !!label && label.name === 'summary' && !label.closing && close >= 0 && tags[close].end <= limit &&
        prefix.test(text.slice(tag.end, label.start)) &&
        // Inspect only the immediate label, never re-read a nested disclosure.
        nextBoundary[i + 1] === close &&
        technicalHeading(text.slice(label.end, tags[close].start).replace(/\n[ \t]*(?:>[ \t]*)+/gu, '\n'));
      // Omitting a whole container's first disclosure also removes its
      // otherwise empty Markdown marker, but never preceding visible prose.
      const markerOnly = technical && context.container && context.firstTag === tag.start &&
        !scanMarkdownLine(text.slice(context.start, tag.start) + '<', noContainers).body.slice(0, -1).trim();
      const start = markerOnly ? context.start : tag.start;
      stack.push({ tagStart: tag.start, start, limit, technical });
    }
  }
  for (const item of stack) finish(item, item.limit);
  const parts: string[] = [];
  let from = 0;
  for (const tag of tags) {
    const range = ends.get(tag.start);
    if (!range || range.start < from) continue;
    const quote = range.start < tag.start ? text.slice(range.start, tag.start) : '';
    const separator = !emptyQuote.test(quote) ? '\n\n'
      : quote.trimEnd() + (text[range.end] === '\n' ? '' : '\n');
    parts.push(text.slice(from, range.start), separator);
    from = range.end;
  }
  parts.push(text.slice(from));
  return parts.join('');
}

function unwrapProviderHTML(text: string): string {
  text = rewriteElements(text, (tag) => ['script', 'style', 'picture'].includes(tag.name) ? '' : undefined);
  const decoratedSummary = /\s*<strong>\s*(?:Critical|Major|Minor|Trivial)\s*<\/strong>\s*·/iyu;
  text = rewriteElements(text, (tag, close) => {
    if (tag.name !== 'summary') return;
    decoratedSummary.lastIndex = tag.end;
    if (decoratedSummary.test(text) && decoratedSummary.lastIndex <= close.start) return '\n\n';
  });
  const parts: string[] = [];
  let from = 0;
  const replacement = (name: string, tag: string) => {
    switch (name.toLowerCase()) {
      case 'picture':
      case 'source':
      case 'img':
        return '';
      case 'details':
      case 'summary':
      case 'blockquote':
      case 'dl':
      case 'dt':
      case 'dd':
      case 'p':
        return '\n\n';
      case 'br':
        return '\n';
      case 'strong':
      case 'b':
        return '**';
      case 'em':
      case 'i':
        return '_';
      case 'code':
        return '`';
      default:
        return tag;
    }
  };
  for (const tag of providerTags(text)) {
    parts.push(text.slice(from, tag.start), replacement(tag.name, text.slice(tag.start, tag.end)));
    from = tag.end;
  }
  parts.push(text.slice(from));
  return parts.join('');
}

function providerMetadata(line: string): boolean {
  const source = line.trim().replace(/^(?:>[ \t]*)+/u, '');
  for (const separator of [' · ', ' | ']) {
    const fields = source.split(separator);
    if (fields.length !== 3 || !fields.every((field) => /^\*\*.+\*\*$/u.test(field))) continue;
    const [first, second, effort] = fields.map((field) => headingText(field));
    const severity = /^(?:critical|major|minor|trivial)$/u;
    const category = /^(?:functional correctness|stability & availability|maintainability & code quality|security & privacy|performance(?: & scalability)?|testing(?: & quality assurance)?|documentation|developer experience)$/u;
    return /^(?:quick win|moderate effort|heavy lift)$/u.test(effort) &&
      ((severity.test(first) && category.test(second)) || (category.test(first) && severity.test(second)));
  }
  const legacyFields = headingText(line).split(/\s*\|\s*/u);
  return (
    legacyFields.length >= 2 &&
    legacyFields.length <= 4 &&
    /^(?:potential issue|nitpick|suggestion|refactor suggestion|security issue|bug)$/u.test(legacyFields[0]) &&
    legacyFields
      .slice(1)
      .some((field) => /^(?:[^\p{L}\p{N}]*)(?:critical|major|minor|trivial|high|medium|low|info|p[0-3])$/u.test(field))
  );
}

function tableFields(line: string): { quoteDepth: number; fields: string[] } {
  let quoteDepth = 0,
    column = 0;
  for (let quoted = stripQuote(line, column); quoted; quoted = stripQuote(line, column)) {
    ({ body: line, column } = quoted);
    quoteDepth++;
  }
  const source = line.trim();
  const fields: string[] = [];
  let start = 0,
    escapes = 0;
  for (let i = 0; i < source.length; i++) {
    if (source[i] === '|' && escapes % 2 === 0) {
      if (i > 0) fields.push(source.slice(start, i).trim());
      start = i + 1;
    }
    escapes = source[i] === '\\' ? escapes + 1 : 0;
  }
  if (start < source.length) fields.push(source.slice(start).trim());
  return { quoteDepth, fields };
}

function markdownTableHeader(line: string, delimiter: string | undefined): boolean {
  if (!delimiter || !line.includes('|')) return false;
  const header = tableFields(line);
  const rule = tableFields(delimiter);
  return header.quoteDepth === rule.quoteDepth && header.fields.length >= 2 &&
    rule.fields.length === header.fields.length && rule.fields.every((cell) => /^:?-+:?$/u.test(cell));
}

function literalHeadingText(value: string): string {
  const protectedCode = protectCode(value);
  // Keep the token opener through leading-punctuation trimming so a code-only
  // heading restores to its literal spelling, rather than a shared token ID.
  return protectedCode.restore(headingText(protectedCode.text, true), false);
}

function quoteDepth(line: string): number {
  let depth = 0;
  let column = 0;
  for (let quoted = stripQuote(line, column); quoted; quoted = stripQuote(line, column)) {
    ({ body: line, column } = quoted);
    depth++;
  }
  return depth;
}

const emptyQuote = /^[ \t]*(?:>[ \t]*)+$/u;

function cleanedLines(
  text: string,
  title: string,
  compact: boolean,
  restore: (value: string) => string,
  blockSourceLine?: (value: string) => string,
): string {
  let first = true;
  let technical: { level: number; container: MarkdownContainer | undefined } | undefined;
  let containers = noContainers;
  const result: string[] = [];
  const lines = unwrapProviderHTML(text).split('\n');
  const nextNonblank: (string | undefined)[] = [];
  let nextLine: string | undefined;
  for (let i = lines.length - 1; i >= 0; i--) {
    nextNonblank[i] = nextLine;
    if (lines[i].trim()) nextLine = lines[i];
  }
  for (const [index, line] of lines.entries()) {
    if (compact) {
      const sourceLine = blockSourceLine?.(line) ?? line;
      const scan = scanMarkdownLine(sourceLine, containers);
      if (technical?.container && scan.matched < containers.items.length
          && containers.items.indexOf(technical.container, scan.matched) >= 0) {
        technical = undefined;
      }
      containers = scan.containers;
      if (sourceLine !== line) {
        // Scan the protected opening line for its real quote/list context,
        // then emit the same blank separator without exposing its contents.
        if (!technical) result.push('', '');
        continue;
      }
      const container = containers.items.at(-1);
      const level = scan.body.match(/^ {0,3}(#{1,6})(?:[ \t]|$)/u)?.[1].length;
      if (technical) {
        if (container !== technical.container || level === undefined || level > technical.level) continue;
        technical = undefined;
      }
      if (!codeIndent.test(scan.body) && technicalLabel(scan.body)) {
        technical = { container, level: level ?? 7 };
        continue;
      }
    }
    const metadata = providerMetadata(line);
    const table = (first || metadata) && markdownTableHeader(line, lines[index + 1]);
    if (metadata && !table) continue;
    if (/^[ \t]*(?:>[ \t]*)*(?:[-+*]|\d{1,9}[.)])[ \t]*$/u.test(line)) {
      const parent = scanMarkdownLine(line, noContainers);
      const marker = parent.containers.items.at(-1);
      const rawPrevious = result.at(-1) ?? '';
      const before = scanMarkdownLine(rawPrevious, noContainers);
      const isSetext = line.trimEnd().endsWith('-') && quoteDepth(rawPrevious) === quoteDepth(line)
        && before.body.trim() && before.containers.items.every((item) => item.kind === 'quote')
        && !/^ {0,3}#{1,6}(?:[ \t]|$)/u.test(before.body) && !codeIndent.test(before.body)
        && !thematicBreak.test(before.body);
      const next = nextNonblank[index];
      const continuation = next === undefined ? undefined : continueMarkdownLine(next, parent.containers);
      if (!isSetext && !(marker?.kind === 'list' && continuation?.matched === parent.containers.items.length)) {
        result.push('');
        continue;
      }
    }
    if (emptyQuote.test(line)) {
      result.push(line);
      continue;
    }
    if (first && line.trim()) {
      first = false;
      if (!table && literalHeadingText(restore(line)) === literalHeadingText(title)) continue;
    }
    result.push(line);
  }
  let next = '';
  const quoteSeparators = new Set<number>();
  for (let i = result.length - 1; i >= 0; i--) {
    if (emptyQuote.test(result[i])) {
      if (quoteDepth(result[i]) === quoteDepth(next)) quoteSeparators.add(i);
    } else next = result[i];
  }
  let previous = '';
  return result
    .filter((line, index) => {
      if (emptyQuote.test(line)) return quoteSeparators.has(index) && quoteDepth(line) === quoteDepth(previous);
      previous = line;
      return true;
    })
    .join('\n')
    .replace(/\n[ \t]*\n(?:[ \t]*\n)+/gu, '\n\n')
    .trim();
}

export interface ReviewProviderText {
  rationale: string;
  full: string;
}

// A display budget, not a retained-evidence limit. Keep this independent of
// the provider's ingestion limits so formatting work per finding stays bounded.
const providerDisplayLimit = 32 * 1024;

function displayExcerpt(value: string): string {
  let end = providerDisplayLimit;
  const tail = value.charCodeAt(end - 1);
  if (tail >= 0xd800 && tail <= 0xdbff) end--;
  return value.slice(0, end);
}

export function reviewProviderText(detail: string, title: string): ReviewProviderText {
  const truncated = detail.length > providerDisplayLimit;
  const protectedCode = protectCode(truncated ? displayExcerpt(detail) : detail);
  const boundedTitle = title.slice(0, providerDisplayLimit);
  const restoreInline = (value: string) => protectedCode.restore(value, false);
  const visible = withoutClosedComments(protectedCode.text);
  const full = protectedCode.restore(cleanedLines(visible, boundedTitle, false, restoreInline));
  return {
    rationale: protectedCode.restore(
      cleanedLines(
        omitTechnicalDetails(visible, protectedCode.blockSourceLine),
        boundedTitle,
        true,
        restoreInline,
        protectedCode.blockSourceLine,
      ),
    ),
    full: truncated ? full + '\n\n[Display text truncated.]' : full,
  };
}

export function reviewTextExcerpt(text: string, limit: number): { text: string; truncated: boolean } {
  const characters = Array.from(text.trim());
  if (characters.length <= limit) return { text: text.trim(), truncated: false };
  let excerpt = characters.slice(0, limit).join('');
  const boundary = Math.max(excerpt.lastIndexOf('\n'), excerpt.lastIndexOf(' '));
  if (boundary >= excerpt.length * 0.6) excerpt = excerpt.slice(0, boundary);
  return { text: excerpt.trimEnd() + '…', truncated: true };
}
