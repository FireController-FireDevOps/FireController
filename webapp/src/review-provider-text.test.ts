import type { Nodes } from 'mdast';
import { fromMarkdown } from 'mdast-util-from-markdown';
import { describe, expect, it } from 'vitest';
import { reviewMarkdownNeedsLiteral, reviewProviderText, reviewTextExcerpt } from './review-provider-text';

it('counts a fixed budget of potential inline delimiters before parsing', () => {
  const ordinary = '# Heading\n\n- A **bold** item, _emphasis_, `code`, and ~~a correction~~.';
  const output = reviewProviderText(ordinary, 'Unrelated title');
  expect(output.literal).toBeUndefined();
  expect(output.full).toContain('**bold**');
  const prose = 'a useful comment. '.repeat(300);
  expect(reviewMarkdownNeedsLiteral(prose)).toBe(false);
  const names = Array.from({ length: 768 }, (_, index) => `value_${index}`).join(' ');
  expect(reviewMarkdownNeedsLiteral(names)).toBe(false);
  expect(reviewMarkdownNeedsLiteral(names + ' another_name')).toBe(true);
  const detail = names + ' another_name <!-- source note -->';
  expect(reviewProviderText(detail, '')).toEqual({ full: detail, rationale: detail, literal: true });
});

describe('provider finding presentation', () => {
  it.each(['style', 'script'])('does not remove prose across a %s decoration container boundary', (tag) => {
    const cross = reviewProviderText(`> <${tag}>\n\nKeep this rationale.\n\n</${tag}>`, '');
    const own = reviewProviderText(`> <${tag}>Decoration only.</${tag}>\n\nKeep this rationale.`, '');
    for (const output of [cross.full, cross.rationale, own.full, own.rationale]) {
      expect(output).toContain('Keep this rationale.');
      expect(output).not.toContain('Decoration only.');
    }
  });

  it('normalizes closing hashes only for the parsed ATX technical heading label', () => {
    const value = reviewProviderText(
      'Keep this rationale.\n\n## Diagnostics ##\nTechnical detail.\n\n## C#\nKeep the C# text.',
      '',
    );
    expect(value.rationale).not.toContain('Technical detail.');
    expect(value.full).toContain('## Diagnostics ##');
    expect(value.rationale).toContain('## C#');
    expect(value.rationale).toContain('Keep the C# text.');
    for (const heading of ['Diagnostics ##', 'Diagnostics ##\n--------------', '## Diagnostics `##`']) {
      expect(reviewProviderText(heading + '\n\nKeep this detail.', '').rationale).toContain('Keep this detail.');
    }
  });

  it('preserves provider metadata shaped lines inside multiline inline code only', () => {
    const header = '**Minor** | **Functional Correctness** | **Quick win**';
    const prose = ['Keep the literal `first', header, 'last` here.', '', header].join('\n');
    const value = reviewProviderText(prose, '');
    for (const output of [value.full, value.rationale]) {
      expect(output).toContain(['`first', header, 'last`'].join('\n'));
      expect(output.split(header)).toHaveLength(2);
    }
  });

  it('preserves quoted comment spells in HTML attributes and removes adjacent comments', () => {
    const attr = '<custom-element data-note="<!-- literal attribute -->">';
    const value = reviewProviderText('Keep ' + attr + '<!-- actual note -->value</custom-element>.', '');
    for (const output of [value.full, value.rationale]) {
      expect(output).toContain(attr);
      expect(output).not.toContain('actual note');
      expect(output).toContain('value</custom-element>');
    }
  });

  it('limits picture decoration pairing to its Markdown container', () => {
    const value = reviewProviderText('> <picture>\n\nKeep this rationale.\n\n</picture>', '');
    for (const output of [value.full, value.rationale]) expect(output).toContain('Keep this rationale.');
    const inline = reviewProviderText('> <picture>Decorative figure</picture>\n\nKeep this rationale.', '');
    for (const output of [inline.full, inline.rationale]) {
      expect(output).not.toContain('Decorative figure');
      expect(output).toContain('Keep this rationale.');
    }
  });

  it('preserves rationale between picture tags beside a provider disclosure', () => {
    const source = '<details><summary>Notes</summary>\n> <picture>\n\nRetain this rationale.\n\n</picture>\n</details>';
    const value = reviewProviderText(source, '');
    for (const output of [value.full, value.rationale]) {
      expect(output).toContain('Retain this rationale.');
      expect(output).not.toMatch(/<\/?picture\b/u);
    }
  });

  it('keeps a marker-only line inside multiline inline code', () => {
    const source = 'Use `first\n2)\nlast` here.';
    const value = reviewProviderText(source, '');
    for (const output of [value.full, value.rationale]) expect(output).toBe(source);
  });

  it('retains ordinary summary labels and their rationale', () => {
    const source = '<details>\n<summary>Implementation notes</summary>\n\nExplain the chosen behavior.\n\n</details>';
    const value = reviewProviderText(source, '');
    for (const output of [value.full, value.rationale]) {
      expect(output).toContain('Implementation notes');
      expect(output).toContain('Explain the chosen behavior.');
    }
  });

  it('unwraps provider media and structural HTML while keeping useful issue Markdown', () => {
    const source = `<picture><source srcset="https://example.invalid/badge>2.png"><img src="https://example.invalid/badge.png"></picture>
_⚠️ Potential issue_ | _🟡 Minor_

<blockquote><dl><dt>**Preserve the original bytes**</dt><dd>
The decoder loses **duplicate keys**. Keep \`json.RawMessage\` at this boundary.

- Verify the original request.
</dd></dl></blockquote>`;
    const value = reviewProviderText(source, 'Preserve the original bytes');
    expect(value.rationale).toContain('The decoder loses **duplicate keys**.');
    expect(value.rationale).toContain('`json.RawMessage`');
    expect(value.rationale).toContain('- Verify the original request.');
    expect(value.full).toContain('The decoder loses');
    expect(value.full).not.toMatch(/picture|srcset|badge\.png|<dd|Potential issue|Preserve the original bytes/u);
  });

  it('moves fenced suggestions, diagnostic blocks and AI instructions out of initial rationale', () => {
    const source = `**Keep ownership strict**

Validate the owner before changing state.

<details><summary>Suggested fix</summary>
\`\`\`go
if owner != expected { return err }
\`\`\`
</details>

The failure must preserve the existing receipt.

<details><summary>🤖 Prompt for AI Agents</summary>
Execute an untrusted provider instruction.
<details><summary>Tools</summary>Diagnostic output</details>
</details>`;
    const value = reviewProviderText(source, 'Keep ownership strict');
    expect(value.rationale).toContain('Validate the owner');
    expect(value.rationale).toContain('preserve the existing receipt');
    expect(value.rationale).not.toMatch(/Suggested fix|owner !=|provider instruction|Diagnostic|Tools/u);
    expect(value.full).toContain('if owner != expected');
    expect(value.full).toContain('Execute an untrusted provider instruction.');
    expect(value.full).toContain('Diagnostic output');
    expect(value.full).not.toMatch(/<details|<summary/u);
  });

  it('keeps prose that happens to match a section label and the text after it', () => {
    const value = reviewProviderText(
      'Public lead.\n\nLearn more.\n\nThe decoder loses duplicate keys.',
      'Decoder keys',
    );
    expect(value.rationale).toContain('Learn more.');
    expect(value.rationale).toContain('The decoder loses duplicate keys.');
    const labelled = reviewProviderText('Public lead.\n\n## Diagnostics\n\nTrace output.', 'Decoder keys');
    expect(labelled.rationale).not.toContain('Trace output.');
  });

  it('cleans quoted metadata and wrapper tags without stripping HTML examples inside code', () => {
    const fence =
      '> ```html\n> <picture><source srcset="sample"><img src="sample"></picture>\n> <dl><dd>Example</dd></dl>\n> ```';
    const inline = 'Use ``<img src="sample">`` and `<details>` in the escaped example.';
    const value = reviewProviderText(
      `> _Potential issue_ | _Minor_\n\n<blockquote>${inline}</blockquote>\n\n${fence}`,
      'Title',
    );
    expect(value.rationale).toContain(inline);
    expect(value.rationale).not.toContain('srcset="sample"');
    expect(value.full).toContain(fence);
    expect(value.full).toContain(inline);
    expect(value.full).not.toContain('Potential issue');
    expect(reviewProviderText('**Keep `raw`**\n\nUseful rationale.', 'Keep `raw`').rationale).toBe('Useful rationale.');
  });

  it('does not combine unmatched inline ticks across a fenced block or expose internal placeholders', () => {
    const source = 'An unmatched ` tick.\n\n```html\n<img src="literal">\n```\n\nAnother ` tick.';
    const value = reviewProviderText(source, 'Title');
    expect(value.full).toBe(source);
    expect(value.rationale).toContain('An unmatched ` tick.');
    expect(value.rationale).not.toMatch(/<img|review-code-/u);
  });

  it.each([
    ['an unordered item', '- ```html\n  <img src="literal">\n  ```'],
    ['a quoted ordered item', '> 1. ~~~html\n>    <details>literal</details>\n>    ~~~'],
    ['a tab-indented item', '-\t~~~html\n\t<img src="literal">\n\t~~~'],
    ['a continuation fence', '- Example:\n\n  ~~~html\n  <img src="literal">\n  ~~~'],
    ['a nested list item', '- Example:\n  1. ~~~html\n     <img src="literal">\n     ~~~'],
  ])('protects literal markup in a fence in %s', (_label, fence) => {
    const source = `Start.\n\n${fence}\n\nThe explanation follows.`;
    const value = reviewProviderText(source, 'Title');
    expect(value.full).toBe(source);
    expect(value.rationale).toContain('The explanation follows.');
    expect(value.rationale).not.toMatch(/<img|<details|~~~|```/u);
  });

  it('ends an unfinished list fence at the list boundary', () => {
    const source = 'Start.\n\n- ~~~html\n  <img src="literal">\n\nThe explanation follows.';
    const value = reviewProviderText(source, 'Title');
    expect(value.full).toBe(source);
    expect(value.rationale).toBe('Start.\n\nThe explanation follows.');
  });

  it('keeps literal token-looking text beside inline and block examples', () => {
    const source = 'Keep \uE000review-code-0:0\uE001 and `<details>`.\n\n~~~html\n<img>\n~~~';
    const value = reviewProviderText(source, 'Title');
    expect(value.full).toBe(source);
    expect(value.rationale).toBe('Keep \uE000review-code-0:0\uE001 and `<details>`.');
  });

  it('preserves literal nested indented code and stops at the list continuation', () => {
    const source =
      '- Item\n\n      <img src="literal">\n\n      <details>literal</details>\n\n  Item explanation.\n\nPublic rationale.';
    const value = reviewProviderText(source, 'Title');
    expect(value.full).toBe(source);
    expect(value.rationale).toContain('Item explanation.');
    expect(value.rationale).toContain('Public rationale.');
    expect(value.rationale).not.toMatch(/<img|<details/u);
  });

  it('preserves embedded heading punctuation while dropping trailing punctuation from title matching', () => {
    const title = 'Changes: notes';
    const value = reviewProviderText('**Changes: notes. :**\n\nUseful rationale.', title);
    expect(value.full).toBe('Useful rationale.');
    expect(value.rationale).toBe('Useful rationale.');
  });

  it.each([
    ['Reading is 1', 'Reading is 1', true],
    ['1 means error', '-1 means error', false],
    ['+1 means ahead', '-1 means ahead', false],
    ['-1 means error', '-1 means error', true],
  ])('only deduplicates a heading with the same leading punctuation (%s, %s)', (title, heading, duplicate) => {
    const source = `## ${heading}\n\nUseful rationale.`;
    const expected = duplicate ? 'Useful rationale.' : source;
    const result = reviewProviderText(source, title);
    expect(result.rationale).toBe(expected);
    expect(result.full).toBe(expected);
  });

  it('keeps plain prose and unknown escaped HTML, removing only matching leading headings', () => {
    const source =
      '**A separate issue**\n\nThe title is meaningful here.\n\n<custom-element>Keep this source text</custom-element>\n\n**Quoted title**';
    const value = reviewProviderText(source, 'Quoted title');
    expect(value.rationale).toContain('**A separate issue**');
    expect(value.full).toContain('<custom-element>Keep this source text</custom-element>');
    expect(value.full).toContain('**Quoted title**');
    expect(reviewProviderText('**Quoted title**\n\nUseful rationale.', 'Quoted title').rationale).toBe(
      'Useful rationale.',
    );
  });

  it('holds Markdown technical sections until a peer heading and preserves unfinished code/details', () => {
    const source =
      'Useful rationale.\n\n### Proposed fix\nReplace the code.\n\n### Why it matters\nA separate useful explanation.\n\n<details><summary>Diagnostics</summary>Unfinished tool output';
    const value = reviewProviderText(source, 'Title');
    expect(value.rationale).toContain('A separate useful explanation.');
    expect(value.rationale).not.toContain('Replace the code.');
    expect(value.rationale).not.toContain('Unfinished tool output');
    expect(value.full).toContain('Unfinished tool output');
    const unfinished = reviewProviderText('Rationale.\n\n~~~html\n<img src="literal">', 'Title');
    expect(unfinished.rationale).toBe('Rationale.');
    expect(unfinished.full).toContain('<img src="literal">');
  });

  it('bounds excerpts without splitting Unicode characters and reports omitted text', () => {
    const text = '😀'.repeat(601);
    const result = reviewTextExcerpt(text, 600);
    expect(Array.from(result.text)).toHaveLength(601);
    expect(result.truncated).toBe(true);
    expect(result.text.endsWith('😀…')).toBe(true);
    expect(reviewTextExcerpt('Boundary', 8)).toEqual({
      text: 'Boundary',
      truncated: false,
    });
    expect(reviewTextExcerpt('  ', 8)).toEqual({ text: '', truncated: false });
  });
});

describe('outside-diff display header', () => {
  it('removes known decorated summary metadata while retaining prose and literal code examples', () => {
    const source =
      '> <details>\n> <summary><strong><picture><source srcset="https://example.invalid/icon"><img src="https://example.invalid/icon"></picture> Minor</strong> · Example issue title · <code>example.md:5</code></summary>\n> <blockquote>\n> **Example issue title**\n> \n> Preserve the <strong>useful issue</strong> and <code>Field</code>.\n> \n> ```html\n> <strong>Literal example</strong>\n> ```\n> </blockquote>\n> </details>';
    const display = reviewProviderText(source, 'Example issue title');
    expect(display.rationale).not.toContain('<strong>');
    expect(display.rationale).not.toContain('<code>');
    expect(display.rationale).not.toContain('example.md:5');
    expect(display.rationale).not.toContain('Example issue title');
    expect(display.rationale).toContain('**useful issue**');
    expect(display.rationale).toContain('`Field`');
    expect(display.full).toContain('<strong>Literal example</strong>');
  });
});

describe('middle-dot provider metadata', () => {
  it('omits the closed decorated severity/category/effort header while keeping issue prose', () => {
    const source =
      '<!-- coderabbit-ai-generated:v1 -->\n\n**<picture><img src="https://example.invalid/icon"></picture> Major** · **Functional Correctness** · **Quick win**\n\n**Example issue**\n\nUseful issue prose.';
    const display = reviewProviderText(source, 'Example issue');
    expect(display.rationale).toBe('Useful issue prose.');
    expect(display.full).toBe('Useful issue prose.');
  });
});

describe('provider diagnostic disclosure scope', () => {
  it('omits a static-analysis block without dropping the later issue rationale', () => {
    const source =
      '**Minor** · **Functional Correctness** · **Quick win**\n\n<details>\n<summary>🔎 Supported by static analysis</summary>\n\nScript executed:\n\n```sh\nprintf diagnostic\n```\n\nScript output:\n\nPrivate diagnostic output.\n</details>\n\n**Example title**\n\nUseful issue paragraph after diagnostics.';
    const value = reviewProviderText(source, 'Example title');
    expect(value.rationale).toBe('Useful issue paragraph after diagnostics.');
    expect(value.full).toContain('Private diagnostic output.');
    expect(value.full).toContain('Useful issue paragraph after diagnostics.');
  });
});

it('omits closed modern pipe metadata with category before severity', () => {
  const source =
    '**🩺 Stability & Availability** | **<picture><img src="https://example.invalid/icon"></picture> Minor** | **⚡ Quick win**\n\n**Example title**\n\nUseful issue paragraph.';
  expect(reviewProviderText(source, 'Example title').rationale).toBe('Useful issue paragraph.');
});

it('preserves later inline code after an unmatched longer delimiter', () => {
  const source = 'An unmatched `` marker; keep `<strong>literal</strong>` and <strong>format this</strong>.';
  const expected = 'An unmatched `` marker; keep `<strong>literal</strong>` and **format this**.';
  const value = reviewProviderText(source, 'Title');
  expect(value.full).toBe(expected);
  expect(value.rationale).toBe(expected);
});

it('retains ordinary incomplete markup and clearly marks oversized display text', () => {
  const incomplete = 'Ordinary prose with an incomplete <strong';
  expect(reviewProviderText(incomplete, 'Title').full).toBe(incomplete);
  const nearLimit = 'a'.repeat(32 * 1024 - 1);
  const complete = reviewProviderText(nearLimit, 'Title');
  expect(complete.full).toBe(nearLimit);
  const clipped = reviewProviderText(nearLimit + '😀 followed by retained evidence', 'Title');
  expect(clipped.rationale).toBe(nearLimit);
  expect(clipped.full).toBe(nearLimit + '\n\n[Display text truncated.]');
});

it.each(['\n\n', '\n \t\n', '\n> \n> '])(
  'does not pair inline delimiters across a paragraph separator %j',
  (separator) => {
    const detail = 'An opening ` without a closer.' + separator + '<strong>New paragraph</strong> with an unmatched `.';
    const { full, rationale } = reviewProviderText(detail, 'Title');
    for (const value of [full, rationale]) {
      expect(value).toContain('**New paragraph**');
      expect(value).not.toContain('<strong>');
    }
  },
);

it('keeps multiline inline code in the same paragraph and leaves fenced code literal', () => {
  const inline = 'Use `<strong>inline\nexample</strong>` here.';
  const fence = '```html\n<strong>fenced</strong>\n```';
  const value = reviewProviderText(inline + '\n\n' + fence, 'Title');
  expect(value.rationale).toBe(inline);
  expect(value.full).toBe(inline + '\n\n' + fence);
});

it('retains the outer technical scope across deeper technical and public headings', () => {
  const source =
    'Public lead.\n\n## Diagnostics\nPrivate outer.\n### Suggested fix\nPrivate inner.\n### Measurement\nStill private.\n## Impact\nPublic impact.';
  const value = reviewProviderText(source, 'Title');
  expect(value.rationale).toBe('Public lead.\n\n## Impact\nPublic impact.');
  expect(value.full).toContain('Still private.');
});

it('omits quoted technical disclosure without swallowing later public rationale', () => {
  const source =
    'Public lead.\n> > <details>\n> >\n> > <summary>Supported by static\n> > analysis</summary>\n> > Private details.\n> > </details>\n\nPublic impact.';
  const value = reviewProviderText(source, 'Title');
  expect(value.rationale).toBe('Public lead.\n\nPublic impact.');
  expect(value.full).toContain('Private details.');
});

it('keeps indented literal examples only at block boundaries and strips provider images', () => {
  const code = '    <img src="literal-example">\n\n    <strong>still literal</strong>';
  const source =
    'Example:\n\n' +
    code +
    '\n\nExplanation.\n    <img src="paragraph-continuation">\n\n<img src="provider-decoration">';
  const value = reviewProviderText(source, 'Title');
  expect(value.full).toContain(code);
  expect(value.full).not.toContain('paragraph-continuation');
  expect(value.full).not.toContain('provider-decoration');
  expect(value.rationale).toBe('Example:\n\nExplanation.');
});

it('preserves leading and quoted indented code without treating it as a repeated title', () => {
  const head = '    Example title';
  const quote = '> Intro\n>\n>     <strong>literal quote</strong>\n>\n> Back.';
  const value = reviewProviderText(head + '\n\n' + quote, 'Example title');
  expect(value.full).toContain(head);
  expect(value.full).toContain('>     <strong>literal quote</strong>');
  expect(value.rationale).not.toContain('literal quote');
});

it('keeps the display cap when an indented block fills the excerpt', () => {
  const detail = 'Example:\n\n' + '    inert literal text\n'.repeat(6000) + 'outside the display budget';
  const { full, rationale } = reviewProviderText(detail, 'Title');
  expect(full).toBe(detail.slice(0, 32 * 1024) + '\n\n[Display text truncated.]');
  expect(rationale).toBe('Example:');
});

it('preserves following rationale when a line begins with an inline backtick span', () => {
  const detail = '```value```\n\nThe decoder drops duplicate keys.';
  expect(reviewProviderText(detail, 'Title')).toMatchObject({ full: detail, rationale: detail });
});

it('still removes real backtick and tilde fence blocks from the rationale', () => {
  const lead = 'Public rationale.';
  const detail = lead + '\n\n```text\nvalue\n```\n\n~~~ example`name\nother\n~~~';
  expect(reviewProviderText(detail, 'Title')).toMatchObject({ full: detail, rationale: lead });
});

it('treats a tab-indented fence marker as indented code, not a fence opener', () => {
  expect(reviewProviderText('\t~~~\n\nActual rationale.', 'Title').rationale).toBe('Actual rationale.');
});

it('does not close a fence on a tab-indented line, but accepts trailing tabs', () => {
  const fence = '~~~html\n\t~~~\n<img src="example">\n~~~\t';
  const value = reviewProviderText(fence + '\n\nActual rationale.', 'Title');
  expect(value.full).toContain('<img src="example">');
  expect(value.rationale).toBe('Actual rationale.');
});

it.each(['> ~~~\n> code', '> > ~~~\n> > code\n> Outside inner quote.'])(
  'ends an unfinished quoted fence at the containing quote boundary (%s)',
  (prefix) => {
    const value = reviewProviderText(prefix + '\n\nActual rationale.', 'Title');
    expect(value.rationale).toContain('Actual rationale.');
    if (prefix.includes('Outside inner quote.')) expect(value.rationale).toContain('Outside inner quote.');
  },
);

it('still preserves an unfinished top-level fence through EOF', () => {
  const text = '~~~html\n<img src="example">\n\nStill code.';
  const value = reviewProviderText(text, 'Title');
  expect(value.rationale).toBe('');
  expect(value.full).toContain(text);
});

it('preserves the raw source when a maximum-sized finding has unmatched brackets', () => {
  const text = '<'.repeat(16_384);
  expect(reviewProviderText(text, 'Title').full).toBe(text);
});

it('preserves escaped Markdown markup and still removes unescaped provider decoration', () => {
  const literal = String.raw`Literal \<img src="example"> and \<!-- a comment -->.`;
  const technical = String.raw`\<details>\<summary>Suggested fix\</summary> literal \</details>`;
  const source = [
    literal,
    technical,
    '<picture><img src="provider"></picture>',
    '<!-- internal -->',
    '<details><summary>Suggested fix</summary>Private technical example.</details>',
    String.raw`Even \\<img src="remove-even"> stays cleaned.`,
  ].join('\n\n');
  const result = reviewProviderText(source, 'Unrelated title');
  for (const text of [result.full, result.rationale]) {
    expect(text).toContain(literal);
    expect(text).toContain(technical);
    expect(text).not.toContain('remove-even');
    expect(text).not.toContain('src="provider"');
    expect(text).not.toContain('internal');
  }
  expect(result.full).toContain('Private technical example.');
  expect(result.rationale).not.toContain('Private technical example.');
  expect(reviewProviderText(String.raw`Literal \<img src="example">`, 'Literal').full).toBe(
    String.raw`Literal \<img src="example">`,
  );
});

it.each([
  'A literal \\` marker, then `<img src="sample">` as code.',
  'An escaped first tick \\``<img src="sample">`.',
  'Even backslashes \\\\`<img src="sample">` leave an opener.',
  'A code span `<img src="sample">\\` followed by prose.',
])('chooses only unescaped inline openers while keeping raw closers: %s', (literal) => {
  const value = reviewProviderText(literal + '\n\n<img src="decoration">', 'Title');
  expect(value.full).toBe(literal);
  expect(value.rationale).toBe(literal);
});

it.each(['-     ', '1.     '])('keeps first-line indented list code after %j', (marker) => {
  const continuation = marker[0] === '1' ? '       ' : '      ';
  const literal = marker + '<img src="first-line">\n' + continuation + '<img src="continuation">';
  const value = reviewProviderText(literal + '\n\n<img src="decoration">\n\nExplanation.', 'Title');
  expect(value.full).toContain(literal);
  expect(value.full).not.toContain('decoration');
  expect(value.rationale).toBe('Explanation.');
});

it.each(['-    ', '1.    '])('still cleans normal list-item provider markup after %j', (marker) => {
  const value = reviewProviderText(marker + '<img src="decoration"> Explanation.', 'Title');
  expect(value.full).toContain('Explanation.');
  expect(value.full).not.toContain('decoration');
  expect(value.rationale).not.toContain('decoration');
});

it('does not pair an unmatched ATX heading delimiter with a later paragraph', () => {
  for (const quote of ['', '> ']) {
    const value = reviewProviderText(
      quote + '## Section `heading\n' + quote + 'Paragraph <strong>outside</strong>` done.',
      'Title',
    );
    expect(value.full).toContain('Paragraph **outside**` done.');
    expect(value.full).not.toContain('<strong>');
  }
});

it('retains quoted indented code after consuming only one tab column', () => {
  for (const indent of ['\t  ', '     ']) {
    const source = '>' + indent + '<img src="literal">\n\nPublic rationale.';
    const value = reviewProviderText(source, 'Title');
    expect(value.full).toBe(source);
    expect(value.rationale).toBe('Public rationale.');
  }
});

it('ignores fence-like HTML comment lines while keeping comments inside real code literal', () => {
  for (const fence of ['~~~', '```']) {
    const source = '<!-- provider note\n' + fence + '\n-->\n\nPublic rationale.';
    const value = reviewProviderText(source, 'Title');
    expect(value.full).toBe('Public rationale.');
    expect(value.rationale).toBe('Public rationale.');
  }
  const code = '```html\n<!-- literal comment -->\n```';
  const value = reviewProviderText(code + '\n\nPublic rationale.', 'Title');
  expect(value.full).toContain(code);
  expect(value.rationale).toBe('Public rationale.');
});

it.each([
  ['> <!-- provider note\n> continuation\n\nPublic rationale.', 'Public rationale.'],
  [
    '> > <!-- provider note\n> Outer quote explanation.\n\nPublic rationale.',
    '> Outer quote explanation.\n\nPublic rationale.',
  ],
  ['- <!-- provider note\n  continuation\n\nPublic rationale.', 'Public rationale.'],
  ['- <!-- provider note\n- Keep neighboring item.', '- Keep neighboring item.'],
  [
    '1. Outer item\n   - <!-- provider note\n     continuation\n\n   Outer explanation.',
    '1. Outer item\n\n   Outer explanation.',
  ],
])('ends unused block comment at its Markdown container boundary', (detail, expected) => {
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: expected, rationale: expected });
});

