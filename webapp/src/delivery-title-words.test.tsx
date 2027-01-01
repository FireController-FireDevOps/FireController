import { renderToStaticMarkup } from 'react-dom/server';
import { expect, it } from 'vitest';
import { titleWords } from './delivery-display';

it('lets only a very long word in a job title break inside', () => {
  expect(titleWords('Redesign search results and filters')).toBe('Redesign search results and filters');
  expect(renderToStaticMarkup(<h4>{titleWords('Fix internal/coordination/delivery_projection.go now')}</h4>)).toBe(
    '<h4>Fix <span class="long-word">internal/coordination/delivery_projection.go</span> now</h4>',
  );
});
