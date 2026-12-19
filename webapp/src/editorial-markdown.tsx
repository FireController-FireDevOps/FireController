import ReactMarkdown, { type Components } from 'react-markdown';
import { projectMapURL } from './api';
import './editorial.css';

function safeHref(value: string | undefined): value is string {
  if (!value) return false;
  if (value.startsWith('#')) return !/[\u0000-\u0020\u007f]/u.test(value);
  return projectMapURL(value);
}

type HeadingBase = 3 | 4 | 5;
type MarkdownNode = { type: string; tagName?: string; children?: MarkdownNode[] };

// Start at the section's child depth, keeping relative authored ranks
// until the last heading level supported by HTML.
function headingRanks(base: HeadingBase) {
  return () => (tree: MarkdownNode) => {
    const headings: { node: MarkdownNode; rank: number }[] = [];
    const pending = [tree];
    let shallowest = 6;
    while (pending.length > 0) {
      const node = pending.pop()!;
      if (node.type === 'element' && /^h[1-6]$/u.test(node.tagName ?? '')) {
        const rank = Number(node.tagName?.slice(1));
        headings.push({ node, rank });
        shallowest = Math.min(shallowest, rank);
      }
      if (node.children) for (const child of node.children) pending.push(child);
    }
    for (const { node, rank } of headings) node.tagName = `h${Math.min(6, base + rank - shallowest)}`;
  };
}

const rankedHeadings = { 3: headingRanks(3), 4: headingRanks(4), 5: headingRanks(5) };

const legacyHeadings: Components = {
  h1: ({ children }) => <h4>{children}</h4>,
  h2: ({ children }) => <h4>{children}</h4>,
  h3: ({ children }) => <h5>{children}</h5>,
  h4: ({ children }) => <h6>{children}</h6>,
  h5: ({ children }) => <h6>{children}</h6>,
  h6: ({ children }) => <h6>{children}</h6>,
};

const components: Components = {
  a: ({ href, children }) =>
    safeHref(href) ? (
      <a href={href} {...(href.startsWith('#') ? {} : { target: '_blank', rel: 'noreferrer noopener' })}>
        {children}
      </a>
    ) : (
      <span className="editorial-unsafe-link">{children}</span>
    ),
  img: ({ alt }) => <span className="editorial-image-alt">{alt ? `Image: ${alt}` : 'Image omitted'}</span>,
  ul: ({ children }) => <ul className="editorial-list editorial-list-unordered">{children}</ul>,
  ol: ({ children, start }) => (
    <ol className="editorial-list editorial-list-ordered" start={start}>
      {children}
    </ol>
  ),
  blockquote: ({ children }) => <blockquote className="editorial-quote">{children}</blockquote>,
  pre: ({ children }) => <pre className="editorial-code-block">{children}</pre>,
  code: ({ children, className }) => <code className={className}>{children}</code>,
};

const compactComponents: Components = {
  ...legacyHeadings,
  h1: ({ children }) => <h5>{children}</h5>,
  h2: ({ children }) => <h5>{children}</h5>,
  h3: ({ children }) => <h6>{children}</h6>,
};

// Published prose is not a navigation approval. Links from the publication's
// separately approved structured references are rendered by the caller.
const passiveLinksOnly: Components = { a: ({ children }) => <span>{children}</span> };

export function EditorialMarkdown({
  children,
  className = '',
  compact = false,
  headingBase,
  passiveLinks = false,
}: {
  children: string;
  className?: string;
  compact?: boolean;
  headingBase?: HeadingBase;
  passiveLinks?: boolean;
}) {
  return (
    <div className={`editorial-markdown ${className}`.trim()}>
      <ReactMarkdown
        components={{
          ...components,
          ...(headingBase ? {} : compact ? compactComponents : legacyHeadings),
          ...(passiveLinks ? passiveLinksOnly : {}),
        }}
        rehypePlugins={headingBase ? [rankedHeadings[headingBase]] : []}
      >
        {children}
      </ReactMarkdown>
    </div>
  );
}