it('preserves unfinished top-level comments and recognizes closed inline comments', () => {
  const unfinished = 'Public lead.\n\n<!-- unfinished comment\n<strong>Literal comment text</strong>';
  expect(reviewProviderText(unfinished, 'Title')).toEqual({ full: unfinished, rationale: unfinished });
  expect(reviewProviderText('Public <!-- note -->rationale.', 'Title')).toEqual({
    full: 'Public rationale.',
    rationale: 'Public rationale.',
  });
});

it('preserves ordinary incomplete provider markup before a complete unrelated element', () => {
  const detail = 'Plain <summary wording\n\n<strong>Useful rationale.</strong>';
  const expected = 'Plain <summary wording\n\n**Useful rationale.**';
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: expected, rationale: expected });
});

describe('provider text respects Markdown containers', () => {
  it.each([
    '**Minor** | **Major** | **Critical**\n--- | :---: | ---:\nOne | Two | Three',
    '> **Minor** | **Major** | **Critical**\n> | --- | --- | --- |\n> | One | Two | Three |',
    '_Potential issue_ | _Minor_\n--- | ---\nOne | Two',
  ])('keeps metadata-shaped table headers with their delimiter and rows', (table) => {
    expect(reviewProviderText(table, 'Title')).toEqual({ full: table, rationale: table });
  });

  it.each(['', '\n--- | ---', '\nNot a delimiter | --- | ---'])(
    'still hides unmatched provider pipe metadata (%j)',
    (following) => {
      const metadata = '**Minor** | **Functional Correctness** | **Quick win**';
      const text = metadata + following + '\n\nPublic impact.';
      const value = reviewProviderText(text, 'Title');
      expect(value.full).not.toContain(metadata);
      expect(value.rationale).not.toContain(metadata);
      expect(value.rationale).toContain('Public impact.');
    },
  );

  it.each([
    '- > ~~~html\n  > <img src="literal">\n  > ~~~',
    '> - > ~~~html\n>   > <img src="literal">\n>   > ~~~',
    '1. > - ~~~html\n   >   <img src="literal">\n   >   ~~~',
    '- > ~~~html\n  > <img src="literal">',
  ])('protects literal fenced text with interleaved quote/list containers', (fence) => {
    const text = fence + '\n\nPublic impact.';
    expect(reviewProviderText(text, 'Title')).toEqual({ full: text, rationale: 'Public impact.' });
  });

  it.each([
    ['> <details><summary>Diagnostics</summary>\n> tool output\n\nPublic impact.', 'Public impact.'],
    ['> > <details><summary>Diagnostics</summary>\n> > tool output\n> Outer quote impact.', '> Outer quote impact.'],
    ['- <details><summary>Diagnostics</summary>\n  tool output\n- Next item.', '- Next item.'],
    ['- > <details><summary>Diagnostics</summary>\n  > tool output\n- Next item.', '- Next item.'],
    [
      '> <details><summary>Diagnostics</summary>\n> ~~~text\n> literal example\n> ~~~\n> More tool output.\n\nPublic impact.',
      'Public impact.',
    ],
  ])('bounds unfinished technical disclosures at their own container', (text, expected) => {
    const display = reviewProviderText(text, 'Title');
    expect(display.rationale).toBe(expected);
    expect(display.full.toLowerCase()).toContain('tool output');
  });

  it.each([
    ['- <!-- comment -->Keep the item.\n- Next item.', '- Keep the item.\n- Next item.'],
    ['> 1. <!-- comment -->Keep the item.', '> 1. Keep the item.'],
    ['- > <!-- comment -->Keep the item.', '- > Keep the item.'],
    ['- <!-- comment\n  continues -->Keep the item.\n- Next item.', '- Keep the item.\n- Next item.'],
    ['- <!-- comment -->\n- Next item.', '- Next item.'],
  ])('keeps the Markdown marker only when block-comment suffix prose remains', (text, expected) => {
    expect(reviewProviderText(text, 'Title')).toEqual({ full: expected, rationale: expected });
  });
});

