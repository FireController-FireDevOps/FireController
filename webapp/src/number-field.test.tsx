import { expect, it, vi } from 'vitest';
import { renderToStaticMarkup } from 'react-dom/server';
import { NumberField, StepNumberField, wheelNumbers } from './number-field';

it('lists every small number, then every fiftieth, with both ends and the current number', () => {
  expect(wheelNumbers(0, 3, 2)).toEqual([0, 1, 2, 3]);
  const rounds = wheelNumbers(1, 1000, 333);
  expect(rounds.slice(0, 101)).toEqual(Array.from({ length: 101 }, (_, i) => i + 1));
  expect(rounds.slice(101, 107)).toEqual([150, 200, 250, 300, 333, 350]);
  expect(rounds.at(-1)).toBe(1000);
});

it('gives phones two buttons and a native wheel, with nothing to type in', () => {
  const field = (value: string, shown?: boolean) =>
    renderToStaticMarkup(
      <StepNumberField wheel label="Rounds" min={1} max={9} value={value} onChange={vi.fn()} shown={shown} />,
    );
  const html = field('4');
  expect(html).not.toContain('<input');
  expect(html).toMatch(
    /aria-label="Decrease"[^>]*>−<\/button><select.*<option selected="">4<\/option>.*>\+<\/button>/u,
  );
  expect(html).not.toContain('disabled');
  // A label around the buttons would press the first one when tapped.
  expect(html).toMatch(/<label[^>]*>Rounds<\/label><div/u);
  expect(field('1')).toMatch(/aria-label="Decrease"[^>]*disabled/u);
  expect(field('9')).toMatch(/aria-label="Increase"[^>]*disabled/u);
  expect(field('')).toContain('<option value="" selected=""></option>');
  // A box that may be empty steps back to empty, and keeps it on the wheel.
  const optional = (value: string) =>
    renderToStaticMarkup(
      <StepNumberField wheel label="Rounds" min={1} max={9} value={value} onChange={vi.fn()} allowEmpty />,
    );
  expect(optional('1')).toContain('<option value=""></option>');
  expect(optional('1')).not.toContain('disabled');
  expect(optional('')).toMatch(/aria-label="Decrease"[^>]*disabled/u);
  // Out of sight it carries only its own number.
  expect(field('4', false).match(/<option/gu)).toHaveLength(1);
});

it('gives computers the same two buttons around a box to type in', () => {
  const html = renderToStaticMarkup(<NumberField label="Rounds" min={1} max={9} value="4" onChange={vi.fn()} />);
  expect(html).toMatch(
    /aria-label="Decrease"[^>]*>−<\/button><input[^>]*type="number"[^>]*value="4"\/>.*>\+<\/button>/u,
  );
  expect(html).not.toContain('<select');
});

it('keeps a wide range an ordinary typed box', () => {
  expect(renderToStaticMarkup(<NumberField label="Bytes" min={1} max={9999} value="4" onChange={vi.fn()} />)).toBe(
    '<label>Bytes<input type="number" min="1" max="9999" value="4"/></label>',
  );
});

it('selects the generated numeric option for equivalent typed values without changing the field', () => {
  const onChange = vi.fn();
  const field = (value: string, wheel = true, shown = true) =>
    renderToStaticMarkup(
      <StepNumberField wheel={wheel} label="Rounds" min={1} max={9} value={value} onChange={onChange} shown={shown} />,
    );
  expect(field('04')).toContain('<option selected="">4</option>');
  expect(field('04', true, false)).toContain('<option selected="">4</option>');
  expect(field('')).toContain('<option value="" selected=""></option>');
  expect(field('04', false)).toContain('value="04"');
  expect(field('10')).toContain('<option selected="">10</option>');
  expect(onChange).not.toHaveBeenCalled();
});

it.each([false, true])('keeps a read-only value in a named non-editable input (wheel=%s)', (wheel) => {
  const onChange = vi.fn();
  const html = renderToStaticMarkup(
    <StepNumberField
      wheel={wheel}
      label="Rounds"
      min={1}
      max={9}
      value="4"
      readOnly
      name="rounds"
      form="settings"
      required
      onChange={onChange}
    />,
  );
  expect(html).not.toContain('<select');
  expect(html).toMatch(/<input[^>]*readOnly=""[^>]*>/iu);
  expect(html).toContain('name="rounds"');
  expect(html).toContain('form="settings"');
  expect(html).toContain('required=""');
  expect(html).toContain('value="4"');
  expect(html.match(/<button[^>]*disabled=""[^>]*>/gu) ?? []).toHaveLength(2);
  expect(onChange).not.toHaveBeenCalled();
});

it.each([false, true])('retains native form attributes (wheel=%s)', (wheel) => {
  const html = renderToStaticMarkup(
    <StepNumberField
      wheel={wheel}
      label="Rounds"
      min={1}
      max={9}
      value=""
      name="rounds"
      form="settings"
      required
      allowEmpty
      onChange={vi.fn()}
    />,
  );
  const control = html.match(wheel ? /<select[^>]*>/u : /<input[^>]*>/u)?.[0];
  expect(control).toBeDefined();
  expect(control).toContain('name="rounds"');
  expect(control).toContain('form="settings"');
  expect(control).toContain('required=""');
  if (wheel) expect(html).toContain('<option value="" selected=""></option>');
});
