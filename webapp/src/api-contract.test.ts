import { describe, expect, it } from 'vitest';
import contract from './api-contract.json';
import { validPullNumber, validTimestamp } from './api';

// internal/apicontract checks the same examples, so a value either side
// writes is one the other side reads.
describe('shared API contract', () => {
  it.each(contract.timestamp.valid)('accepts timestamp %j', (value) => expect(validTimestamp(value)).toBe(true));
  it.each(contract.timestamp.invalid)('refuses timestamp %j', (value) => expect(validTimestamp(value)).toBe(false));
  it.each(contract.pull_number.valid)('accepts pull number %j', (value) => expect(validPullNumber(value)).toBe(true));
  it.each(contract.pull_number.invalid)('refuses pull number %j', (value) =>
    expect(validPullNumber(value)).toBe(false),
  );
});