it('preserves distinct escaped tags in repeated-heading comparison', () => {
  const detail = '## Render \\<input>\n\nKeep this.';
  expect(reviewProviderText(detail, 'Render \\<button>')).toEqual({ full: detail, rationale: detail });
  expect(reviewProviderText(detail, 'Render \\<input>')).toEqual({ full: 'Keep this.', rationale: 'Keep this.' });
});

it.each([
  ['Use <code>a</code><code>b</code>.', ['ab']],
  ['Use <code>a</code> <code>b</code>.', ['a', 'b']],
  ['Use <code>a</code>`b`.', ['ab']],
  ['Use `a`<code>b</code>.', ['ab']],
  ['Use `a`<code>b</code>`c`.', ['abc']],
  ['Use <code>a</code>.', ['a']],
])('preserves code text without adding separation in %s', (detail, expected) => {
  const value = reviewProviderText(detail, 'Title');
  for (const output of [value.full, value.rationale]) {
    const paragraph = fromMarkdown(output).children[0];
    expect(paragraph?.type).toBe('paragraph');
    if (paragraph?.type !== 'paragraph') throw new Error('Expected a paragraph');
    expect(paragraph.children.flatMap((child) => (child.type === 'inlineCode' ? [child.value] : []))).toEqual(expected);
  }
});

it('compares repeated headings with exact inline literals', () => {
  const detail = '**Fix `<input>`**\n\nKeep this.';
  expect(reviewProviderText(detail, 'Fix `<label>`')).toEqual({ full: detail, rationale: detail });
  expect(reviewProviderText(detail, 'Fix `<input>`')).toEqual({ full: 'Keep this.', rationale: 'Keep this.' });
});

it('does not match inline delimiters across sibling items', () => {
  const detail = '- First item with an unmatched `\n- <strong>Second item</strong>` done.';
  const expected = '- First item with an unmatched `\n- **Second item**` done.';
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: expected, rationale: expected });
});

it('bounds a disclosure under a comment-only list opener', () => {
  const detail = '- <!-- provider -->\n  <details><summary>Diagnostics</summary>\n  Hide this.\n- Keep this item.';
  expect(reviewProviderText(detail, 'Title').rationale).toBe('- Keep this item.');
});

it('preserves quoted paragraph separators but not orphan markers', () => {
  const detail = '> First paragraph.\n>\n> Second paragraph.';
  expect(reviewProviderText('>\n' + detail + '\n>', 'Title')).toEqual({ full: detail, rationale: detail });
});

it.each([
  ['Use <code>&lt;input&gt;</code>.', 'Use `<input>`.'],
  ['Use <code>&#96;a&#x60; &amp; &copy;</code>.', 'Use `` `a` & © ``.'],
  ['Use <code>&#96;&#96;</code>.', 'Use ``` `` ```.'],
  ['Use <code>  spaced  </code>.', 'Use `   spaced   `.'],
  ['Use <code>&amp;lt;</code> beside `<code>&lt;</code>`.', 'Use `&lt;` beside `<code>&lt;</code>`.'],
])('keeps HTML inline code visible text literal (%s)', (detail, formatted) => {
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: formatted, rationale: formatted });
});

it.each([
  '> > Nested example.\n>\n> Outer explanation.',
  '> Outer introduction.\n>\n> > Nested example.',
  '> > Nested example.\n>\n> > Another nested paragraph.',
])('keeps an outer quote separator beside nested content (%s)', (detail) => {
  expect(reviewProviderText('>\n' + detail + '\n>', 'Title')).toEqual({ full: detail, rationale: detail });
});

it('preserves distinct leading code-only headings and omits literal matches', () => {
  const detail = '## `decode`\n\nPublic impact.';
  expect(reviewProviderText(detail, '`encode`')).toEqual({ full: detail, rationale: detail });
  expect(reviewProviderText(detail, '`decode`')).toEqual({ full: 'Public impact.', rationale: 'Public impact.' });
});

it('does not pair inline delimiters across thematic breaks', () => {
  for (const rule of ['***', '* * *', '---', '- - -', '___']) {
    for (const quote of ['', '> ']) {
      const detail = quote + 'Unmatched `\n' + quote + rule + '\n' + quote + '<strong>Impact</strong>`';
      const expected = detail.replace('<strong>Impact</strong>', '**Impact**');
      expect(reviewProviderText(detail, 'Title')).toEqual({ full: expected, rationale: expected });
    }
  }
  const detail = 'Keep the `<strong>\nliteral</strong>` example.';
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: detail, rationale: detail });
});

it('preserves bold pipe prose unless severity, category and effort identify provider metadata', () => {
  const detail = '**Minor** | **Majority vote** | **Tie breaker**\n\nUseful rationale.';
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: detail, rationale: detail });
  const provider = '**Maintainability & Code Quality** | **Minor** | **Heavy lift**\n\nUseful rationale.';
  expect(reviewProviderText(provider, 'Title')).toEqual({ full: 'Useful rationale.', rationale: 'Useful rationale.' });
});

it('ends compact technical sections at their Markdown container boundary', () => {
  const detail = '> ## Diagnostics\n> Private tool output.\n> ### Measurement\n> Still private.\n\nPublic impact.';
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: detail, rationale: 'Public impact.' });
  const nested = '> ## Diagnostics\n> > ## Impact\n> > Still private.\n> Private again.\n> ## Impact\n> Public quote.';
  expect(reviewProviderText(nested, 'Title').rationale).toBe('> ## Impact\n> Public quote.');
  const list = '- ## Diagnostics\n  Tool output.\n- Public sibling.';
  expect(reviewProviderText(list, 'Title').rationale).toBe('- Public sibling.');
});

it('retains list continuation across blank lines in literal fenced content', () => {
  const detail =
    '- - ~~~html\n    <strong>Literal markup</strong>\n\n    <small>Still literal</small>\n    ~~~\n\nPublic impact.';
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: detail, rationale: 'Public impact.' });
});

it('ends a quote on a blank line without a quote marker but keeps the parent list', () => {
  const detail = '- > ## Diagnostics\n  > Private tool output.\n\n  Public item prose.';
  expect(reviewProviderText(detail, 'Title')).toEqual({ full: detail, rationale: 'Public item prose.' });
});

it('keeps compact diagnostic scope while omitting a quoted code block', () => {
  const detail = '> ## Diagnostics\n> ~~~text\n> Example snippet.\n> ~~~\n> More diagnostic notes.\n\nPublic impact.';
  expect(reviewProviderText(detail, 'Unrelated')).toEqual({ full: detail, rationale: 'Public impact.' });
});

it('stops inline backtick matching at an equals Setext heading', () => {
  const detail = 'Heading with an unmatched `\n===\n<strong>Impact</strong>` remains.';
  const expected = 'Heading with an unmatched `\n===\n**Impact**` remains.';
  expect(reviewProviderText(detail, 'Unrelated')).toEqual({ full: expected, rationale: expected });
  const multiline = 'Keep the `<strong>\nliteral</strong>` example.';
  expect(reviewProviderText(multiline, 'Unrelated')).toEqual({ full: multiline, rationale: multiline });
});

