import type { ReactNode } from 'react';
import './shared.css';

/** What a colour says: nothing, done, needs doing, put off, or wrong. */
export type Tone = 'plain' | 'good' | 'due' | 'later' | 'bad';

export const chipClass = (tone: Tone, more = '') => `chip tone-${tone}${more && ` ${more}`}`;

/** A short state or count, such as "Open: 2" or "Fixes pending". */
export function Chip({
  tone = 'plain',
  large = false,
  className = '',
  title,
  children,
}: {
  tone?: Tone;
  large?: boolean;
  className?: string;
  title?: string;
  children: ReactNode;
}) {
  return (
    <span className={chipClass(tone, [large && 'chip-large', className].filter(Boolean).join(' '))} title={title}>
      {children}
    </span>
  );
}
