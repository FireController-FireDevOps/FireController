import type { Nodes, Parents } from 'mdast';
import { fromMarkdown } from 'mdast-util-from-markdown';

// Presentation only: retained finding text is never rewritten. A CommonMark
// parser decides what is code, raw HTML and which quote or list item holds a
// line; cleanup edits only raw HTML and whole blocks, and every edit splices the
// original text, so code and untouched prose stay byte for byte.
//
// Comments are found with full CommonMark, where an HTML comment block runs to
// its closer or to the end of its quote or list item. Provider wrappers such as
// <details> or <blockquote> are then read as inline HTML (HTML blocks off), so
// the Markdown they wrap keeps its code spans and fences, as it does once the
// wrapper is unwrapped for display.

type Container = { start: number; end: number; startLine: number; endLine: number };

interface Outline {
  code: { start: number; end: number; startLine: number; endLine: number; block: boolean; value: string }[];
  html: { start: number; end: number; root: boolean }[];
  containers: Container[];
  lists: Container[];
  liveMarkers: Set<number>;
  // A heading or paragraph that starts on a line: its complete source range and level.
  blocks: Map<number, { start: number; end: number; endLine: number; level: number | undefined; inList: boolean }>;
}

function outline(text: string, htmlBlocks = false): Outline {
  const result: Outline = { code: [], html: [], containers: [], lists: [], liveMarkers: new Set(), blocks: new Map() };
  // This layout-only inventory excludes lists with other parsed block kinds.
  const ordinaryList = (node: Nodes): boolean =>
    node.type === 'paragraph' ||
    ((node.type === 'list' || node.type === 'listItem') && node.children.every(ordinaryList));
  const visit = (node: Nodes, root: boolean, inList: boolean) => {
    const position = node.position;
    if (!position || position.start.offset === undefined || position.end.offset === undefined) return;
    const range = {
      start: position.start.offset,
      end: position.end.offset,
      startLine: position.start.line,
      endLine: position.end.line,
    };
    switch (node.type) {
      case 'code':
      case 'inlineCode':
        result.code.push({ ...range, block: node.type === 'code', value: node.value });
        return;
      case 'html':
        result.html.push({ start: range.start, end: range.end, root });
        return;
      case 'heading':
      case 'paragraph':
        if (node.type === 'heading' && range.endLine > range.startLine) {
          result.liveMarkers.add(range.endLine);
        }
        if (!result.blocks.has(range.startLine)) {
          result.blocks.set(range.startLine, {
            start: range.start,
            end: range.end,
            endLine: range.endLine,
            level: node.type === 'heading' ? node.depth : undefined,
            inList,
          });
        }
        break;
      case 'list':
        if (root && !inList && ordinaryList(node)) result.lists.push(range);
        break;
      case 'blockquote':
      case 'listItem':
        if (node.type === 'listItem' && node.children[0]?.position?.start.line === range.startLine + 1) {
          result.liveMarkers.add(range.startLine);
        }
        result.containers.push(range);
        root = false;
        break;
    }
    if ('children' in node)
      for (const child of (node as Parents).children) visit(child, root, inList || node.type === 'listItem');
  };
  visit(parse(text, htmlBlocks ? undefined : { extensions: [{ disable: { null: ['htmlFlow'] } }] }), true, false);
  return result;
}

// Code is masked so tag and comment scans never read into it.
function masked(text: string, code: Outline['code']): string {
  const chars = Array.from({ length: text.length }, (_, i) => text[i]);
  for (const range of code) {
    for (let i = range.start; i < range.end; i++) if (chars[i] !== '\n') chars[i] = '';
  }
  return chars.join('');
}

function lineStart(text: string, offset: number): number {
  return text.lastIndexOf('\n', offset - 1) + 1;
}

// Only quote and list markers precede the offset on its line.
const markerPrefix = /^[ \t]*(?:(?:>|[-+*]|\d{1,9}[.)])[ \t]*)*$/u;

// Remove actual HTML tags, not ordinary comparison expressions or autolinks.
function stripHeadingTags(value: string): string {
  const edits = new Edits();
  for (const node of outline(value).html) {
    for (const tag of providerTags(value, undefined, node.start, node.end)) edits.add(tag.start, tag.end);
  }
  return edits.apply(value);
}

function stripParsedEmphasis(value: string): string {
  const delimiters = new Edits();
  const visit = (node: Nodes) => {
    if (node.type === 'emphasis' || node.type === 'strong') {
      const start = node.position?.start.offset;
      const end = node.position?.end.offset;
      const width = node.type === 'strong' ? 2 : 1;
      if (start !== undefined && end !== undefined) {
        delimiters.add(start, start + width);
        delimiters.add(end - width, end);
      }
    }
    if ('children' in node) for (const child of (node as Parents).children) visit(child);
  };
  visit(parse(value, { extensions: [{ disable: { null: ['htmlFlow'] } }] }));
  return delimiters.apply(value);
}

const trailingHeadingPunctuation = /[\s:.]/u;

function stripTrailingHeadingPunctuation(value: string): string {
  let end = value.length;
  while (end > 0 && trailingHeadingPunctuation.test(value[end - 1])) end--;
  return value.slice(0, end);
}