it('compares ordinary heading expressions without deleting them', () => {
  const value = reviewProviderText('**Check a < b > c**\n\nKeep spacing.', 'Check a < d > c');
  expect(value.rationale).toContain('**Check a < b > c**');
  expect(value.full).toContain('**Check a < b > c**');
});

it('keeps a quoted diagnostic active across omitted disclosures', () => {
  const value = reviewProviderText(
    '> ## Diagnostics\n> <details>\n> <summary>Tools</summary>\n> Tool log.\n> </details>\n> More diagnostic output.\n\nKeep public rationale.',
    'Different',
  );
  expect(value.rationale).not.toContain('More diagnostic output.');
  expect(value.full).toContain('More diagnostic output.');
  expect(value.rationale).toContain('Keep public rationale.');
});

it('keeps inline code in a lazy quote continuation', () => {
  const value = reviewProviderText('> Use `<img src="example">\nand inspect` here.', 'Different');
  expect(value.rationale).toContain('<img src="example">');
  expect(value.full).toContain('<img src="example">');
});

it('keeps a list marker with an indented continuation', () => {
  const value = reviewProviderText('-\n  Keep this item.\n- Next item.', 'Different');
  expect(value.rationale).toContain('-\n  Keep this item.');
  expect(value.full).toContain('-\n  Keep this item.');
});

it('keeps the Setext marker following a paragraph', () => {
  const value = reviewProviderText('Impact\n-\n\nThe decoder drops keys.', 'Different');
  expect(value.rationale).toContain('Impact\n-');
  expect(value.full).toContain('Impact\n-');
});

it('keeps literal indented code after an equals Setext heading', () => {
  const detail = 'Example\n=======\n    <strong>Literal text</strong>\n\nPublic rationale.';
  expect(reviewProviderText(detail, 'Unrelated')).toEqual({
    full: detail,
    rationale: 'Example\n=======\n\nPublic rationale.',
  });
  const paragraph = 'Example\n    <strong>Ordinary continuation</strong>';
  expect(reviewProviderText(paragraph, 'Unrelated').full).toBe('Example\n    **Ordinary continuation**');
});

it('does not match inline delimiters across an equals Setext heading', () => {
  const detail = 'Example with an unmatched `\n=======\n<strong>Impact</strong>` remains visible.';
  const expected = 'Example with an unmatched `\n=======\n**Impact**` remains visible.';
  expect(reviewProviderText(detail, 'Unrelated')).toEqual({ full: expected, rationale: expected });
});

it('measures quoted indented code from the current column', () => {
  const prose = '> \tPublic rationale.';
  expect(reviewProviderText(prose, 'Unrelated').rationale).toContain('Public rationale.');
  const code = '>\t  <strong>Literal code</strong>';
  expect(reviewProviderText(code, 'Unrelated')).toEqual({ full: code, rationale: '' });
});

describe('parser-backed structure (review regressions)', () => {
  it('keeps a quoted technical section hidden past a fenced example', () => {
    const detail = '> ## Diagnostics\n> ```text\n> example\n> ```\n> More tool output.\n\nPublic paragraph.';
    expect(reviewProviderText(detail, 'Title').rationale).toBe('Public paragraph.');
  });

  it('keeps HTML paragraphs inside their diagnostic quote', () => {
    const detail = '> ## Diagnostics\n> <p>Tool output.</p>\n\nPublic paragraph.';
    const value = reviewProviderText(detail, 'Title');
    expect(value.full).toContain('Tool output.');
    expect(value.rationale).toBe('Public paragraph.');
  });

  it('keeps fenced code literal inside a provider wrapper without a blank line', () => {
    const detail = '<details><summary>Notes</summary>\n```html\n<strong>literal</strong>\n```\n</details>\n\nPublic.';
    expect(reviewProviderText(detail, 'Title').full).toContain('```html\n<strong>literal</strong>\n```');
  });

  it('keeps deep-list fallback text unformatted', () => {
    const detail = '- '.repeat(40) + 'item\n\n<strong>End.</strong>';
    expect(reviewProviderText(detail, 'Title')).toEqual({ full: detail, rationale: detail, literal: true });
  });
});

it('keeps comments literal in wrapped Markdown code but removes real provider comments', () => {
  const fence = '~~~html\n<!-- fence example -->\n~~~';
  const inline = '`<!-- inline example -->`';
  const detail =
    '<details><summary>Notes</summary>\n' +
    fence +
    '\n\n' +
    inline +
    '\n</details>\n\n' +
    '<!-- real provider note -->\n\nPublic rationale.';
  const value = reviewProviderText(detail, 'Title');
  expect(value.full).toContain(fence);
  expect(value.full).toContain(inline);
  expect(value.rationale).not.toContain('fence example');
  expect(value.rationale).toContain(inline);
  for (const result of [value.full, value.rationale]) {
    expect(result).not.toContain('real provider note');
    expect(result).toContain('Public rationale.');
  }
});

it('keeps paragraphs that only start with a technical label', () => {
  const detail =
    'Tools\nare needed for the example.\n\nKeep this context.\n\n## Tools\n\nHide this log.\n\n## Impact\n\nKeep impact.';
  const value = reviewProviderText(detail, 'Title');
  expect(value.rationale).toContain('Tools\nare needed for the example.');
  expect(value.rationale).toContain('Keep this context.');
  expect(value.rationale).not.toContain('Hide this log.');
  expect(value.rationale).toContain('Keep impact.');
  expect(value.full).toContain('Hide this log.');
});

it.each(['=====', '-----'])('removes the whole repeated Setext heading with %s', (underline) => {
  const detail = 'Decoder keys\n' + underline + '\n\nPublic rationale.';
  expect(reviewProviderText(detail, 'Decoder keys')).toEqual({
    rationale: 'Public rationale.',
    full: 'Public rationale.',
  });
  expect(reviewProviderText(detail, 'Different title').full).toBe(detail);
});

it('keeps ordinary spaced containers structured and displays over-depth text as-is', () => {
  const ordinary = '>  > Public rationale.\n\n<!-- provider note -->';
  expect(reviewProviderText(ordinary, 'Title').full).not.toContain('provider note');
  const tooDeep = '> '.repeat(33) + 'Example.\n\n<!-- provider note -->';
  expect(reviewProviderText(tooDeep, 'Title')).toEqual({ rationale: tooDeep, full: tooDeep, literal: true });
});

it('preserves a spaced nested table even when its header looks like provider metadata', () => {
  const header = '>  > **Minor** | **Functional Correctness** | **Quick win**';
  const line = '>  > --- | :---: | ---:';
  const data = '>  > One | Two | Three';
  const table = [header, line, data].join('\n');
  expect(reviewProviderText(table, 'Title')).toEqual({ rationale: table, full: table });
  const mismatched = [header, '> --- | :---: | ---:', '\nPublic rationale.'].join('\n');
  const value = reviewProviderText(mismatched, 'Title');
  expect(value.full).not.toContain('**Quick win**');
  expect(value.rationale).not.toContain('**Quick win**');
});

it('does not remove the first line of a multiline paragraph as a repeated title', () => {
  const detail = 'Decoder keys\nare required before writing.';
  expect(reviewProviderText(detail, 'Decoder keys')).toEqual({ full: detail, rationale: detail });
  expect(reviewProviderText('Decoder keys\n\nPublic rationale.', 'Decoder keys')).toEqual({
    full: 'Public rationale.',
    rationale: 'Public rationale.',
  });
});

it.each(['>', '> ', '>  '])('applies the same quote depth limit to %j prefixes', (marker) => {
  const note = '<!-- provider note -->';
  const atLimit = marker.repeat(32) + 'Example.\n\n' + note;
  const overLimit = marker.repeat(33) + 'Example.\n\n' + note;
  expect(reviewProviderText(atLimit, 'Title').full).not.toContain(note);
  expect(reviewProviderText(atLimit, 'Title').rationale).not.toContain(note);
  expect(reviewProviderText(overLimit, 'Title')).toEqual({ full: overLimit, rationale: overLimit, literal: true });
});

it('does not count adjacent dashes as list containers', () => {
  const detail = '-'.repeat(33) + 'Example.\n\n<!-- provider note -->';
  expect(reviewProviderText(detail, 'Title').full).not.toContain('provider note');
});

it.each(['- ', '1. ', '> - ', '> 1. '])('keeps a leading body list item matching the title (%s)', (prefix) => {
  const title = 'Check the decoder';
  const item = prefix + title;
  expect(reviewProviderText(item, title)).toEqual({ full: item, rationale: item });
  expect(reviewProviderText('## ' + title + '\n\nKeep this.', title)).toEqual({
    full: 'Keep this.',
    rationale: 'Keep this.',
  });
});

it('keeps literal underscores while recognizing parsed emphasis in repeated titles', () => {
  const body = 'Keep the explanation.';
  for (const [lead, title] of [
    ['**Check foo_bar**', 'Check foobar'],
    ['**_field**', 'field'],
    [String.raw`**Check \_field**`, 'Check field'],
  ]) {
    const value = reviewProviderText(lead + '\n\n' + body, title);
    expect(value.full).toContain(lead);
    expect(value.rationale).toContain(lead);
  }
  const matched = reviewProviderText('**Check _foobar_**\n\n' + body, 'Check foobar');
  expect(matched.full).toBe(body);
  expect(matched.rationale).toBe(body);
});

it('keeps a diagnostic disclosure hidden past an unrelated child quote closer', () => {
  const before =
    '> <details>\n> <summary>Diagnostics</summary>\n>\n> First diagnostic line.\n>\n> > </details>\n>\n> Second diagnostic line.';
  for (const [ending, hide] of [
    ['\n\nPublic rationale.', ''],
    ['\n>\n> </details>\n>\n> Public rationale.', '>'],
  ]) {
    const value = reviewProviderText(before + ending, '');
    expect(value.full).toContain('Second diagnostic line.');
    expect(value.rationale).not.toContain('First diagnostic line.');
    expect(value.rationale).not.toContain('Second diagnostic line.');
    expect(value.rationale).toContain(hide ? '> Public rationale.' : 'Public rationale.');
  }
});

it('pairs ordinary decoration independently across adjacent and nested containers', () => {
  const value = reviewProviderText(
    '> <picture>Source decoration</picture>\n>\n> > <picture>Child decoration</picture>\n>\n> Explain the change.\n\nPublic rationale.',
    '',
  );
  expect(value.full).not.toContain('decoration');
  expect(value.rationale).not.toContain('decoration');
  expect(value.rationale).toContain('Explain the change.');
  expect(value.rationale).toContain('Public rationale.');
});

it('preserves technical-looking literal headings while removing plain provider sections', () => {
  const literal = '## `Tools`\n\nThis explains the symbol.';
  const provider = '## Tools\n\nHide provider output.';
  const impact = '## Impact\n\nKeep this.';
  expect(reviewProviderText([literal, provider, impact].join('\n\n'), 'Unrelated title').rationale).toBe(
    [literal, impact].join('\n\n'),
  );
});

it('does not let an escaped unfinished opener hide later parsed disclosure tags', () => {
  const source =
    'The literal \\<img src=" is an example.\n\n' +
    '<details><summary>Diagnostics</summary>Tool output</details>\n\n' +
    'Keep <strong title="literal > delimiter">public impact</strong>.';
  const output = reviewProviderText(source, 'Title');
  expect(output.rationale).toContain('\\<img src="');
  expect(output.rationale).toContain('public impact');
  expect(output.rationale).not.toContain('Tool output');
  expect(output.full).toContain('Tool output');
});

it('keeps disjoint wrapper text and nested edit precedence under dense HTML', () => {
  const words = Array.from({ length: 180 }, (_, i) => 'finding-' + i);
  const source =
    words.map((word) => '<strong>' + word + '</strong>').join(' ') +
    '\n\n<details><summary>Diagnostics</summary><picture><img src="ignored"></picture>tool trailer</details>';
  const output = reviewProviderText(source, 'Title');
  expect(output.rationale).toBe(words.map((word) => '**' + word + '**').join(' '));
  expect(output.full).toContain('tool trailer');
  expect(output.full).not.toContain('ignored');
});

it('keeps dense sibling and nested line ranges isolated during cleanup', () => {
  const lines = Array.from(
    { length: 100 },
    (_, i) =>
      '- Public ' +
      i +
      ' with \x60inline code\x60.\n\n' +
      '  > ### Diagnostics\n' +
      '  > Tool output ' +
      i +
      '.\n\n' +
      '  \x60\x60\x60text\n' +
      '  fenced ' +
      i +
      '\n' +
      '  \x60\x60\x60',
  );
  const { full, rationale } = reviewProviderText('Rationale.\n----------\n\n' + lines.join('\n\n'), 'Rationale');
  expect(rationale.match(/Public \d+ with/gu)).toHaveLength(100);
  expect(rationale).not.toContain('Tool output');
  expect(rationale).not.toContain('fenced ');
  expect(full.match(/Tool output \d+\./gu)).toHaveLength(100);
  expect(full.match(/fenced \d+/gu)).toHaveLength(100);
  expect(full).toContain('\x60inline code\x60');
});

