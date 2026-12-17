// Presentation only: retained finding text is never rewritten. Code is protected
// before recognizing provider HTML, including code inside quoted wrappers.
interface ProtectedCode {
  source: string;
  block: boolean;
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
  const quoteMarker = /^ {0,3}>/u;
  const quoteLine = (line: string, limit = Infinity) => {
    let depth = 0, column = 0;
    while (depth < limit) {
      const marker = line.match(quoteMarker);
      if (!marker) break;
      column += marker[0].length;
      line = line.slice(marker[0].length);
      if (line[0] === ' ' || line[0] === '\t') {
        // A quote consumes one optional column. If it ends part-way
        // through a tab, carry the remaining columns into the block.
        const remaining = line[0] === '\t' ? 3 - (column % 4) : 0;
        line = ' '.repeat(remaining) + line.slice(1);
        column++;
      }
      depth++;
    }
    return { depth, body: line };
  };
  const indented = (line: string, columns: number) => {
    let width = 0, offset = 0;
    while (width < columns && (line[offset] === ' ' || line[offset] === '\t')) {
      width += line[offset++] === '\t' ? 4 - (width % 4) : 1;
    }
    return width >= columns ? ' '.repeat(width - columns) + line.slice(offset) : undefined;
  };
  const listMarker = /^( {0,3}(?:[-+*]|\d{1,9}[.)]))([ \t]+)(?=\S)/u;
  const codeIndent = /^(?: {4}| {0,3}\t)/u;
  const lists: number[] = [];
  const heading = /^ {0,3}#{1,6}(?:[ \t]|$)/u;
  const inlineBoundaries = new Set<number>();
  const commentLines = new Set<number>();
  let inComment = false;
  let boundary = true, previousDepth = 0;
  for (let i = 0; i < lines.length; i++) {
    const quoted = quoteLine(lines[i], lists.length ? previousDepth : Infinity);
    let { depth, body } = quoted;
    if (depth !== previousDepth) lists.length = 0;
    if (body.trim()) {
      while (lists.length && indented(body, lists[lists.length - 1]) === undefined) lists.pop();
    }
    let listIndent = lists[lists.length - 1] ?? 0;
    if (listIndent) body = indented(body, listIndent) ?? body;
    else if (lists.length === 0) {
      const extra = quoteLine(body);
      depth += extra.depth;
      body = extra.body;
    }
    let item: RegExpMatchArray | null;
    let firstLineListCode = false;
    while ((item = body.match(listMarker))) {
      let padding = 0;
      for (const char of item[2]) {
        padding += char === '\t' ? 4 - ((listIndent + item[1].length + padding) % 4) : 1;
      }
      if (padding > 4) {
        // A list marker followed by more than four columns uses one column
        // for the list continuation and at least four for indented code.
        listIndent += item[1].length + 1;
        lists.push(listIndent);
        body = ' '.repeat(padding - 1) + body.slice(item[0].length);
        firstLineListCode = true;
        break;
      }
      listIndent += item[1].length + padding;
      lists.push(listIndent);
      body = body.slice(item[0].length);
    }
    // A block comment owns its source until the terminator; fence markers
    // inside it are decoration. A real code block is processed separately
    // from its opener and never enters this branch for its contents.
    const commentOpening = /^( {0,3})<!--/u.exec(body);
    if (inComment || commentOpening) {
      const content: string = inComment ? body : body.slice(commentOpening?.[0].length);
      inComment = !content.includes('-->');
      commentLines.add(blocks.length);
      inlineBoundaries.add(blocks.length);
      blocks.push(lines[i]);
      boundary = true;
      previousDepth = depth;
      continue;
    }
    const opening = body.match(/^ {0,3}(`{3,}|~{3,})/u);
    // CommonMark forbids backticks in a backtick fence's info string.
    // Leave such a line for inline-code protection instead of consuming
    // the remaining paragraphs as part of an unfinished fence.
    if (!opening || (opening[1][0] === '`' && body.slice(opening[0].length).includes('`'))) {
      const nestedCode = listIndent && indented(quoted.body, listIndent + 4) !== undefined;
      const codeAtBoundary =
        (boundary || depth !== previousDepth) && body.trim() && (listIndent ? nestedCode : codeIndent.test(body));
      if (firstLineListCode || codeAtBoundary) {
        // Indented code starts at a block boundary, not in a running paragraph.
        // Keep intervening blanks only when the same block resumes.
        let end = i;
        for (let j = i + 1; j < lines.length; j++) {
          const next = quoteLine(lines[j], listIndent ? depth : Infinity);
          const isCode = listIndent ? indented(next.body, listIndent + 4) !== undefined : codeIndent.test(next.body);
          if (next.depth !== depth || (next.body.trim() && !isCode)) break;
          if (next.body.trim()) end = j;
        }
        blocks.push(protect(lines.slice(i, end + 1).join('\n'), true));
        i = end;
        boundary = true;
      } else {
        if (heading.test(body)) inlineBoundaries.add(blocks.length);
        blocks.push(lines[i]);
        boundary = body.trim() === '' || heading.test(body);
      }
      previousDepth = depth;
      continue;
    }
    boundary = true;
    previousDepth = depth;
    const fence = opening[1];
    const closing = new RegExp(`^ {0,3}${fence[0]}{${fence.length},}[ \\t]*$`, 'u');
    let end = i + 1;
    for (; end < lines.length; end++) {
      const next = quoteLine(lines[end], depth);
      if (next.depth < depth) break;
      const continuation = indented(next.body, listIndent);
      if (continuation === undefined && next.body.trim()) break;
      if (continuation !== undefined && closing.test(continuation)) {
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
  // An ATX heading is its own inline block even without adjacent blank
  // lines. Use the container-aware scan above, not independent raw lines.
  const chunks: string[] = [];
  let from = 0;
  for (const i of inlineBoundaries) {
    if (i > from) chunks.push(protectInlineBlocks(blocks.slice(from, i).join('\n')));
    chunks.push(commentLines.has(i) ? blocks[i] : protectInline(blocks[i]));
    from = i + 1;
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
    withoutCodeBlocks(value: string) {
      return value.replace(tokenPattern(), (token, index: string) => (code[Number(index)]?.block ? '\n' : token));
    },
    restore(value: string, includeBlocks = true) {
      return value.replace(tokenPattern(), (token, index: string) => {
        const entry = code[Number(index)];
        return entry && (includeBlocks || !entry.block) ? entry.source : token;
      });
    },
  };
}

// Match the same angle-delimited spans as /<[^>]*>/gu, but do not
// retry the search for a closing bracket after reaching the end.
function stripAngleSpans(value: string): string {
  const parts: string[] = [];
  let start = 0, scan = 0;
  while (scan < value.length) {
    const open = value.indexOf('<', scan);
    if (open < 0) break;
    let slash = open;
    while (slash > 0 && value[slash - 1] === '\\') slash--;
    if ((open - slash) % 2) {
      scan = open + 1;
      continue;
    }
    const close = value.indexOf('>', open + 1);
    if (close < 0) break;
    parts.push(value.slice(start, open));
    start = scan = close + 1;
  }
  parts.push(value.slice(start));
  return parts.join('');
}

const trailingHeadingPunctuation = /[\s:.]/u;

function stripTrailingHeadingPunctuation(value: string): string {
  let end = value.length;
  while (end > 0 && trailingHeadingPunctuation.test(value[end - 1])) end--;
  return value.slice(0, end);
}

function headingText(value: string): string {
  return stripTrailingHeadingPunctuation(stripAngleSpans(value
    .trim()
    .replace(/^(?:>[ \t]*)+/u, '')
    .replace(/^#{1,6}\s+/u, ''))
    .replace(/[*_`]/gu, '')
    .replace(/^[^\p{L}\p{N}]+/u, '')
  )
    .replace(/\s+/gu, ' ')
    .toLowerCase();
}

