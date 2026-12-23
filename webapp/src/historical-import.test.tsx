import { expect, it } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { HistoricalImportAttribution } from './App';

it('labels historical sender attribution without claiming native attestation for absent markers', () => {
  expect(renderToStaticMarkup(<HistoricalImportAttribution historicalImport />))
    .toContain('Historical import (sender not attested)');
  expect(renderToStaticMarkup(<HistoricalImportAttribution />)).toBe('');
});