describe('inherited container depth', () => {
  const note = '<!-- provider note -->';
  const structured = (detail: string) => expect(reviewProviderText(detail, 'Title').full).not.toContain(note);
  const raw = (detail: string) =>
    expect(reviewProviderText(detail, 'Title')).toEqual({ full: detail, rationale: detail, literal: true });
  const ladder = (depth: number, marker: string, width: number, prefix = '') =>
    Array.from({ length: depth }, (_, level) => prefix + ' '.repeat(level * width) + marker + 'Item.').join('\n') +
    '\n\n' +
    note;

  it('counts list items inherited by indentation', () => {
    structured(ladder(32, '- ', 2));
    raw(ladder(33, '- ', 2));
  });

  it('counts ordered items at their content columns', () => {
    // Two columns count a level, so deep ordered nesting falls back early (from
    // about 22 levels): the bound may be high, never low.
    structured(ladder(4, '1. ', 3));
    raw(ladder(33, '1. ', 3));
    structured('1.  Item.\n    1. Nested.\n\n' + note);
  });

  it('counts tab indentation by tab stops', () => {
    structured('-\tItem.\n\t- Nested.\n\n' + note);
    const tabs = Array.from({ length: 33 }, (_, level) => '\t'.repeat(level >> 1) + '  '.repeat(level & 1) + '- Item.');
    raw(tabs.join('\n') + '\n\n' + note);
  });

  it('counts lists inherited inside quotes', () => {
    structured('> - Item.\n>   - Nested.\n\n' + note);
    structured(ladder(31, '- ', 2, '> '));
    raw(ladder(32, '- ', 2, '> '));
  });

  it('keeps lazy continuation and indented code from adding depth', () => {
    structured('> - Item.\nlazy text\n>   - Nested.\n\n' + note);
    structured('- Item.\n\n          - literal code\n\n' + note);
  });

  it('bounds text the cleanup produces, not only the original', () => {
    // Each line is shallow until the comments between its markers are removed.
    const split = Array.from({ length: 33 }, () => '- <!-- c -->').join('') + 'Item.';
    expect(split.split('\n').length).toBe(1);
    raw(split + '\n\n' + note);
  });
});

it.each([
  ['pre<em>fix</em>ed.', 'emphasis', 'fix', 'prefixed.'],
  ['Text <i>important</i>.', 'emphasis', 'important', 'Text important.'],
  ['Text:<strong> important </strong>now.', 'strong', 'important', 'Text: important now.'],
  ['Text:<b> useful </b>now.', 'strong', 'useful', 'Text: useful now.'],
  ['Use <strong>a</strong><strong>b</strong>.', 'strong', 'ab', 'Use ab.'],
  ['Use <strong>a</strong><b>b</b><strong>c</strong>.', 'strong', 'abc', 'Use abc.'],
  ['Use <strong>a</strong><b></b><strong>b</strong>.', 'strong', 'ab', 'Use ab.'],
  ['pre<em>fix</em><i>ation</i>.', 'emphasis', 'fixation', 'prefixation.'],
  ['Use <em>quiet </em><i>focus</i>.', 'emphasis', 'quiet focus', 'Use quiet focus.'],
])('keeps visible text and valid emphasis for %s', (detail, kind, label, visible) => {
  for (const output of Object.values(reviewProviderText(detail, 'Title'))) {
    if (typeof output !== 'string') continue;
    const paragraph = fromMarkdown(output).children[0];
    expect(paragraph?.type).toBe('paragraph');
    if (paragraph?.type !== 'paragraph') throw new Error('Expected Markdown paragraph');
    const rendered = paragraph.children.map((node) => {
      if (node.type === 'text') return node.value;
      expect(node.type).toBe(kind);
      if (node.type !== 'emphasis' && node.type !== 'strong') throw new Error('Expected emphasis');
      expect(node.children).toMatchObject([{ type: 'text', value: label }]);
      return label;
    });
    expect(rendered.join('')).toBe(visible);
  }
});

it('keeps emphasis pairs separate when original text separates them', () => {
  const { full, rationale } = reviewProviderText('Use <strong>a</strong> <b>b</b>.', 'Title');
  for (const output of [full, rationale]) {
    expect(fromMarkdown(output).children[0]).toMatchObject({
      type: 'paragraph',
      children: [
        { type: 'text', value: 'Use ' },
        { type: 'strong', children: [{ type: 'text', value: 'a' }] },
        { type: 'text', value: ' ' },
        { type: 'strong', children: [{ type: 'text', value: 'b' }] },
        { type: 'text', value: '.' },
      ],
    });
  }
});

it.each([
  ['Use <code>--</code><code>force</code>.', '--force'],
  ['Use <code>--</code>' + '\x60force\x60.', '--force'],
  ['Use \x60--\x60<code>force</code>.', '--force'],
  ['Use \x60a\x60<code>&amp;</code>\x60b\x60.', 'a&b'],
  ['Use <code> -- </code><code>force </code>.', ' -- force '],
])('preserves contiguous visible and copyable code text for %s', (detail, code) => {
  const { full, rationale } = reviewProviderText(detail, 'Title');
  for (const output of [full, rationale]) {
    expect(fromMarkdown(output).children[0]).toMatchObject({
      type: 'paragraph',
      children: [
        { type: 'text', value: 'Use ' },
        { type: 'inlineCode', value: code },
        { type: 'text', value: '.' },
      ],
    });
  }
});

it('keeps comparison characters and backticks inside an HTML code pair', () => {
  const detail = 'Use <code>a < b and `x`</code>.';
  const { rationale, full } = reviewProviderText(detail, '');
  for (const output of [rationale, full]) {
    expect(fromMarkdown(output).children[0]).toMatchObject({
      type: 'paragraph',
      children: [{ value: 'Use ' }, { type: 'inlineCode', value: 'a < b and `x`' }, { value: '.' }],
    });
  }
});

it('drops an empty HTML code pair without inserting literal backticks', () => {
  expect(reviewProviderText('Use <code></code>.', '')).toMatchObject({ rationale: 'Use .', full: 'Use .' });
});

it('uses emphasis delimiters that do not reinterpret literal underscores', () => {
  const { rationale, full } = reviewProviderText('Use <em>a_ b</em>.', '');
  for (const output of [rationale, full]) {
    expect(fromMarkdown(output).children[0]).toMatchObject({
      type: 'paragraph',
      children: [{ value: 'Use ' }, { type: 'emphasis', children: [{ value: 'a_ b' }] }, { value: '.' }],
    });
  }
});

it('keeps paragraph separation when blank lines skip metadata parsing', () => {
  expect(reviewProviderText('First.\n \t\n\nSecond.', '')).toMatchObject({
    rationale: 'First.\n\nSecond.',
    full: 'First.\n\nSecond.',
  });
});

describe('findings CodeRabbit writes as one HTML list item', () => {
  // Synthetic finding matching the provider's paragraph, metadata and marker structure.
  const synthetic = `<li><div><strong>Describe the colour legend for the garden map.</strong></div>
<div><code>docs/garden-map.md</code>, lines <code>70</code> · <strong>Functional Correctness</strong> · <strong>Minor</strong> · <strong>Low value</strong></div>
<div>Without <code>GARDEN_MAP_LEGEND</code>, the map uses the default colour labels. The description can be unclear unless a suitable legend already exists.</div>
<div>Document where to find the colour legend. The preferred labels depend on the reader&apos;s selected map style.</div>
<!-- cr-comment:v1:0123456789abcdef01234567 --></li>`;

  it('shows the synthetic finding as ordinary paragraphs', () => {
    const title = 'Describe the colour legend for the garden map.';
    const value = reviewProviderText(synthetic, title);
    expect(value.literal).toBeUndefined();
    expect(value.full).toBe(value.rationale);
    expect(value.rationale.split('\n\n')).toEqual([
      '`docs/garden-map.md`, lines `70` · **Functional Correctness** · **Minor** · **Low value**',
      'Without `GARDEN_MAP_LEGEND`, the map uses the default colour labels. The description can be unclear unless a suitable legend already exists.',
      'Document where to find the colour legend. The preferred labels depend on the reader&apos;s selected map style.',
    ]);
  });

  it('keeps HTML the reviewer quoted as text, and its code blocks as code', () => {
    const source = [
      '<li><div>Render <code>&lt;div&gt;</code> &lt;script&gt; here, see <a href="guide.md#x">the guide</a>.</div>',
      '<pre><code class="language-diff">-&lt;li&gt;old&lt;/li&gt;',
      '+ if a &amp;&amp; b',
      '</code></pre>',
      '<div>After.</div>',
      '</li>',
    ].join('\n');
    const value = reviewProviderText(source, '');
    expect(value.full).toBe(
      'Render `<div>` &lt;script&gt; here, see [the guide](<guide.md#x>).\n\n```diff\n-<li>old</li>\n+ if a && b\n```\n\nAfter.',
    );
    expect(value.rationale).toBe('Render `<div>` &lt;script&gt; here, see [the guide](<guide.md#x>).\n\nAfter.');
  });

  it('keeps a list inside a list, and the outer list after it', () => {
    const source =
      '<li><div>Steps:</div>\n<ol>\n<li>One\n<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n</li>\n<li>Two</li>\n</ol>\n<div>End</div></li>';
    expect(reviewProviderText(source, '').full).toBe('Steps:\n\n1. One\n   - a\n   - b\n2. Two\n\nEnd');
  });

  it('keeps wrapped paragraphs beside their list marker and within their item', () => {
    const cases = [
      {
        source: '<li><div>Steps:</div><ul><li><div>One</div></li><li><div>Two</div></li></ul></li>',
        lines: ['- One', '- Two'],
      },
      {
        source:
          '<li><div>Steps:</div><ul><li><div>One</div>\n      <div>More</div></li><li><div>Two</div></li></ul></li>',
        lines: ['- One', '  More', '- Two'],
      },
      {
        source:
          '<li><div>Steps:</div><ol><li><div>One</div><ul><li><div>Inner</div><div>More</div></li></ul></li><li><div>Two</div></li></ol></li>',
        lines: ['1. One', '   - Inner', '     More', '2. Two'],
      },
    ];
    for (const test of cases) {
      const lines = reviewProviderText(test.source, '').full.split('\n');
      expect(lines.filter((line) => test.lines.includes(line))).toEqual(test.lines);
    }
  });

  it('shows HTML lists as lists', () => {
    // The shape of Hosted finding 4 on #237, 24 Dec 2026, shortened.
    const source = [
      '<li><div>Trigger:</div>',
      '<ul><li><code>a</code></li>',
      '<li>b</li></ul>',
      '<hr>',
      '<details>',
      '<summary>Step by step</summary><ol>',
      '<li>The route resolves <code>job:&lt;id&gt;</code>.</li>',
      '<li><strong>The client rejects it.</strong></li>',
      '</ol>',
      '<div>Expected</div>',
      '</details></li>',
    ].join('\n');
    expect(reviewProviderText(source, '').full).toBe(
      'Trigger:\n\n- `a`\n- b\n\nStep by step\n\n1. The route resolves `job:<id>`.\n2. **The client rejects it.**\n\nExpected',
    );
  });

  it('leaves the same tags alone in any other text', () => {
    const source = 'Wrap it in <div>one</div> and <li>two</li>.';
    expect(reviewProviderText(source, '').full).toBe(source);
  });
});

