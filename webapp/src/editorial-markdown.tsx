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

// Anchor the shallowest authored heading below its containing section and
// keep relative ranks until HTML's final heading level.
function headingRanks(base: HeadingBase) {
  return () => (tree: MarkdownNode) => {
    const headings: { node: MarkdownNode; rank: number }[] = [];
    const pending = [tree];
    let shallowest = 6;
    while (pending.length) {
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

const headingsBelowSection = headingRanks(3);
const headingsBelowTitle = headingRanks(4);
const headingsBelowSubsection = headingRanks(5);

const components: Components = {
  a: ({ href, children }) => safeHref(href)
    ? <a href={href} {...(href.startsWith('#') ? {} : { target: '_blank', rel: 'noreferrer noopener' })}>{children}</a>
    : <span className="editorial-unsafe-link">{children}</span>,
  img: ({ alt }) => <span className="editorial-image-alt">{alt ? `Image: ${alt}` : 'Image omitted'}</span>,
  ul: ({ children }) => <ul className="editorial-list editorial-list-unordered">{children}</ul>,
  ol: ({ children, start }) => <ol className="editorial-list editorial-list-ordered" start={start}>{children}</ol>,
  blockquote: ({ children }) => <blockquote className="editorial-quote">{children}</blockquote>,
  pre: ({ children }) => <pre className="editorial-code-block">{children}</pre>,
  code: ({ children, className }) => <code className={className}>{children}</code>,
};

// Published prose does not authorize navigation. Keep link labels as ordinary
// text; public destinations come from the separately approved structured links.
const passiveComponents: Components = {
  ...components,
  a: ({ children }) => <span>{children}</span>,
};

export function EditorialMarkdown({ children, className = '', passiveLinks = false, headingBase = 4 }: {
  children: string; className?: string; passiveLinks?: boolean; headingBase?: HeadingBase;
}) {
  return <div className={`editorial-markdown ${className}`.trim()}><ReactMarkdown
    components={passiveLinks ? passiveComponents : components}
    rehypePlugins={[headingBase === 3 ? headingsBelowSection : headingBase === 5 ? headingsBelowSubsection : headingsBelowTitle]}>{children}</ReactMarkdown></div>;
}