function headingText(value: string, preserveCode = false, preserveLeadingPunctuation = false): string {
  const text = stripParsedEmphasis(
    stripHeadingTags(
      value
        .trim()
        .replace(/^(?:>[ \t]*)+/u, '')
        .replace(/^#{1,6}\s+/u, ''),
    ),
  ).replace(/`/gu, '');
  const heading = preserveLeadingPunctuation
    ? text.trimStart()
    : text.replace(preserveCode ? /^[^\p{L}\p{N}*_]+/u : /^[^\p{L}\p{N}*_]+/u, '');
  return stripTrailingHeadingPunctuation(heading).replace(/\s+/gu, ' ').toLowerCase();
}

function technicalHeading(value: string): boolean {
  return /^(?:prompt for ai agents?|ai (?:agent )?prompt|suggested (?:change|fix|code)|code suggestion|committable suggestion|proposed (?:fix|refactor)|tools?|diagnostics?|analysis chain|verification (?:output|details)|script (?:output|executed)|supported by static analysis|learn more)$/u.test(
    literalHeadingText(value),
  );
}

// A section label is a heading or a bare provider label. A plain line that
// ends like a sentence ("Learn more.") is prose and keeps what follows it.
function technicalLabel(value: string, heading: boolean): boolean {
  if (!technicalHeading(value)) return false;
  return heading || !/[.!?][*_`]*[ \t]*$/u.test(value);
}

interface ProviderTag {
  name: string;
  start: number;
  end: number;
  closing: boolean;
}

// Advance through input and quoted attributes once. A new opener outside
// quotes abandons the previous candidate without retrying its suffix.
function providerTags(text: string, comment?: (start: number) => number, from = 0, limit = text.length): ProviderTag[] {
  const head = /<(\/?)([a-z][\w-]*)(?=[\s/>])/iuy;
  const tags: ProviderTag[] = [];
  let scan = from;
  while (scan < limit && (scan = text.indexOf('<', scan)) >= 0 && scan < limit) {
    const start = scan++;
    if (comment && text.startsWith('<!--', start)) {
      scan = comment(start);
      continue;
    }
    head.lastIndex = start;
    const match = head.exec(text);
    if (!match) continue;
    let quote = '';
    for (scan = head.lastIndex; scan < limit; scan++) {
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

type Edit = { start: number; end: number; text: string };

class Edits {
  private items: Edit[] = [];
  private readonly coverage: Int32Array | undefined;

  constructor(coverageLength?: number) {
    if (coverageLength !== undefined) this.coverage = new Int32Array(coverageLength + 2);
  }

  add(start: number, end: number, text = '') {
    this.items.push({ start, end, text });
    if (this.coverage && end > start) {
      this.adjustCoverage(start, 1);
      this.adjustCoverage(end, -1);
    }
  }
  // Range boundaries in a Fenwick tree answer the number of active covering
  // edits at an offset. Applying overlaps still follows the edit sort below.
  private adjustCoverage(offset: number, delta: number) {
    const coverage = this.coverage!;
    for (let i = offset + 1; i < coverage.length; i += i & -i) coverage[i] += delta;
  }
  covers(offset: number): boolean {
    const coverage = this.coverage!;
    let total = 0;
    for (let i = offset + 1; i > 0; i -= i & -i) total += coverage[i];
    return total > 0;
  }
  // Earlier, wider edits win; an edit inside one already taken is dropped.
  apply(source: string): string {
    const sorted = [...this.items].sort((a, b) => a.start - b.start || b.end - a.end);
    const parts: string[] = [];
    let from = 0;
    for (const item of sorted) {
      if (item.start < from) continue;
      parts.push(source.slice(from, item.start), item.text);
      from = item.end;
    }
    parts.push(source.slice(from));
    return parts.join('');
  }
}

const htmlCodeReference = /&(?:#[0-9]{1,7}|#x[A-Fa-f0-9]{1,6}|[A-Za-z][A-Za-z0-9]{0,31});/giu;

function decodeReferences(body: string, references: Map<string, string>): string {
  return body.replace(htmlCodeReference, (reference) => {
    const cached = references.get(reference);
    if (cached !== undefined) return cached;
    // Sentinel letters make this one unambiguous Markdown text node. Decode
    // only complete references, never Markdown escapes or the original body.
    const paragraph = parse('x' + reference + 'x').children[0];
    const child = paragraph?.type === 'paragraph' ? paragraph.children[0] : undefined;
    const decoded = child?.type === 'text' ? child.value.slice(1, -1) : reference;
    references.set(reference, decoded);
    return decoded;
  });
}

function htmlCodeValue(body: string, references: Map<string, string>): string {
  return decodeReferences(body, references).replace(/[\r\n]/gu, ' ');
}

// CodeRabbit writes some review-body findings as one HTML list item with a
// <div> per paragraph (FireController #236, 24 Dec 2026). Only that exact shape
// is unwrapped here, to the Markdown its other findings use.
const htmlItem = /^\s*<li><div>/u;
// The lookbehind tries a run of whitespace before a list tag once, from its
// start, rather than again from every position in it.
const htmlItemParts =
  /<pre><code(?: class="language-([\w-]+)")?>([\s\S]*?)<\/code><\/pre>|<a href="([^"<>\s]+)">([^<>]*)<\/a>|(?:(?<!\s)\s+)?<(\/?)(ol|ul|li)>\s*|<\/?div>|<hr>/gu;

// Markdown escapes literal punctuation when preceded by an odd backslash run.
function escapedMarker(text: string, at: number): boolean {
  let escapes = 0;
  while (at > 0 && text[--at] === '\\') escapes++;
  return escapes % 2 === 1;
}

const indentedLine = /^(?: {4}| {0,3}\t)/u;

// A fence longer than any run of backticks inside, one line per entry.
function fencedLines(code: string, language = ''): string[] {
  let fence = '```';
  while (code.includes(fence)) fence += '`';
  return [fence + language, ...code.split('\n'), fence];
}

function unwrapHTMLItem(text: string): string {
  if (!htmlItem.test(text)) return text;
  // An indented code block can have exactly the provider wrapper's spelling.
  // Keep it literal instead of treating its first line as raw HTML.
  const beginning = text.search(/\S/u);
  const sourceOutline = outline(text);
  const codeRanges = sourceOutline.code;
  if (codeRanges.some(({ start, end }) => start <= beginning && beginning < end)) return text;
  const references = new Map<string, string>();
  const lists: {
    ordered: boolean;
    delimiter: string;
    items: number;
    itemStart: number;
    contentStart: number;
    paragraphEnd: number;
    divDepth: number;
  }[] = []; // the open lists, outermost first
  let innerEnd = -1; // where the last emitted list ended
  let closedChild: { ordered: boolean; delimiter: string } | undefined;
  const marker = (list: { ordered: boolean; delimiter: string; items: number }) =>
    list.ordered ? `${list.items}${list.delimiter} ` : `${list.delimiter} `;
  const contentIndent = () => ' '.repeat(lists.reduce((width, list) => width + marker(list).length, 0));
  const bodyStart = text.match(/^\s*<li>/u)![0].length;
  const end = text.trimEnd().length;
  const closing = end - '</li>'.length;
  const bodyEnd =
    text.slice(closing, end) === '</li>' &&
    !escapedMarker(text, closing) &&
    !codeRanges.some(({ start, end }) => start <= closing && closing < end)
      ? closing
      : text.length;
  const body = text.slice(bodyStart, bodyEnd);
  const structural = ['<li>', '</li>', '<ol>', '</ol>', '<ul>', '</ul>', '<div>', '</div>', '<hr>', '<pre><code'];
  const continuesItemAt = (at: number) => at < body.length && !structural.some((prefix) => body.startsWith(prefix, at));
  // Preserve parsed Markdown code before interpreting display tags. Callback
  // offsets are relative to the stripped body, not the original source.
  let nextCode = 0;
  // Map only existing parser-classified line starts onto the emitted text.
  // Raw gaps and unchanged match fragments keep their bytes; the ordinary
  // renderer remains the sole owner of recognition, escapes and literals.
  type LayoutStart = { at: number } & (
    { kind: 'paragraph' | 'heading' | 'fence' | 'code' | 'list' } | { kind: 'indented'; end: number; value: string }
  );
  const starts: LayoutStart[] = [];
  const start = (at: number, kind: 'paragraph' | 'heading' | 'fence' | 'code' | 'list') => {
    if (at >= bodyStart && at < bodyEnd) starts.push({ at: at - bodyStart, kind });
  };
  for (const block of sourceOutline.blocks.values()) {
    if (block.inList || lineStart(text, block.start) !== block.start) continue;
    if (block.level === undefined) {
      start(block.start, 'paragraph');
    } else {
      // The outline already owns the heading's full range, including a
      // Setext underline. Apply the same outer item column to each line.
      start(block.start, 'heading');
      const source = text.slice(block.start, block.end);
      for (let lf = source.indexOf('\n'); lf >= 0 && lf + 1 < source.length; lf = source.indexOf('\n', lf + 1))
        start(block.start + lf + 1, 'heading');
    }
  }

  // An ordinary Markdown list keeps its relative columns. Add the enclosing
  // HTML item's column to the parser's complete list range, once per line.
  // Leave lists containing parsed code alone; that layout has its own rules.
  let listCode = 0;
  for (const list of sourceOutline.lists) {
    while (listCode < codeRanges.length && codeRanges[listCode].end <= list.start) listCode++;
    if (codeRanges[listCode] && codeRanges[listCode].start < list.end) continue;
    for (let at = lineStart(text, list.start); at < list.end;) {
      const lf = text.indexOf('\n', at);
      const next = lf < 0 ? text.length : lf + 1;
      if (text.slice(at, Math.min(lf < 0 ? text.length : lf, list.end)).trim()) start(at, 'list');
      at = next;
    }
  }
  for (const block of codeRanges) {
    // The parser has already classified this complete block. Limit layout to
    // top-level blocks; do not recognize new code or change its data.
    if (!block.block) continue;
    const from = lineStart(text, block.start);
    if (indentedLine.test(text.slice(from, block.end))) {
      if (from >= bodyStart && block.end <= bodyEnd)
        starts.push({ at: from - bodyStart, kind: 'indented', end: block.end - bodyStart, value: block.value });
      continue;
    }
    if (
      lineStart(text, block.start) !== block.start ||
      (text[block.start] !== '`' && text[block.start] !== '~') ||
      escapedMarker(text, block.start)
    )
      continue;
    start(block.start, 'fence');
    const source = text.slice(block.start, block.end);
    for (let lf = source.indexOf('\n'); lf >= 0 && lf + 1 < source.length; lf = source.indexOf('\n', lf + 1))
      start(block.start + lf + 1, 'code');
  }
  starts.sort((a, b) => a.at - b.at);
  const layout = new Edits();
  let nextLayout = 0;
  let renderedDelta = 0;
  let from = 0;
  let lineIndent: number | undefined = 0;
  const trackLine = (value: string) => {
    const lf = value.lastIndexOf('\n');
    if (lf >= 0) lineIndent = 0;
    const tail = value.slice(lf + 1);
    if (lineIndent !== undefined) lineIndent = /^ *$/u.test(tail) ? lineIndent + tail.length : undefined;
  };
  type ItemLayout = { contentStart: number; indent: string };
  const itemLayout = (end: number): ItemLayout | undefined => {
    const open = lists.at(-1);
    return nextLayout < starts.length && starts[nextLayout].at < end && open && open.itemStart >= 0
      ? { contentStart: open.contentStart, indent: contentIndent() }
      : undefined;
  };
  // Indentation means something else after a list marker, so code that depends
  // on it gets a fence in the item's column.
  const layoutIndented = (block: LayoutStart & { kind: 'indented' }, from: number, indent: string, newLine: boolean) =>
    layout.add(
      from + renderedDelta,
      block.end + renderedDelta,
      (newLine ? '\n' : '') +
        fencedLines(block.value)
          .map((line) => line && indent + line)
          .join('\n'),
    );
  const layoutSegment = (begin: number, end: number, item: ItemLayout | undefined) => {
    while (nextLayout < starts.length && starts[nextLayout].at < end) {
      const block = starts[nextLayout++];
      const { at, kind } = block;
      if (!item || at < begin) continue;
      const prose = kind === 'paragraph' || kind === 'heading';
      if (prose && at === item.contentStart) continue;
      // A list item can't begin with two line breaks. Put its first block
      // beside the marker, or code on the line below it.
      const first = at > item.contentStart && item.contentStart >= begin && !body.slice(item.contentStart, at).trim();
      const from = first ? item.contentStart : at;
      if (block.kind === 'indented') layoutIndented(block, from, item.indent, first);
      else if (first) layout.add(from + renderedDelta, at + renderedDelta, prose ? '' : '\n' + item.indent);
      if (first || kind === 'indented') continue;
      // A first-content fence or child list needs its own line, just like
      // the existing HTML pre renderer. Else preserve indentation already emitted for a
      // structural tag instead of adding a second outer content column.
      const firstNestedBlock = (kind === 'fence' || kind === 'list') && at === item.contentStart;
      const existing = at === begin ? lineIndent : 0;
      const padding = firstNestedBlock ? '\n' + item.indent : existing === undefined ? '' : item.indent.slice(existing);
      if (padding) layout.add(at + renderedDelta, at + renderedDelta, padding);
    }
  };
  const rawGap = (end: number) => {
    layoutSegment(from, end, itemLayout(end));
    trackLine(body.slice(from, end));
  };
  type RenderPart = (
    part: string,
    language: string | undefined,
    code: string | undefined,
    href: string | undefined,
    label: string,
    closing: string | undefined,
    tag: string | undefined,
    at: number,
  ) => string;
  const withLayout =
    (render: RenderPart) =>
    (...args: Parameters<RenderPart>) => {
      const [part, , , , , , , at] = args;
      rawGap(at);
      const end = at + part.length;
      const item = itemLayout(end);
      let emitted = render(...args);
      // The whitespace after a list tag can hold the indentation that makes the
      // next lines code, so lay that block out here.
      let next = nextLayout;
      while (next < starts.length && starts[next].at <= at) next++;
      const block = starts[next];
      const swallowed = emitted !== part && block?.kind === 'indented' && block.at < end ? block : undefined;
      if (swallowed) {
        const open = lists.at(-1);
        const inItem = !!open && open.itemStart >= 0;
        emitted = emitted.trimEnd() + (inItem && open.itemStart === end ? '\n' : '\n\n');
        renderedDelta += emitted.length - part.length;
        layoutIndented(swallowed, end, inItem ? contentIndent() : '', false);
        renderedDelta -= emitted.length - part.length;
      }
      // Apply layout to preserved source bytes only. Transformed structural
      // tokens already own their boundaries.
      layoutSegment(at, end, emitted === part ? item : undefined);
      trackLine(emitted);
      renderedDelta += emitted.length - part.length;
      from = end;
      return emitted;
    };
  const emitted = body.replace(
    htmlItemParts,
    withLayout(
      (
        part: string,
        language: string | undefined,
        code: string | undefined,
        href: string | undefined,
        label: string,
        closing: string | undefined,
        tag: string | undefined,
        at: number,
      ) => {
        const markerAt = bodyStart + at + part.search(/\S/u);
        while (nextCode < codeRanges.length && codeRanges[nextCode].end <= markerAt) nextCode++;
        const literalCode = codeRanges[nextCode];
        if (literalCode && literalCode.start <= markerAt && markerAt < literalCode.end) return part;
        if (escapedMarker(text, markerAt)) return part;
        if (href !== undefined)
          return `[${label.replace(/[\\\x60*_[\]]/gu, (character) => '\\' + character)}](<${href}>)`;
        const open = lists.at(-1);
        if (tag === 'li' && open) {
          if (closing) {
            open.itemStart = -1;
            return at === innerEnd ? '' : '\n';
          }
          open.items++;
          open.itemStart = at + part.length;
          open.contentStart = open.itemStart;
          open.paragraphEnd = -1;
          open.divDepth = 0;
          const indent = lists.slice(0, -1).reduce((width, list) => width + marker(list).length, 0);
          return ' '.repeat(indent) + marker(open);
        }
        if (tag === 'ol' || tag === 'ul') {
          if (!closing) {
            const ordered = tag === 'ol';
            // Adjacent Markdown lists with the same delimiter collapse into one.
            // Alternate the ordinary delimiter for immediately adjacent lists of that type.
            const previous = at === innerEnd && closedChild?.ordered === ordered ? closedChild : undefined;
            const delimiter = ordered
              ? previous?.delimiter === '.'
                ? ')'
                : '.'
              : previous?.delimiter === '-'
                ? '+'
                : '-';
            const level = lists.push({
              ordered,
              delimiter,
              items: 0,
              itemStart: -1,
              contentStart: -1,
              paragraphEnd: -1,
              divDepth: 0,
            });
            return level > 1 ? '\n' : '\n\n';
          }
          const closed = lists.pop();
          innerEnd = at + part.length;
          closedChild = closed;
          if (lists.length) {
            // The child list already ended its last item with a line break.
            // Bare continuation text belongs to the parent, not that last
            // child. Add a paragraph boundary at the parent's content column.
            // Existing structural tags emit their own boundaries (or close the
            // item), so retain the sibling-list and wrapped-paragraph behavior.
            const parent = lists.at(-1)!;
            if (parent.itemStart >= 0 && continuesItemAt(innerEnd)) return '\n' + contentIndent();
            return '';
          }
        }
        if (open && open.itemStart >= 0) {
          if (part === '<div>') {
            const depth = open.divDepth++;
            // Leading wrappers contain no item content; keep an initial block beside its marker.
            if (at === open.contentStart) {
              open.contentStart = at + part.length;
              return '';
            }
            if (depth > 0) return '\n\n' + contentIndent();
            return (at === open.paragraphEnd ? '' : '\n\n') + contentIndent();
          }
          if (part === '</div>' && open.divDepth > 0) {
            open.divDepth--;
            const after = at + part.length;
            if (open.divDepth === 0) open.paragraphEnd = after;
            if (open.divDepth > 0 || continuesItemAt(after)) return '\n\n' + contentIndent();
          }
        }
        if (code === undefined) return '\n\n';
        const codeBody = decodeReferences(code, references).replace(/\n$/u, '');
        const inItem = !!open && open.itemStart >= 0;
        const indent = inItem ? contentIndent() : '';
        const lines = fencedLines(codeBody, language);
        const before = open && inItem && at === open.contentStart ? '\n' : '\n\n';
        const after = inItem && continuesItemAt(at + part.length) ? indent : '';
        return before + lines.map((line) => indent + line).join('\n') + '\n\n' + after;
      },
    ),
  );
  rawGap(body.length);
  return layout.apply(emitted);
}

function codeSpan(value: string): string {
  let width = 1;
  for (const run of value.matchAll(/`+/gu)) width = Math.max(width, run[0].length + 1);
  const fence = '`'.repeat(width);
  const pad = value.startsWith('`') || value.endsWith('`') || (/^ .* $/u.test(value) && /[^ ]/u.test(value));
  return pad ? fence + ' ' + value + ' ' + fence : fence + value + fence;
}

function emphasisDelimiter(core: string, before: string, after: string, width: number): string {
  const whitespace = (char: string) => !char || /\s/u.test(char);
  const punctuation = (char: string) => /[\p{P}\p{S}]/u.test(char);
  const first = Array.from(core.slice(0, 2))[0];
  const last = Array.from(core.slice(-2)).at(-1)!;
  const outerLeft = before.trim() ? before : '';
  const outerRight = after.trim() ? after : '';
  const opens = !punctuation(first) || whitespace(outerLeft) || punctuation(outerLeft);
  const closes = !punctuation(last) || whitespace(outerRight) || punctuation(outerRight);
  if (!opens || !closes) return '';
  // Keep underscores for ordinary emphasis, but use asterisks within a word.
  if (width === 1 && !/[\w\p{L}\p{N}]/u.test(outerLeft) && !/[\w\p{L}\p{N}]/u.test(outerRight) && !core.includes('_'))
    return '_';
  if (!core.includes('*') && outerLeft !== '*' && outerRight !== '*') {
    return '*'.repeat(width);
  }
  return '';
}

function tagReplacement(name: string, tag: string): string {
  switch (name) {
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
}

// CommonMark and inline-HTML offsets belong to one exact version of the
// text. Share them across both views, rebuilding only when edits move them.
function findingSource(text: string) {
  return { text, blocks: outline(text, true), inline: outline(text) };
}
type FindingSource = ReturnType<typeof findingSource>;

// Removes closed comments, and unfinished ones inside a quote or list item.
// An unfinished top-level comment runs to EOF and stays literal: it is swapped
// for a token that later passes cannot read into, then restored.
function removeComments({ text, blocks: shape, inline }: FindingSource) {
  if (!text.includes('<!--')) return { text, restore: (value: string) => value };
  // A provider wrapper can make its Markdown one HTML block in the full
  // parser. Also protect code recognized after treating those tags as inline.
  const mask = masked(text, [...shape.code, ...inline.code]);
  const edits = new Edits();
  const literals: string[] = [];
  const used = new Set(Array.from(text.matchAll(/\uE002(\d+):/gu), (match) => match[1]));
  let base = 0;
  while (used.has(String(base))) base++;
  for (const node of shape.html) {
    let end = node.end;
    while (end > node.start && text[end - 1] === '\n') end--;
    const value = mask.slice(node.start, end);
    const raw = text.slice(node.start, end);
    if (value.startsWith('<!--') && !raw.includes('-->')) {
      if (node.root) {
        edits.add(node.start, end, `\uE002${base}:${literals.length}\uE003`);
        literals.push(text.slice(node.start, end));
      } else {
        const start = lineStart(text, node.start);
        const marker = text.slice(start, node.start);
        edits.add(markerOnlyLine(marker) ? start : node.start, end);
      }
      continue;
    }
    providerTags(value, (open) => {
      // The tag lexer skips quoted attributes. Once a real comment opens,
      // its raw closer wins over any apparent Markdown code in the comment.
      const close = raw.indexOf('-->', open + 4);
      if (close < 0) return value.length;
      edits.add(node.start + open, node.start + close + 3);
      return close + 3;
    });
  }
  const token = new RegExp(`\uE002${base}:(\\d+)\uE003`, 'gu');
  return {
    text: edits.apply(text),
    restore: (value: string) => value.replace(token, (match, index: string) => literals[Number(index)] ?? match),
  };
}

// Removes decoration and (for the rationale) technical disclosures and code
// blocks, and unwraps provider HTML. Edits touch only raw HTML and code blocks.
function cleanHTML({ text, inline: shape, blocks: full }: FindingSource, compact: boolean): string {
  const mask = masked(text, shape.code);
  const edits = new Edits(text.length);
  const tags: ProviderTag[] = [];
  // Start only inside parsed HTML leaves. A quote in ordinary Markdown
  // cannot consume tags in a later leaf, and quotes within HTML stay literal.
  for (const node of shape.html) {
    for (const tag of providerTags(mask, undefined, node.start, node.end)) tags.push(tag);
  }

  // Container bounds follow full CommonMark: an HTML block takes no lazy
  // continuation, so a quoted disclosure ends with its own quote. The outline
  // is in source preorder: each container is pushed and popped at most once.
  const blocks = full.containers;
  const active: Container[] = [];
  let nextBlock = 0;
  const scopes = tags.map(({ start }) => {
    while (nextBlock < blocks.length && blocks[nextBlock].start <= start) {
      const block = blocks[nextBlock++];
      while (active.length > 0 && active[active.length - 1].end <= block.start) active.pop();
      active.push(block);
    }
    while (active.length > 0 && active[active.length - 1].end <= start) active.pop();
    return active[active.length - 1];
  });

  // Independent same-name stacks per container preserve nested pairs without
  // scanning the rest of the tag list for every opener.
  const closers = new Map<number, number>();
  const byScope = new Map<Container | undefined, Map<string, number[]>>();
  for (const [index, { name, closing }] of tags.entries()) {
    const scope = scopes[index];
    let stacks = byScope.get(scope);
    if (!stacks) byScope.set(scope, (stacks = new Map()));
    let stack = stacks.get(name);
    if (!stack) stacks.set(name, (stack = []));
    if (!closing) stack.push(index);
    else {
      const opener = stack.pop();
      if (opener !== undefined) closers.set(opener, index);
    }
  }

  let nextLineBreak = text.indexOf('\n');
  for (let i = 0; i < tags.length; i++) {
    const tag = tags[i];
    if (tag.closing || !['script', 'style', 'picture'].includes(tag.name)) continue;
    const close = closers.get(i);
    if (close === undefined) continue;
    if (tag.name === 'picture') {
      // A provider HTML block can absorb Markdown quote markers. Never delete
      // an intervening Markdown line as picture decoration; unwrap these tags
      // individually instead. Advance the line cursor only once per newline.
      while (nextLineBreak !== -1 && nextLineBreak < tag.end) {
        nextLineBreak = text.indexOf('\n', nextLineBreak + 1);
      }
      if (nextLineBreak !== -1 && nextLineBreak < tags[close].start) continue;
    }
    edits.add(tag.start, tags[close].end);
  }

  const visible = (start: number, end: number) => {
    let value = '';
    for (let i = start; i < end; i++) if (!edits.covers(i)) value += mask[i];
    return value;
  };
  const decoratedSummary = /^\s*<strong>\s*(?:Critical|Major|Minor|Trivial)\s*<\/strong>\s*·/iu;
  for (let i = 0; i < tags.length; i++) {
    const tag = tags[i];
    if (tag.closing || tag.name !== 'summary' || edits.covers(tag.start)) continue;
    const close = closers.get(i);
    if (close === undefined) continue;
    // Recognition uses only a short prefix; ordinary summary text is not decoration.
    // Cap raw source before collecting visible text, even when summaries overlap.
    const labelEnd = Math.min(tags[close].start, tag.end + 1024);
    const label = visible(tag.end, labelEnd).replace(/<\/?(?:picture|source|img)\b[^>]*>/giu, '');
    if (decoratedSummary.test(label)) edits.add(tag.start, tags[close].end, '\n\n');
  }

  if (compact) {
    const between = /^[ \t]*(?:\n[ \t]*(?:>[ \t]*)*)*$/u;
    let boundary = tags.length;
    const nextLabelBoundary = new Array<number>(tags.length);
    for (let i = tags.length - 1; i >= 0; i--) {
      nextLabelBoundary[i] = boundary;
      if (tags[i].name === 'details' || tags[i].name === 'summary') boundary = i;
    }
    for (let i = 0; i < tags.length; i++) {
      const tag = tags[i];
      if (tag.closing || tag.name !== 'details' || edits.covers(tag.start)) continue;
      const label = tags[i + 1];
      if (
        !label ||
        label.name !== 'summary' ||
        label.closing ||
        scopes[i] !== scopes[i + 1] ||
        !between.test(mask.slice(tag.end, label.start))
      )
        continue;
      const labelCloseIndex = closers.get(i + 1);
      // Inspect only the immediate label, never re-read a nested disclosure.
      if (labelCloseIndex === undefined || nextLabelBoundary[i + 1] !== labelCloseIndex) continue;
      const labelClose = tags[labelCloseIndex];
      const heading = visible(label.end, labelClose.start).replace(/\n[ \t]*(?:>[ \t]*)+/gu, '\n');
      if (!technicalHeading(heading)) continue;
      // An unfinished disclosure ends with its quote or list item.
      const scope = scopes[i];
      const close = closers.get(i);
      const end = close !== undefined ? tags[close].end : (scope?.end ?? text.length);
      const start = lineStart(text, tag.start);
      const markerOnly = scope !== undefined && markerPrefix.test(text.slice(start, tag.start));
      const prefix = markerOnly ? text.slice(start, tag.start) : '';
      const separator = emptyQuote.test(prefix) ? prefix.trimEnd() + (text[end] === '\n' ? '' : '\n') : '\n\n';
      edits.add(markerOnly ? start : tag.start, end, separator);
    }
    // Code blocks stay in the full text only. Their quote and list markers
    // stay, so the container still holds the lines after the block. An item
    // can't begin with a blank line, so what follows its first block moves up.
    const codeBlocks = new Map(
      shape.code
        .filter(({ block }) => block)
        .map((block) => [block.start + text.slice(block.start).search(/\S/u), block]),
    );
    for (const item of blocks) {
      if (text.slice(lineStart(text, item.start), item.start).includes('>')) continue;
      const lead = text.slice(item.start, item.end).match(/^([-+*]|\d{1,9}[.)])([ \t]*)(\n[ \t]*)?/u);
      let block = lead && codeBlocks.get(item.start + lead[0].length);
      if (!lead || !block) continue;
      let next = block.end;
      while (block) {
        next = block.end + text.slice(block.end).match(/^\s*/u)![0].length;
        block = codeBlocks.get(next);
      }
      if (next < item.end)
        edits.add(item.start + lead[1].length, next, !lead[3] && /^(?: {1,4}|\t)$/u.test(lead[2]) ? lead[2] : ' ');
    }
    for (const block of shape.code) if (block.block) edits.add(block.start, block.end);
  }

  const references = new Map<string, string>();
  const codeRuns = new Map<number, { start: number; end: number; value: string; html: boolean }>();
  for (const range of shape.code) {
    if (!range.block && !edits.covers(range.start)) codeRuns.set(range.start, { ...range, html: false });
  }
  const inlineTags = new Set<number>();
  const emphasisRuns: {
    open: ProviderTag;
    close: ProviderTag;
    body: string;
    width: number;
    scope: Container | undefined;
  }[] = [];
  for (const [index, tag] of tags.entries()) {
    if (
      edits.covers(tag.start) ||
      tag.closing ||
      closers.get(index) !== index + 1 ||
      !tags[index + 1] ||
      edits.covers(tags[index + 1].start) ||
      text.slice(tag.start, tag.end).endsWith('/>')
    )
      continue;
    const close = tags[index + 1];
    const body = text.slice(tag.end, close.start);
    // Keep only recognized, adjacent code pairs; a literal comparison `<` is not a tag.
    if (tag.name === 'code' && !/[\r\n]|<(?![ \t\d]|$)/u.test(body)) {
      codeRuns.set(tag.start, { start: tag.start, end: close.end, value: htmlCodeValue(body, references), html: true });
      inlineTags.add(index);
      inlineTags.add(index + 1);
    } else if (/^(?:strong|b|em|i)$/u.test(tag.name) && !/[<\r\n]/u.test(body)) {
      const width = tag.name === 'strong' || tag.name === 'b' ? 2 : 1;
      emphasisRuns.push({ open: tag, close, body, width, scope: scopes[index] });
      inlineTags.add(index);
      inlineTags.add(index + 1);
    }
  }
  // Touching emphasis pairs of equal width need only one outer delimiter pair.
  // Remove the intervening tags, not their bodies or whitespace.
  for (let i = 0; i < emphasisRuns.length; i++) {
    const first = emphasisRuns[i];
    const group = [first];
    let last = first;
    while (i + 1 < emphasisRuns.length) {
      const next = emphasisRuns[i + 1];
      if (last.close.end !== next.open.start || first.scope !== next.scope || first.width !== next.width) break;
      group.push(next);
      last = next;
      i++;
    }
    const body = group.map((run) => run.body).join('');
    const core = body.trim();
    const before = /^\s/u.test(body)
      ? ' '
      : Array.from(text.slice(Math.max(0, first.open.start - 2), first.open.start)).at(-1) || '';
    const after = /\s$/u.test(body) ? ' ' : Array.from(text.slice(last.close.end, last.close.end + 2))[0] || '';
    const delimiter = core ? emphasisDelimiter(core, before, after, first.width) : '';
    const textRuns = delimiter ? group.filter((run) => run.body.trim()) : [];
    const firstText = textRuns[0];
    const lastText = textRuns.at(-1);
    for (const run of group) {
      const leading = run === firstText ? run.body.slice(0, run.body.length - run.body.trimStart().length) : '';
      const trailing = run === lastText ? run.body.slice(run.body.trimEnd().length) : '';
      edits.add(run.open.start, run.open.end + leading.length, run === firstText ? leading + delimiter : '');
      edits.add(run.close.start - trailing.length, run.close.end, run === lastText ? delimiter + trailing : '');
    }
  }
  // CommonMark cannot place two backtick spans directly next to each other.
  // Join their already-decoded values without inserting a character in the text.
  for (const run of [...codeRuns.values()].sort((a, b) => a.start - b.start)) {
    if (!codeRuns.delete(run.start)) continue;
    let end = run.end;
    let containsHTML = run.html;
    const values = [run.value];
    let next = codeRuns.get(end);
    while (next) {
      codeRuns.delete(end);
      values.push(next.value);
      containsHTML ||= next.html;
      end = next.end;
      next = codeRuns.get(end);
    }
    const value = values.join('');
    if (containsHTML) edits.add(run.start, end, value ? codeSpan(value) : '');
  }
  for (const [index, tag] of tags.entries()) {
    if (inlineTags.has(index) || edits.covers(tag.start)) continue;
    const raw = text.slice(tag.start, tag.end);
    let replacement = tagReplacement(tag.name, raw);
    if (tag.name === 'p' && scopes[index]) {
      const before = text.slice(lineStart(text, tag.start), tag.start);
      const prefix = quotePrefix(before);
      // Keep generated paragraph separators inside the original quote.
      if (prefix.depth > 0) replacement = replacement.replaceAll('\n', '\n' + before.slice(0, prefix.end));
    }
    if (replacement !== raw) edits.add(tag.start, tag.end, replacement);
  }
  return edits.apply(text);
}

function providerMetadata(line: string): boolean {
  const source = line.slice(quotePrefix(line).end).trim();
  for (const separator of [' · ', ' | ']) {
    const fields = source.split(separator);
    if (fields.length !== 3 || !fields.every((field) => /^\*\*.+\*\*$/u.test(field))) continue;
    // The exact metadata envelope can retain space from an elided icon inside
    // its known bold wrappers. This exception is not used for finding titles.
    const [first, second, effort] = fields.map((field) => headingText(field.slice(2, -2)));
    const severity = /^(?:critical|major|minor|trivial)$/u;
    const category =
      /^(?:functional correctness|stability & availability|maintainability & code quality|security & privacy|performance(?: & scalability)?|testing(?: & quality assurance)?|documentation|developer experience)$/u;
    return (
      /^(?:quick win|moderate effort|heavy lift)$/u.test(effort) &&
      ((severity.test(first) && category.test(second)) || (category.test(first) && severity.test(second)))
    );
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

function quotePrefix(line: string): { depth: number; end: number } {
  const prefix = line.match(/^[ \t]*((?:>[ \t]*)*)/u)!;
  return { depth: prefix[1].split('>').length - 1, end: prefix[0].length };
}

function quoteDepth(line: string): number {
  return quotePrefix(line).depth;
}

function tableFields(line: string): { quoteDepth: number; fields: string[] } {
  const prefix = quotePrefix(line);
  const source = line.slice(prefix.end).trim();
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
  return { quoteDepth: prefix.depth, fields };
}

function markdownTableHeader(line: string, delimiter: string | undefined): boolean {
  if (!delimiter || !line.includes('|')) return false;
  const header = tableFields(line);
  const rule = tableFields(delimiter);
  return (
    header.quoteDepth === rule.quoteDepth &&
    header.fields.length >= 2 &&
    rule.fields.length === header.fields.length &&
    rule.fields.every((cell) => /^:?-+:?$/u.test(cell))
  );
}

// Heading text with inline code kept literally, so `<input>` and `<label>` differ.
function literalHeadingText(value: string, preserveLeadingPunctuation = false): string {
  const spans = outline(value).code.filter((range) => !range.block);
  const used = new Set(Array.from(value.matchAll(/(\d+)/gu), (match) => match[1]));
  let base = 0;
  while (spans.some((_, i) => used.has(String(base + i)))) base += spans.length;
  const literals: string[] = [];
  let protectedText = '';
  let from = 0;
  for (const span of spans) {
    protectedText += value.slice(from, span.start) + `${base + literals.length}`;
    literals.push(value.slice(span.start, span.end));
    from = span.end;
  }
  protectedText += value.slice(from);
  return headingText(protectedText, true, preserveLeadingPunctuation).replace(/(\d+)/gu, (token, index: string) => {
    const literal = literals[Number(index) - base];
    return literal ?? token;
  });
}

const emptyQuote = /^[ \t]*(?:>[ \t]*)+$/u;
const thematicBreak = /^[ \t]*(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$/u;

// Only quote and list markers, at least one of them a list marker: an emptied item.
function markerOnlyLine(line: string): boolean {
  return (
    /^[ \t]*(?:(?:>|[-+*]|\d{1,9}[.)])(?:[ \t]+|$)|>)+$/u.test(line) &&
    /(?:^|[ \t>])(?:[-+*]|\d{1,9}[.)])(?:[ \t]|$)/u.test(line) &&
    !thematicBreak.test(line.replace(/^[ \t]*(?:>[ \t]?)*/u, ''))
  );
}

// Line cleanup after HTML: provider metadata, a repeated title, empty markers
// and, for the rationale, technical sections. Structure comes from the parser:
// a line inside code is never touched, and a technical section ends with its
// quote or list item or at a heading of the same or a higher level.
function cleanedLines(source: FindingSource, title: string, compact: boolean): string {
  const text = cleanHTML(source, compact);
  const shape = text === source.text ? source.inline : outline(text);
  const lines = text.split('\n');
  // Parser ranges arrive in source order. Advance only once per range,
  // including across lines skipped with a title block.
  let nextCode = 0;
  let blockCodeThrough = 0;
  let inlineCodeThrough = 0;
  let nextContainer = 0;
  const activeContainers: Container[] = [];
  const discardEnded = (line: number) => {
    while (activeContainers.length && activeContainers[activeContainers.length - 1].endLine < line) {
      activeContainers.pop();
    }
  };
  const containerOf = (line: number) => {
    while (nextContainer < shape.containers.length && shape.containers[nextContainer].startLine <= line) {
      const item = shape.containers[nextContainer++];
      discardEnded(item.startLine);
      // Preorder puts the innermost/later container last, even on a shared line.
      activeContainers.push(item);
    }
    discardEnded(line);
    return activeContainers[activeContainers.length - 1];
  };
  let first = true;
  let skipThrough = 0;
  let technical: { level: number; container: Container | undefined } | undefined;
  const result: { line: string; code: boolean }[] = [];
  const holds = (container: Container, line: number) => container.startLine <= line && line <= container.endLine;
  const blockText = (block: NonNullable<ReturnType<typeof shape.blocks.get>>, line: number) => {
    // A multiline CommonMark heading is Setext: exclude its underline.
    const setext = block.level !== undefined && block.endLine > line;
    const label = text
      .slice(block.start, setext ? lineStart(text, block.end) : block.end)
      .replace(/^[ \t]*(?:>[ \t]*)+/gmu, '')
      .trimEnd();
    // Only real ATX heading labels have optional whitespace-delimited closing hashes.
    return block.level !== undefined && !setext && /^[ \t]*#{1,6}(?:[ \t]|$)/u.test(label)
      ? label.replace(/[ \t]+#+$/u, '')
      : label;
  };
  for (const [index, line] of lines.entries()) {
    const number = index + 1;
    if (number <= skipThrough) continue;
    while (nextCode < shape.code.length && shape.code[nextCode].startLine <= number) {
      const range = shape.code[nextCode++];
      if (range.block) blockCodeThrough = Math.max(blockCodeThrough, range.endLine);
      else inlineCodeThrough = Math.max(inlineCodeThrough, range.endLine);
    }
    const code = number <= blockCodeThrough;
    const block = code ? undefined : shape.blocks.get(number);
    if (compact) {
      const container = containerOf(number);
      const level = block?.level;
      if (technical?.container && !holds(technical.container, number)) technical = undefined;
      if (technical) {
        if (container !== technical.container || level === undefined || level > technical.level) continue;
        technical = undefined;
      }
      if (block && technicalLabel(blockText(block, number), level !== undefined)) {
        technical = { container, level: level ?? 7 };
        continue;
      }
    }
    if (code) {
      if (line.trim()) first = false;
      result.push({ line, code: true });
      continue;
    }
    const metadata = number > inlineCodeThrough && line.trim() !== '' && providerMetadata(line);
    const table = (first || metadata) && markdownTableHeader(line, lines[index + 1]);
    if (metadata && !table) continue;
    if (number > inlineCodeThrough && markerOnlyLine(line) && !shape.liveMarkers.has(number)) {
      result.push({ line: '', code: false });
      continue;
    }
    if (emptyQuote.test(line)) {
      result.push({ line, code: false });
      continue;
    }
    if (first && line.trim()) {
      first = false;
      if (block && !block.inList && !table) {
        const isHeading = block.level !== undefined;
        const heading = isHeading ? blockText(block, number) : line;
        // Provider section labels can ignore decorative prefixes; distinct titles cannot.
        if (
          (isHeading || block.endLine === number) &&
          literalHeadingText(heading, true) === literalHeadingText(title, true)
        ) {
          skipThrough = isHeading ? block.endLine : number;
          continue;
        }
      }
    }
    result.push({ line, code: false });
  }
  // Keep an empty quote line only where it separates two lines at its depth or deeper.
  let next = '';
  const separators = new Set<number>();
  for (let i = result.length - 1; i >= 0; i--) {
    const item = result[i];
    if (!item.code && emptyQuote.test(item.line)) {
      if (quoteDepth(item.line) <= quoteDepth(next)) separators.add(i);
    } else if (item.code || item.line.trim()) next = item.line;
  }
  let previous = '';
  const kept: { line: string; code: boolean }[] = [];
  for (const [i, item] of result.entries()) {
    if (!item.code && emptyQuote.test(item.line)) {
      if (!separators.has(i) || quoteDepth(item.line) > quoteDepth(previous)) continue;
    } else if (item.code || item.line.trim()) previous = item.line;
    const blank = !item.code && !item.line.trim();
    if (blank && (!kept.length || kept[kept.length - 1].line === '')) continue;
    kept.push(blank ? { line: '', code: false } : item);
  }
  while (kept.length && !kept[kept.length - 1].code && !kept[kept.length - 1].line.trim()) kept.pop();
  if (kept.length && !kept[0].code) kept[0] = { ...kept[0], line: kept[0].line.trimStart() };
  const last = kept.length - 1;
  if (last >= 0 && !kept[last].code) kept[last] = { ...kept[last], line: kept[last].line.trimEnd() };
  return kept.map((item) => item.line).join('\n');
}

export interface ReviewProviderText {
  rationale: string;
  full: string;
  literal?: true;
}

// A display budget in UTF-16 code units, not bytes, and not a retained-evidence
// limit. Keep this independent of the provider's ingestion limits so
// formatting work per finding stays bounded.
const providerDisplayLimit = 32 * 1024;

function displayExcerpt(value: string): string {
  let end = providerDisplayLimit;
  const tail = value.charCodeAt(end - 1);
  if (tail >= 0xd800 && tail <= 0xdbff) end--;
  return value.slice(0, end);
}

// Parsing cost grows with container depth; no provider nests this deep.
const maxContainerDepth = 32;

// Defensive contract (checked against mdast-util-from-markdown 2.1.0, micromark
// 4.0.3, micromark-core-commonmark 2.0.4). This is a defensive estimate of the
// number of block containers open on one line, meant to err high. It is not a
// CommonMark reader, makes no claim of parity and is not a proof; it relies on
// these readings of the pinned parser:
// - On a line that opens a container, the open containers are those the line
//   matches plus those it opens; any it does not match close first. A lazy or
//   blank line opens nothing and keeps at most what an earlier line opened.
//   So the deepest point is reached on a line whose open containers are all
//   matched or opened by its own prefix, and the bound only covers that.
// - A quote is matched only by its own `>` on the line (up to three columns of
//   indentation, then `>`, then at most one column of padding). Every `>` in
//   the prefix counts one level, matched or new.
// - A list item is matched only by indentation up to its content column. That
//   column is at least two past the marker's start (marker and one column of
//   padding; `1.` needs three). So every two columns of indentation count one
//   inherited level, rounding down; ordered lists are overcounted.
// - A new list item needs a marker (`-`, `+`, `*`, or 1-9 digits and `.` or
//   `)`) followed by a space, tab or line end; every one counts one level.
// - Columns follow CommonMark tab stops of four from the start of the line,
//   including tabs only partly used as padding. Up to one column after `>` and
//   up to four after a list marker belong to that marker and are not counted
//   again as inherited indentation. Five or more columns after a list marker
//   start indented code, where nothing more can open, yet they still count.
// - Only spaces and tabs are indentation to the parser. Any other character
//   ends the prefix. A thematic break, setext underline or code line that looks
//   like markers is counted as markers.
// Where a reading is uncertain (lazy text, code, a heading, a break), the line
// is counted as if it opened every container it could. Erring high shows the
// bounded text as it is. The earlier per-line marker count is kept alongside,
// so nothing it refused is admitted.
function containerDepthBound(line: string): number {
  let depth = 0;
  let column = 0;
  let offset = 0;
  // Indentation columns that are part of the previous marker, not inherited.
  let allowance = 0;
  for (;;) {
    let indentation = 0;
    while (line[offset] === ' ' || line[offset] === '\t') {
      const width = line[offset] === '\t' ? 4 - (column % 4) : 1;
      column += width;
      indentation += width;
      offset++;
    }
    depth += Math.floor(Math.max(0, indentation - allowance) / 2);
    const marker = line[offset];
    if (marker === '>') {
      offset++;
      column++;
      depth++;
      allowance = 1;
      continue;
    }
    let end = offset;
    if (marker === '-' || marker === '+' || marker === '*') {
      end++;
    } else {
      while (end < line.length && line[end] >= '0' && line[end] <= '9') end++;
      if (end === offset || end - offset > 9 || (line[end] !== '.' && line[end] !== ')')) return depth;
      end++;
    }
    if (end < line.length && line[end] !== ' ' && line[end] !== '\t') return depth;
    column += end - offset;
    offset = end;
    depth++;
    allowance = 4;
  }
}

function hasDeepMarkerRun(text: string): boolean {
  const whitespace = (character: string) => character === ' ' || character === '\t';
  const lineBreak = (character: string) =>
    character === '\n' || character === '\r' || character === '\u2028' || character === '\u2029';
  let offset = 0;
  while (offset < text.length) {
    while (whitespace(text[offset])) offset++;
    let depth = 0;
    while (offset < text.length) {
      const marker = text[offset];
      if (marker === '>' || marker === '-' || marker === '+' || marker === '*') {
        offset++;
      } else {
        const start = offset;
        while (offset < text.length && text[offset] >= '0' && text[offset] <= '9') offset++;
        const digits = offset - start;
        if (digits === 0 || digits > 9 || (text[offset] !== '.' && text[offset] !== ')')) break;
        offset++;
      }
      if (marker !== '>' && !whitespace(text[offset])) break;
      if (++depth > maxContainerDepth) return true;
      while (whitespace(text[offset])) offset++;
    }
    while (offset < text.length && !lineBreak(text[offset])) offset++;
    offset++;
  }
  return false;
}

function hasDeepContainers(text: string): boolean {
  if (hasDeepMarkerRun(text)) return true;
  // Split on every break the parser or the display might treat as one; an
  // extra split only adds lines to check.
  for (const line of text.split(/\r\n?|[\n\u2028\u2029]/u)) {
    if (containerDepthBound(line) > maxContainerDepth) return true;
  }
  return false;
}

// Count potentially expensive inline delimiter characters without parsing
// them, including escaped and literal occurrences. Keep separate budgets for
// emphasis and code/strike so ordinary HTML-to-emphasis cleanup and separate
// fenced examples don't compete for the same allowance. These are conservative
// display limits, not Markdown recognition or a wall-clock guarantee.
const maxEmphasisDelimiters = 768;
const maxCodeAndStrikeDelimiters = 1024;

export function reviewMarkdownNeedsLiteral(value: string): boolean {
  if (value.length > providerDisplayLimit) return true;
  let emphasis = 0;
  let codeAndStrike = 0;
  for (let offset = 0; offset < value.length; offset++) {
    switch (value[offset]) {
      case '*':
      case '_':
        if (++emphasis > maxEmphasisDelimiters) return true;
        break;
      case '`':
      case '~':
        if (++codeAndStrike > maxCodeAndStrikeDelimiters) return true;
        break;
    }
  }
  return hasDeepContainers(value);
}

class ReviewMarkdownBudgetExceeded extends Error {}

type ParseOptions = Parameters<typeof fromMarkdown>[1];

// The only parser entry. Cleanup transforms its input (line endings, removed
// comments, unwrapped HTML), so every string is bounded here, not only the
// original text.
function parse(value: string, options?: ParseOptions) {
  if (reviewMarkdownNeedsLiteral(value)) throw new ReviewMarkdownBudgetExceeded();
  return fromMarkdown(value, options);
}

export function reviewProviderText(detail: string, title: string): ReviewProviderText {
  if (!detail) return { full: '', rationale: '' };
  const truncated = detail.length > providerDisplayLimit;
  const plain = truncated ? displayExcerpt(detail) : detail;
  // Outside the display's parser budget: show the bounded text as it is.
  const raw: ReviewProviderText = {
    literal: true,
    rationale: plain,
    full: truncated ? plain + '\n\n[Display text truncated.]' : plain,
  };
  try {
    const original = findingSource(plain.replace(/\r\n?/gu, '\n'));
    const { text: uncommented, restore } = removeComments(original);
    const text = unwrapHTMLItem(uncommented);
    const source = text === original.text ? original : findingSource(text);
    const boundedTitle = title.slice(0, providerDisplayLimit);
    const full = restore(cleanedLines(source, boundedTitle, false));
    return {
      rationale: restore(cleanedLines(source, boundedTitle, true)),
      full: truncated ? full + '\n\n[Display text truncated.]' : full,
    };
  } catch (error) {
    if (error instanceof ReviewMarkdownBudgetExceeded) return raw;
    throw error;
  }
}

export function reviewTextExcerpt(text: string, limit: number): { text: string; truncated: boolean } {
  const characters = Array.from(text.trim());
  if (characters.length <= limit) return { text: text.trim(), truncated: false };
  let excerpt = characters.slice(0, limit).join('');
  const boundary = Math.max(excerpt.lastIndexOf('\n'), excerpt.lastIndexOf(' '));
  if (boundary >= excerpt.length * 0.6) excerpt = excerpt.slice(0, boundary);
  return { text: excerpt.trimEnd() + '…', truncated: true };
}