function technicalHeading(value: string): boolean {
  return /^(?:prompt for ai agents?|ai (?:agent )?prompt|suggested (?:change|fix|code)|code suggestion|committable suggestion|proposed (?:fix|refactor)|tools?|diagnostics?|analysis chain|verification (?:output|details)|script (?:output|executed)|supported by static analysis|learn more)$/u.test(
    headingText(value),
  );
}

function omitTechnicalDetails(text: string): string {
  const tags = /<\/?details\b[^>]*>/giu;
  const stack: { start: number; body: number }[] = [];
  const omitted: { start: number; end: number }[] = [];
  let tag: RegExpExecArray | null;
  const close = (item: { start: number; body: number }, end: number) => {
    // Markdown quote markers belong to the wrapper, not the disclosure label.
    // Only consume them at the start of a line; keep ordinary text untouched.
    const summary = text
      .slice(item.body, end)
      .match(/^[ \t]*(?:\n[ \t]*(?:>[ \t]*)*)*<summary\b[^>]*>([\s\S]*?)<\/summary\s*>/iu);
    if (summary && technicalHeading(summary[1].replace(/\n[ \t]*(?:>[ \t]*)+/gu, '\n'))) {
      omitted.push({ start: item.start, end });
    }
  };
  while ((tag = tags.exec(text))) {
    if (/^<\//u.test(tag[0])) {
      const item = stack.pop();
      if (item) close(item, tags.lastIndex);
    } else stack.push({ start: tag.index, body: tags.lastIndex });
  }
  for (const item of stack) close(item, text.length);
  omitted.sort((a, b) => a.start - b.start || b.end - a.end);
  let result = '',
    from = 0;
  for (const range of omitted) {
    if (range.start < from) continue;
    result += text.slice(from, range.start) + '\n\n';
    from = range.end;
  }
  return result + text.slice(from);
}

