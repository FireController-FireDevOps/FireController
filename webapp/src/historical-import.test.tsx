import { expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { HistoricalImportLabel } from './App';

it('labels imported senders and leaves ordinary messages unlabelled', () => {
  expect(renderToStaticMarkup(<HistoricalImportLabel message={{ historical_import: true }} />)).toContain(
    'Imported history',
  );
  expect(renderToStaticMarkup(<HistoricalImportLabel message={{}} />)).toBe('');
});