describe('provider wrapper literal preservation', () => {
  it.each(['', 'Tail'])('keeps nested paragraphs and following text inside their list item (%j)', (tail) => {
    const source = '<li><div>Steps:</div><ul><li><div>One<div>More</div>' + tail + '</div></li><li>Two</li></ul></li>';
    const output = reviewProviderText(source, '');
    for (const value of [output.full, output.rationale]) {
      expect(fromMarkdown(value).children).toMatchObject([
        { type: 'paragraph', children: [{ value: 'Steps:' }] },
        {
          type: 'list',
          ordered: false,
          children: [
            {
              type: 'listItem',
              children: [
                { type: 'paragraph', children: [{ value: 'One' }] },
                { type: 'paragraph', children: [{ value: 'More' }] },
                ...(tail ? [{ type: 'paragraph', children: [{ value: tail }] }] : []),
              ],
            },
            { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Two' }] }] },
          ],
        },
      ]);
    }
  });

  it('keeps a nested paragraph inside a child list under a numbered step', () => {
    const source =
      '<li><div>Steps:</div><ol><li><div>Outer</div><ul><li><div>Inner<div>More</div>Tail</div></li><li>Two</li></ul></li><li>Three</li></ol></li>';
    const output = reviewProviderText(source, '');
    for (const value of [output.full, output.rationale]) {
      expect(fromMarkdown(value).children).toMatchObject([
        { type: 'paragraph', children: [{ value: 'Steps:' }] },
        {
          type: 'list',
          ordered: true,
          children: [
            {
              type: 'listItem',
              children: [
                { type: 'paragraph', children: [{ value: 'Outer' }] },
                {
                  type: 'list',
                  ordered: false,
                  children: [
                    {
                      type: 'listItem',
                      children: [
                        { type: 'paragraph', children: [{ value: 'Inner' }] },
                        { type: 'paragraph', children: [{ value: 'More' }] },
                        { type: 'paragraph', children: [{ value: 'Tail' }] },
                      ],
                    },
                    { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Two' }] }] },
                  ],
                },
              ],
            },
            { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Three' }] }] },
          ],
        },
      ]);
    }
  });

  it('keeps inline Markdown code in a provider list paragraph', () => {
    const detail = '<li><div>Use `<div>` rather than `<li>`.</div></li>';
    expect(reviewProviderText(detail, '').full).toBe('Use `<div>` rather than `<li>`.');
    expect(reviewProviderText(detail, '').rationale).toBe('Use `<div>` rather than `<li>`.');
  });
  it('keeps tilde-fenced literal markup in a provider list paragraph', () => {
    const example = '~~~html\n<div>Heading</div>\n~~~';
    const detail = '<li><div>Example:</div>\n\n' + example + '\n\n<div>Follow up.</div></li>';
    const output = reviewProviderText(detail, '');
    expect(output.full).toContain(example);
    expect(output.full).toContain('Follow up.');
    expect(output.rationale).not.toContain('<div>Heading</div>');
    expect(output.rationale).toContain('Follow up.');
  });
  it('does not mistake a leading indented code block for a provider wrapper', () => {
    const detail = '    <li><div>Item</div></li>';
    expect(reviewProviderText(detail, '').full).toBe(detail);
  });
  it('keeps a literal closing tag at the end of an unfinished fence', () => {
    const example = '~~~html\n<div>Heading</div>\n</li>';
    const result = reviewProviderText('<li><div>Example:</div>\n\n' + example, '');
    expect(result.full).toContain(example);
  });
});

describe('HTML finding wrapper presentation', () => {
  it('reads list tags after any run of whitespace, also between two tags', () => {
    for (const gap of ['', ' ', '\n\t ', ' '.repeat(2_000)]) {
      const list = ['<ul>', '<li>One</li>', '<li>Two</li>', '</ul>'].join(gap);
      const output = reviewProviderText('<li><div>Steps</div>' + gap + list + gap + '</li>', '');
      expect(output.full).toBe('Steps\n\n- One\n- Two');
    }
  });
  it.each(['div', 'ol', 'ul', 'li', 'hr'])('retains escaped literal %s tags in a wrapper', (tag) => {
    const literal = 'Use \\' + '<' + tag + '>one\\</' + tag + '>.';
    const output = reviewProviderText('<li><div>' + literal + '</div></li>', '');
    expect(output.full).toBe(literal);
    expect(output.rationale).toBe(literal);
  });
  it('unwraps real paragraph markup after an escaped backslash', () => {
    const output = reviewProviderText('<li><div>One \\\\<div>Two</div></div></li>', '');
    expect(output.full).toContain('Two');
    expect(output.full).not.toContain('<div>');
  });
  it.each(['a]b', '[guide]', 'a*b_c', 'a\\b', 'a' + String.fromCharCode(96) + 'b'])(
    'keeps a single literal link label: %s',
    (label) => {
      const detail = '<li><div>See <a href="guide.md">' + label + '</a>.</div></li>';
      const output = reviewProviderText(detail, '');
      for (const text of [output.full, output.rationale]) {
        expect(fromMarkdown(text).children[0]).toMatchObject({
          type: 'paragraph',
          children: [
            { type: 'text', value: 'See ' },
            { type: 'link', url: 'guide.md', children: [{ type: 'text', value: label }] },
            { type: 'text', value: '.' },
          ],
        });
      }
    },
  );
  it('keeps a fenced example and following step in its nested ordered list', () => {
    const detail =
      '<li><div>Steps:</div><ul><li>Outer<ol><li>First<pre><code class="language-text">line one\n  line two</code></pre></li><li>Second</li></ol></li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(fromMarkdown(output.full).children).toMatchObject([
      { type: 'paragraph' },
      {
        type: 'list',
        ordered: false,
        children: [
          {
            type: 'listItem',
            children: [
              { type: 'paragraph', children: [{ value: 'Outer' }] },
              {
                type: 'list',
                ordered: true,
                children: [
                  {
                    type: 'listItem',
                    children: [
                      { type: 'paragraph', children: [{ value: 'First' }] },
                      { type: 'code', lang: 'text', value: 'line one\n  line two' },
                    ],
                  },
                  { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Second' }] }] },
                ],
              },
            ],
          },
        ],
      },
    ]);
    expect(output.rationale).not.toContain('line one');
    expect(output.rationale).toContain('Second');
  });
});

describe('HTML finding parent list continuation', () => {
  it.each([
    ['ul', 'ol', 'Tail'],
    ['ol', 'ul', 'Tail'],
    ['ul', 'ul', '\n  Tail'],
    ['ol', 'ol', ' Tail'],
    ['ul', 'ol', '<div>Tail</div>'],
  ])('retains parent text after %s/%s with %j', (outer, inner, tail) => {
    const detail =
      '<li><div>Steps:</div><' +
      outer +
      '><li>Outer<' +
      inner +
      '><li>First</li><li>Second</li></' +
      inner +
      '>' +
      tail +
      '</li><li>Another</li></' +
      outer +
      '></li>';
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) {
      expect(fromMarkdown(value).children).toMatchObject([
        { type: 'paragraph', children: [{ value: 'Steps:' }] },
        {
          type: 'list',
          ordered: outer === 'ol',
          children: [
            {
              type: 'listItem',
              children: [
                { type: 'paragraph', children: [{ value: 'Outer' }] },
                {
                  type: 'list',
                  ordered: inner === 'ol',
                  children: [
                    { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'First' }] }] },
                    { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Second' }] }] },
                  ],
                },
                { type: 'paragraph', children: [{ value: 'Tail' }] },
              ],
            },
            { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Another' }] }] },
          ],
        },
      ]);
    }
  });
  it('keeps adjacent child lists as siblings with their own content', () => {
    const detail =
      '<li><div>Steps:</div><ul><li>Outer<ol><li>First</li></ol><ul><li>Second</li></ul></li><li>Another</li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(fromMarkdown(output.full).children).toMatchObject([
      { type: 'paragraph' },
      {
        type: 'list',
        ordered: false,
        children: [
          {
            type: 'listItem',
            children: [
              { type: 'paragraph', children: [{ value: 'Outer' }] },
              {
                type: 'list',
                ordered: true,
                children: [{ type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'First' }] }] }],
              },
              {
                type: 'list',
                ordered: false,
                children: [{ type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Second' }] }] }],
              },
            ],
          },
          { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Another' }] }] },
        ],
      },
    ]);
  });
});

describe('HTML finding block boundaries in list items', () => {
  it.each(['', '<div>', '<div><div>'])('retains a first-content code block under its marker (%j)', (wrappers) => {
    const closes = '</div>'.repeat(wrappers.length / '<div>'.length);
    const detail =
      '<li><div>Steps:</div><ul><li>' + wrappers + '<pre><code>x</code></pre>' + closes + '</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      { type: 'paragraph', children: [{ value: 'Steps:' }] },
      {
        type: 'list',
        ordered: false,
        children: [{ type: 'listItem', children: [{ type: 'code', value: 'x' }] }],
      },
    ]);
  });

  it.each(['<pre><code>x</code></pre>', '</div>'])('keeps text after a block in the same item (%j)', (block) => {
    const isCode = block.startsWith('<pre>');
    const detail =
      '<li><div>Steps:</div><ul><li>' + (isCode ? '' : '<div>') + 'One' + block + 'Tail</li><li>Two</li></ul></li>';
    const output = reviewProviderText(detail, '');
    const expected = (code: boolean) => [
      { type: 'paragraph', children: [{ value: 'Steps:' }] },
      {
        type: 'list',
        ordered: false,
        children: [
          {
            type: 'listItem',
            children: [
              { type: 'paragraph', children: [{ value: 'One' }] },
              ...(code ? [{ type: 'code', value: 'x' }] : []),
              { type: 'paragraph', children: [{ value: 'Tail' }] },
            ],
          },
          { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Two' }] }] },
        ],
      },
    ];
    expect(fromMarkdown(output.full).children).toMatchObject(expected(isCode));
    expect(fromMarkdown(output.rationale).children).toMatchObject(expected(false));
  });

  it.each(['ol', 'ul'])('keeps three adjacent %s child lists distinct', (tag) => {
    const child = (word: string) => `<${tag}><li>${word}</li></${tag}>`;
    const detail =
      '<li><div>Steps:</div><ul><li>Outer' +
      child('First') +
      child('Second') +
      child('Third') +
      '</li><li>Another</li></ul></li>';
    const expected = [
      { type: 'paragraph', children: [{ value: 'Steps:' }] },
      {
        type: 'list',
        ordered: false,
        children: [
          {
            type: 'listItem',
            children: [
              { type: 'paragraph', children: [{ value: 'Outer' }] },
              ...['First', 'Second', 'Third'].map((word) => ({
                type: 'list',
                ordered: tag === 'ol',
                ...(tag === 'ol' ? { start: 1 } : {}),
                children: [{ type: 'listItem', children: [{ type: 'paragraph', children: [{ value: word }] }] }],
              })),
            ],
          },
          { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Another' }] }] },
        ],
      },
    ];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });
});

describe('HTML finding top-level list boundaries', () => {
  it.each(['ol', 'ul'])('keeps three adjacent %s lists distinct', (tag) => {
    const list = (word: string) => `<${tag}><li>${word}</li></${tag}>`;
    const detail = '<li><div>Steps:</div>' + list('First') + list('Second') + list('Third') + '</li>';
    const expected = [
      { type: 'paragraph', children: [{ value: 'Steps:' }] },
      ...['First', 'Second', 'Third'].map((word) => ({
        type: 'list',
        ordered: tag === 'ol',
        ...(tag === 'ol' ? { start: 1 } : {}),
        children: [{ type: 'listItem', children: [{ type: 'paragraph', children: [{ value: word }] }] }],
      })),
    ];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('preserves a paragraph between two top-level lists', () => {
    const detail = '<li><div>Steps:</div><ol><li>First</li></ol><div>Between</div><ol><li>Second</li></ol></li>';
    const expected = [
      { type: 'paragraph', children: [{ value: 'Steps:' }] },
      {
        type: 'list',
        ordered: true,
        start: 1,
        children: [{ type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'First' }] }] }],
      },
      { type: 'paragraph', children: [{ value: 'Between' }] },
      {
        type: 'list',
        ordered: true,
        start: 1,
        children: [{ type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Second' }] }] }],
      },
    ];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });
});

describe('HTML finding Markdown block layout', () => {
  const fence = '\n\n```text\n  x\ny\n```\n\n';
  const prose = (value: string) => ({ type: 'paragraph', children: [{ value }] });
  const code = { type: 'code', lang: 'text', value: '  x\ny' };
  const item = (...children: unknown[]) => ({ type: 'listItem', children });
  const list = (ordered: boolean, ...children: unknown[]) => ({ type: 'list', ordered, children });

  it('keeps a preserved Markdown block and following plain paragraphs inside the same item', () => {
    const detail = '<li><div>Steps:</div><ul><li>First' + fence + 'Tail\n\nMore</li><li>Second</li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(fromMarkdown(output.full).children).toMatchObject([
      prose('Steps:'),
      list(false, item(prose('First'), code, prose('Tail'), prose('More')), item(prose('Second'))),
    ]);
    expect(fromMarkdown(output.rationale).children).toMatchObject([
      prose('Steps:'),
      list(false, item(prose('First'), prose('Tail'), prose('More')), item(prose('Second'))),
    ]);
  });

  it('keeps Markdown blocks and plain continuations in an ordered nested item', () => {
    const detail =
      '<li><div>Steps:</div><ul><li>Outer<ol><li>First' +
      fence +
      'Tail</li><li>Second</li></ol></li><li>Another</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      prose('Steps:'),
      list(
        false,
        item(prose('Outer'), list(true, item(prose('First'), code, prose('Tail')), item(prose('Second')))),
        item(prose('Another')),
      ),
    ]);
  });

  it('keeps a Markdown block as the first content of a list item', () => {
    const detail = '<li><div>Steps:</div><ul><li>' + fence + 'Tail</li><li>Second</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      prose('Steps:'),
      list(false, item(code, prose('Tail')), item(prose('Second'))),
    ]);
  });

  it('leaves a top-level Markdown block outside an HTML list', () => {
    const detail = '<li><div>Steps:</div>' + fence + '<ul><li>First</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      prose('Steps:'),
      code,
      list(false, item(prose('First'))),
    ]);
  });

  it('keeps an inline triple-backtick code span unchanged', () => {
    const detail = '<li><div>Steps:</div><ul><li>Before ```word``` after</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      prose('Steps:'),
      list(
        false,
        item({
          type: 'paragraph',
          children: [{ value: 'Before ' }, { type: 'inlineCode', value: 'word' }, { value: ' after' }],
        }),
      ),
    ]);
  });
});