function unwrapProviderHTML(text: string): string {
  text = text.replace(/<!--[\s\S]*?(?:-->|$)/gu, '').replace(/<(script|style)\b[^>]*>[\s\S]*?<\/\1\s*>/giu, '');
  text = text
    .replace(/<picture\b[^>]*>[\s\S]*?<\/picture\s*>/giu, '')
    .replace(/<summary\b[^>]*>([\s\S]*?)<\/summary\s*>/giu, (tag, body: string) =>
      /^\s*<strong>\s*(?:Critical|Major|Minor|Trivial)\s*<\/strong>\s*·/iu.test(body) ? '\n\n' : tag,
    );
  // Attributes are consumed as quoted units, so a '>' inside an image attribute
  // cannot leave a provider URL behind. Unknown markup stays inert Markdown.
  return text.replace(/<\/?([a-z][\w-]*)(?=[\s/>])(?:"[^"]*"|'[^']*'|[^'"<>])*>/giu, (tag, name: string) => {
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
  });
}

function providerMetadata(line: string): boolean {
  const source = line.trim().replace(/^(?:>[ \t]*)+/u, '');
  const fields = source.split(/ (?:·|\|) /u);
  if (
    fields.length === 3 &&
    fields.every((field) => /^\*\*.+\*\*$/u.test(field)) &&
    fields.some((field) => /^(?:critical|major|minor|trivial)$/u.test(headingText(field)))
  )
    return true;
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

function cleanedLines(text: string, title: string, compact: boolean, restore: (value: string) => string): string {
  let first = true,
    technicalLevel: number | undefined;
  const result: string[] = [];
  for (const line of unwrapProviderHTML(text).split('\n')) {
    if (providerMetadata(line)) continue;
    if (/^\s*(?:>\s*)+$/u.test(line)) continue;
    if (first && line.trim()) {
      first = false;
      if (headingText(restore(line)) === headingText(title)) continue;
    }
    const level = line.match(/^\s*(?:>\s*)*(#{1,6})\s/u)?.[1].length;
    if (technicalLevel !== undefined) {
      if (level === undefined || level > technicalLevel) continue;
      technicalLevel = undefined;
    }
    if (compact && technicalHeading(line)) {
      technicalLevel = level ?? 7;
      continue;
    }
    result.push(line);
  }
  return result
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
  const full = protectedCode.restore(cleanedLines(protectedCode.text, boundedTitle, false, restoreInline));
  return {
    rationale: protectedCode.restore(
      cleanedLines(
        protectedCode.withoutCodeBlocks(omitTechnicalDetails(protectedCode.text)),
        boundedTitle,
        true,
        restoreInline,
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