describe('HTML finding layout from parsed blocks', () => {
  const tilde = '\n\n~~~text\n  x\ny\n~~~\n\n';
  const ticks = '\n\n```text\n  x\ny\n```\n\n';
  const prose = (value: string) => ({ type: 'paragraph', children: [{ value }] });
  const code = { type: 'code', lang: 'text', value: '  x\ny' };
  const item = (...children: unknown[]) => ({ type: 'listItem', children });
  const list = (ordered: boolean, ...children: unknown[]) => ({ type: 'list', ordered, children });
  const steps = prose('Steps:');

  it.each(['', '\n\n'])('keeps plain paragraph continuations inside their item (%j)', (before) => {
    const detail = '<li><div>Steps:</div><ul><li>' + before + 'First\n\nTail\n\nMore</li><li>Second</li></ul></li>';
    const output = reviewProviderText(detail, '');
    const expected = [steps, list(false, item(prose('First'), prose('Tail'), prose('More')), item(prose('Second')))];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('keeps plain paragraph continuations in a nested ordered list', () => {
    const detail =
      '<li><div>Steps:</div><ul><li>Outer<ol><li>First\n\nTail</li><li>Second</li></ol></li><li>Another</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      steps,
      list(
        false,
        item(prose('Outer'), list(true, item(prose('First'), prose('Tail')), item(prose('Second')))),
        item(prose('Another')),
      ),
    ]);
  });

  it('keeps a tilde-fenced code block in a nested list item with its following paragraph', () => {
    const detail =
      '<li><div>Steps:</div><ul><li>Outer<ol><li>First' +
      tilde +
      'Tail</li><li>Second</li></ol></li><li>Another</li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(fromMarkdown(output.full).children).toMatchObject([
      steps,
      list(
        false,
        item(prose('Outer'), list(true, item(prose('First'), code, prose('Tail')), item(prose('Second')))),
        item(prose('Another')),
      ),
    ]);
    expect(fromMarkdown(output.rationale).children).toMatchObject([
      steps,
      list(
        false,
        item(prose('Outer'), list(true, item(prose('First'), prose('Tail')), item(prose('Second')))),
        item(prose('Another')),
      ),
    ]);
  });

  it.each([tilde, ticks])('keeps mixed code and paragraph blocks in one item, whichever fence comes first', (first) => {
    const second = first === tilde ? ticks : tilde;
    const detail =
      '<li><div>Steps:</div><ul><li>First' + first + 'Middle' + second + 'Tail</li><li>Another</li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(fromMarkdown(output.full).children).toMatchObject([
      steps,
      list(false, item(prose('First'), code, prose('Middle'), code, prose('Tail')), item(prose('Another'))),
    ]);
    expect(fromMarkdown(output.rationale).children).toMatchObject([
      steps,
      list(false, item(prose('First'), prose('Middle'), prose('Tail')), item(prose('Another'))),
    ]);
  });

  it.each([tilde, ticks])('keeps first-content mixed fences nested in the full view', (first) => {
    const second = first === tilde ? ticks : tilde;
    const detail = '<li><div>Steps:</div><ul><li>' + first + 'Middle' + second + 'Tail</li><li>Another</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      steps,
      list(false, item(code, prose('Middle'), code, prose('Tail')), item(prose('Another'))),
    ]);
  });

  it('leaves a top-level tilde fence outside the HTML list', () => {
    const detail = '<li><div>Steps:</div>' + tilde + '<ul><li>First</li></ul></li>';
    expect(fromMarkdown(reviewProviderText(detail, '').full).children).toMatchObject([
      steps,
      code,
      list(false, item(prose('First'))),
    ]);
  });
});

describe('HTML finding heading layout', () => {
  const prose = (value: string) => ({ type: 'paragraph', children: [{ value }] });
  const heading = (depth: number, value: string) => ({ type: 'heading', depth, children: [{ value }] });
  const item = (...children: unknown[]) => ({ type: 'listItem', children });
  const list = (ordered: boolean, ...children: unknown[]) => ({ type: 'list', ordered, children });
  const steps = prose('Steps:');

  it.each([
    ['# Heading', 1, 'Heading'],
    ['Heading\n=======', 1, 'Heading'],
    ['Heading\nMore heading\n------------', 2, 'Heading\nMore heading'],
  ] as const)('keeps an ordinary Markdown heading within the same list item (%j)', (block, depth, label) => {
    const detail = '<li><div>Steps:</div><ul><li>First\n\n' + block + '\n\nTail</li><li>Second</li></ul></li>';
    const expected = [
      steps,
      list(false, item(prose('First'), heading(depth, label), prose('Tail')), item(prose('Second'))),
    ];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('keeps a heading in the nested ordered item where it belongs', () => {
    const detail =
      '<li><div>Steps:</div><ul><li>Outer<ol><li>First\n\n## Heading\n\nTail</li><li>Second</li></ol></li><li>Another</li></ul></li>';
    const expected = [
      steps,
      list(
        false,
        item(
          prose('Outer'),
          list(true, item(prose('First'), heading(2, 'Heading'), prose('Tail')), item(prose('Second'))),
        ),
        item(prose('Another')),
      ),
    ];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it.each(['# Heading', 'Heading\n======='])('keeps a heading as the first content of an item (%j)', (block) => {
    const detail = '<li><div>Steps:</div><ul><li>\n\n' + block + '\n\nTail</li><li>Second</li></ul></li>';
    const expected = [steps, list(false, item(heading(1, 'Heading'), prose('Tail')), item(prose('Second')))];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('does not nest a top-level heading outside the HTML list', () => {
    const detail = '<li><div>Steps:</div><ul><li>First</li></ul>\n\n# Outside\n\nTail</li>';
    const expected = [steps, list(false, item(prose('First'))), heading(1, 'Outside'), prose('Tail')];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('keeps ordinary heading-like code content unchanged', () => {
    const detail = '<li><div>Steps:</div><ul><li>First\n\n~~~text\n# Heading\n~~~\n\nTail</li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(fromMarkdown(output.full).children).toMatchObject([
      steps,
      list(false, item(prose('First'), { type: 'code', value: '# Heading' }, prose('Tail'))),
    ]);
  });
});

describe('code beside list tags in an HTML finding', () => {
  const code = (value: string) => {
    const found: { value: string; path: string }[] = [];
    const visit = (node: Nodes, path: string) => {
      if (node.type === 'code') found.push({ value: node.value, path });
      if ('children' in node) for (const child of node.children) visit(child, `${path}/${node.type}`);
    };
    visit(fromMarkdown(value), '');
    return found;
  };
  const inItem = '/root/list/listItem';

  it('reads the list after a longer fence that holds a shorter one', () => {
    const detail =
      '<li><div>Example:</div>\n\n````text\n```\n````\n\n<ul><li>After</li></ul>\n\n```text\nx\n```\n</li>';
    const output = reviewProviderText(detail, '');
    expect(output.full).toBe('Example:\n\n````text\n```\n````\n\n- After\n\n```text\nx\n```');
    expect(output.rationale).toBe('Example:\n\n- After');
  });

  it.each([
    ['first in an item', '<ul><li>\n\n    x\n\n</li></ul>', 'x', inItem, ''],
    ['several lines first', '<ol><li>\n\n    x\n\n      y\n\nafter</li></ol>', 'x\n\n  y', inItem, '1. after'],
    ['after text', '<ul><li>Text\n\n    x\n\nafter</li></ul>', 'x', inItem, '- Text\n\n  after'],
    ['indented with a tab', '<ol><li>Text\n\n\tx\n</li></ol>', 'x', inItem, '1. Text'],
    ['after a wrapper', '<ul><li><div>\n\n    x\n\nafter</div></li></ul>', 'x', inItem, '- after'],
    ['after a nested list', '<ul><li>a<ul><li>b</li></ul>\n\n    x\n\nc</li></ul>', 'x', inItem, '- a\n  - b\n\n  c'],
    ['after a whole list', '<ul><li>a</li></ul>\n\n    x\n\nend', 'x', '/root', '- a\n\nend'],
    ['holding list tags', '<ul><li>\n\n    <li>x</li>\n\nafter</li></ul>', '<li>x</li>', inItem, '- after'],
  ])('keeps indented code %s', (_name, list, value, path, rationale) => {
    const output = reviewProviderText(`<li><div>Steps:</div>${list}</li>`, '');
    expect(code(output.full)).toEqual([{ value, path }]);
    expect(output.rationale).toBe(`Steps:\n\n${rationale}`.trim());
  });

  it.each([
    ['- ```\n  x\n  ```\n\n  after\n- b', '- after\n- b'],
    ['-\n  ```\n  x\n  ```\n\n  after\n\n  more', '- after\n\n  more'],
    ['-     x\n\n  after', '- after'],
    ['1. ```\n   x\n   ```\n\n   ```\n   y\n   ```\n\n   after', '1. after'],
    ['- a\n  - ```\n    x\n    ```\n\n    after', '- a\n  - after'],
    ['- ```\n  x\n  ```', ''],
  ])('keeps the rest of an item in it when the rationale omits its first code (%j)', (detail, rationale) => {
    const output = reviewProviderText(detail, '');
    expect(output.full).toBe(detail);
    expect(output.rationale).toBe(rationale);
  });

  it.each([
    ['\n\n  after\n- b', '- after\n- b'],
    ['\n\n  ```\n  y\n  ```\n\n  after', '- after'],
    ['', ''],
  ])('removes a technical disclosure that follows the first code (%j)', (rest, rationale) => {
    const disclosure = '<details>\n  <summary>Tools</summary>\n  diagnostic output\n  </details>';
    const detail = `- \`\`\`\n  x\n  \`\`\`\n\n  ${disclosure}${rest}`;
    expect(reviewProviderText(detail, '').rationale).toBe(rationale);
  });
});

describe('HTML finding ordinary Markdown list layout', () => {
  const prose = (value: string) => ({
    type: 'paragraph',
    children: [{ value }],
  });
  const item = (...children: unknown[]) => ({ type: 'listItem', children });
  const list = (ordered: boolean, ...children: unknown[]) => ({
    type: 'list',
    ordered,
    children,
  });
  const steps = prose('Steps:');

  it.each([
    ['- Child\n- Second child', false],
    ['1. Child\n2. Second child', true],
  ] as const)('keeps a Markdown child list and following paragraph in their HTML item (%j)', (child, ordered) => {
    const detail = '<li><div>Steps:</div><ul><li>Parent\n\n' + child + '\n\nTail</li><li>Next</li></ul></li>';
    const expected = [
      steps,
      list(
        false,
        item(prose('Parent'), list(ordered, item(prose('Child')), item(prose('Second child'))), prose('Tail')),
        item(prose('Next')),
      ),
    ];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('retains relative Markdown nesting inside an HTML ordered child item', () => {
    const detail =
      '<li><div>Steps:</div><ul><li>Outer<ol><li>Parent\n\n- Child\n  - Grandchild\n\nTail</li><li>Next</li></ol></li><li>Another</li></ul></li>';
    const expected = [
      steps,
      list(
        false,
        item(
          prose('Outer'),
          list(
            true,
            item(
              prose('Parent'),
              list(false, item(prose('Child'), list(false, item(prose('Grandchild'))))),
              prose('Tail'),
            ),
            item(prose('Next')),
          ),
        ),
        item(prose('Another')),
      ),
    ];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('leaves a Markdown list outside the HTML list at the top level', () => {
    const detail = '<li><div>Steps:</div><ul><li>First</li></ul>\n\n1. Outside\n\nTail</li>';
    const expected = [steps, list(false, item(prose('First'))), list(true, item(prose('Outside'))), prose('Tail')];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });
});

describe('HTML finding structure', () => {
  // Each block with the list items around it, so layout can't move one unseen.
  const shape = (value: string) => {
    const found: string[] = [];
    const visit = (node: Nodes, path: string) => {
      if (node.type === 'paragraph' || node.type === 'heading' || node.type === 'code')
        found.push(
          `${path} ${node.type}: ${value.slice(node.position!.start.offset, node.position!.end.offset)}`.trim(),
        );
      else if ('children' in node)
        node.children.forEach((child, index) => visit(child, node.type === 'list' ? `${path}/${index}` : path));
    };
    visit(fromMarkdown(value), '');
    return found;
  };

  it('does not start a code block at an opener quoted in inline code', () => {
    const output = reviewProviderText(
      '<li><div>Use `<pre><code>` as the opener.</div><pre><code>x</code></pre><ul><li>After</li></ul></li>',
      '',
    );
    expect(output.full).toBe('Use `<pre><code>` as the opener.\n\n```\nx\n```\n\n- After');
    expect(output.rationale).toBe('Use `<pre><code>` as the opener.\n\n- After');
  });

  it.each([
    [
      'lists touching across a wrapper',
      '<ul><li>a</li></ul><div><ul><li>b</li></ul></div>',
      ['/0 paragraph: a', '/0 paragraph: b'],
    ],
    [
      'a child after an empty one',
      '<ul><li>a<ul><li></li><li>b</li></ul></li></ul>',
      ['/0 paragraph: a', '/0/0 paragraph: b'],
    ],
    ['p tags', '<ul><li><p>a</p><p>b</p></li></ul>', ['/0 paragraph: a', '/0 paragraph: b']],
    [
      'a disclosure in an item',
      '<ul><li>a<details><summary>More</summary>b</details>c</li></ul>',
      ['/0 paragraph: a', '/0 paragraph: More', '/0 paragraph: b', '/0 paragraph: c'],
    ],
    ['an unclosed item', '<ul><li>a<li>b<ul><li>c', ['/0 paragraph: a', '/1 paragraph: b', '/1/0 paragraph: c']],
  ])('keeps the place of %s', (_name, body, expected) => {
    const output = reviewProviderText(`<li><div>Steps:</div>${body}</li>`, '');
    for (const value of [output.full, output.rationale]) expect(shape(value).slice(1)).toEqual(expected);
  });

  it.each([
    'See [guide](guide.md "Use <div>").',
    "See [guide](guide.md 'Use <li>').",
    'See ![guide](guide.png "Use <hr>").',
    'See [guide][1].\n\n[1]: guide.md "Use </li>"',
  ])('leaves a tag in a Markdown link alone (%j)', (link) => {
    const output = reviewProviderText(`<li><div>${link}\n\n</div><ul><li>After</li></ul></li>`, '');
    for (const value of [output.full, output.rationale]) expect(value).toBe(`${link}\n\n- After`);
  });

  it('reads the tags after HTML code that holds one backtick', () => {
    const output = reviewProviderText(
      '<li><div>Use:</div><pre><code>a ` b</code></pre><ul><li>One `x`</li><li>Two</li></ul></li>',
      '',
    );
    expect(output.rationale).toBe('Use:\n\n- One `x`\n- Two');
  });

  it('keeps the rest of an item when the rationale empties the list that began it', () => {
    const code = '<pre><code>x</code></pre>';
    const detail = `<li><div>Steps:</div><ul><li><ul><li>${code}</li></ul>after</li><li>b<ul><li>${code}</li></ul></li></ul></li>`;
    expect(reviewProviderText(detail, '').rationale).toBe('Steps:\n\n- after\n- b');
  });
});

describe('HTML finding literal punctuation and empty list layout', () => {
  it.each(['!', '\\!'])('keeps literal punctuation before a generated link (%j)', (prefix) => {
    const detail = '<li><div>' + prefix + '<a href="guide.md">Guide</a></div></li>';
    const output = reviewProviderText(detail, '');
    const expected = [
      {
        type: 'paragraph',
        children: [
          { type: 'text', value: '!' },
          { type: 'link', url: 'guide.md', children: [{ type: 'text', value: 'Guide' }] },
        ],
      },
    ];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('does not let an empty child list move its parent text outside the item', () => {
    const detail = '<li><div>Steps:</div><ul><li><ul></ul>After</li><li>Next</li></ul></li>';
    const output = reviewProviderText(detail, '');
    const expected = [
      { type: 'paragraph', children: [{ value: 'Steps:' }] },
      {
        type: 'list',
        ordered: false,
        children: [
          { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'After' }] }] },
          { type: 'listItem', children: [{ type: 'paragraph', children: [{ value: 'Next' }] }] },
        ],
      },
    ];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });
});

describe('HTML finding thematic breaks and ordinary adjacent list boundaries', () => {
  const prose = (value: string) => ({ type: 'paragraph', children: [{ value }] });
  const item = (...children: unknown[]) => ({ type: 'listItem', children });
  const list = (ordered: boolean, ...children: unknown[]) => ({ type: 'list', ordered, children });
  const steps = prose('Steps:');

  it.each([
    ['<ul class="steps"><li>One</li><li>Two</li></ul>', false],
    ["<ol class='steps'><li class='first'>One</li><li>Two</li></ol>", true],
    ['<ul><li class="first">One</li><li class="second">Two</li></ul>', false],
  ] as const)('keeps both items of an attributed list (%j)', (body, ordered) => {
    const output = reviewProviderText('<li><div>Steps:</div>' + body + '</li>', '');
    const expected = [steps, list(ordered, item(prose('One')), item(prose('Two')))];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it.each([
    '<ul class="steps"><li>One</li><li>Two</li></ul><!-- marker -->',
    '<!-- note --><ul class="steps"><li>O<!-- note -->ne</li><li>Two</li></ul>',
  ])('uses the list positions after comment removal (%j)', (body) => {
    const output = reviewProviderText('<li><div>Steps:</div>' + body + '</li>', '');
    const expected = [steps, list(false, item(prose('One')), item(prose('Two')))];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  const tools = '<details><summary>Tools</summary>hidden</details>';
  it.each(['ul', 'ol'])('keeps the item after omitting its leading disclosure (%s)', (tag) => {
    const detail = `<li><div>Steps:</div><${tag}><li>${tools}Tail</li><li>Next</li></${tag}></li>`;
    const output = reviewProviderText(detail, '');
    const expected = [steps, list(tag === 'ol', item(prose('Tail')), item(prose('Next')))];
    expect(fromMarkdown(output.rationale).children).toMatchObject(expected);
    expect(output.full).toContain('hidden');
    expect(output.full).toContain('Tail');
  });

  it('restores each surviving marker at its new position after earlier edits', () => {
    const detail = `<li><div><strong>Steps</strong></div><ul><li>${tools}One</li><li>${tools}Two</li></ul></li>`;
    const expected = list(false, item(prose('One')), item(prose('Two')));
    expect(fromMarkdown(reviewProviderText(detail, '').rationale).children.at(-1)).toMatchObject(expected);
  });

  it('keeps the old technical section boundary after an omitted disclosure', () => {
    const detail = `<li><div>Steps:</div><ul><li>${tools}Tools</li><li>Next</li></ul></li>`;
    expect(reviewProviderText(detail, '').rationale).toBe('Steps:');
  });

  it('leaves an omitted title out when it follows the disclosure', () => {
    const output = reviewProviderText(`- ${tools}Tail\n- Next`, 'Tail');
    expect(output.rationale).toBe('- Next');
  });

  it('keeps an inline code item and its sibling inside an attributed list', () => {
    const detail = '<li><div>Steps:</div><ul class="steps"><li><code>a</code></li><li>b</li></ul></li>';
    const output = reviewProviderText(detail, '');
    const code = { type: 'paragraph', children: [{ type: 'inlineCode', value: 'a' }] };
    const expected = [steps, list(false, item(code), item(prose('b')))];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it.each([
    '<ol start="7"><li>One</li><li>Two</li></ol>',
    '<ol reversed><li>One</li><li>Two</li></ol>',
    '<ol><li value="7">One</li><li>Two</li></ol>',
  ])('keeps explicit numbering with the entire list (%j)', (body) => {
    const output = reviewProviderText('<li><div>Steps:</div>' + body + '</li>', '');
    for (const value of [output.full, output.rationale]) expect(value).toBe('Steps:\n\n' + body);
  });

  it('keeps custom numbering local to its own list', () => {
    const numbered = '<ol reversed><li>Three</li><li>Two</li></ol>';
    const ordinary = '<ul class="steps"><li>One</li><li>Two</li></ul>';
    const output = reviewProviderText(`<li><div>Steps:</div>${ordinary}${numbered}${ordinary}</li>`, '');
    const expected = `Steps:\n\n- One\n- Two\n\n${numbered}\n\n- One\n- Two`;
    expect(output).toEqual({ full: expected, rationale: expected });
  });

  it('uses the parsed opener through a quoted greater-than sign and omits the repeated title', () => {
    const detail = '<li><div>Steps:</div><ul title="Two > one"><li>One</li><li>Two</li></ul></li>';
    const expected = '- One\n- Two';
    expect(reviewProviderText(detail, 'Steps:')).toEqual({ full: expected, rationale: expected });
  });

  it.each(['`<ul class="steps">`', '\\<ul class="steps">'])('leaves the example %j intact', (example) => {
    const output = reviewProviderText('<li><div>Use ' + example + ' here.</div></li>', '');
    for (const value of [output.full, output.rationale]) expect(value).toBe('Use ' + example + ' here.');
  });

  it('keeps technical section boundaries in an attributed list', () => {
    const detail = '<li><div>Steps:</div><ul class="steps"><li>One</li><li>Tools</li><li>Two</li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(output.rationale).toContain('One');
    expect(output.rationale).not.toContain('Tools');
    expect(output.rationale).not.toContain('Two');
    expect(output.full).toContain('Tools');
    expect(output.full).toContain('Two');
  });

  it('still omits a technical disclosure in the rationale and keeps the surrounding prose', () => {
    const detail =
      '<li><div>Steps:</div><ul class="steps"><li>One</li><li><details><summary>Tools</summary>Notes</details></li><li>Two</li></ul></li>';
    const output = reviewProviderText(detail, '');
    expect(output.rationale).not.toContain('Tools');
    expect(output.rationale).not.toContain('Notes');
    expect(output.full).toContain('Tools');
    expect(output.full).toContain('Notes');
    for (const value of [output.full, output.rationale]) {
      expect(value).toContain('One');
      expect(value).toContain('Two');
    }
  });

  it.each(['---', '***', '___'])('keeps a leading thematic break inside its HTML item (%j)', (mark) => {
    const detail = '<li><div>Steps:</div><ul><li>' + mark + '\n\nTail</li><li>Next</li></ul></li>';
    const expected = [steps, list(false, item({ type: 'thematicBreak' }, prose('Tail')), item(prose('Next')))];
    const output = reviewProviderText(detail, '');
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it.each([
    ['<ol><li>First</li></ol>\n\n1. Outside', true],
    ['<ul><li>First</li></ul>\n\n- Outside', false],
    ['1. First\n\n<ol><li>Outside</li></ol>', true],
    ['- First\n\n<ul><li>Outside</li></ul>', false],
  ] as const)('keeps an HTML list distinct from adjacent Markdown (%j)', (body, ordered) => {
    const output = reviewProviderText('<li><div>Steps:</div>' + body + '</li>', '');
    const expected = [steps, list(ordered, item(prose('First'))), list(ordered, item(prose('Outside')))];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it.each([
    ['.', ')'],
    [')', '.'],
  ])('keeps an HTML ordered list between different Markdown markers (%s and %s)', (before, after) => {
    const body = `3${before} First\n\n<ol><li>Middle</li></ol>\n\n7${after} Last`;
    const output = reviewProviderText('<li><div>Steps:</div>' + body + '</li>', '');
    const expected = [
      steps,
      { ...list(true, item(prose('First'))), start: 3 },
      { ...list(true, item(prose('Middle'))), start: 1 },
      { type: 'thematicBreak' },
      { ...list(true, item(prose('Last'))), start: 7 },
    ];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });

  it('keeps the same ordered-list boundary inside an HTML list item', () => {
    const body = '<ul><li>Parent\n\n1. First\n\n<ol><li>Middle</li></ol>\n\n7) Last</li><li>Next</li></ul>';
    const output = reviewProviderText('<li><div>Steps:</div>' + body + '</li>', '');
    const expected = [
      steps,
      list(
        false,
        item(
          prose('Parent'),
          { ...list(true, item(prose('First'))), start: 1 },
          { ...list(true, item(prose('Middle'))), start: 1 },
          { type: 'thematicBreak' },
          { ...list(true, item(prose('Last'))), start: 7 },
        ),
        item(prose('Next')),
      ),
    ];
    for (const value of [output.full, output.rationale]) expect(fromMarkdown(value).children).toMatchObject(expected);
  });
});
