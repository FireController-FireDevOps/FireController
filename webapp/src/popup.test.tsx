import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it } from 'vitest';
import { Popup } from './popup';

describe('Popup dialog accessible name', () => {
  it('uses the heading alone for a popup opened externally without a label', () => {
    const html = renderToStaticMarkup(<Popup heading="Edit rounds">Fixture</Popup>);
    expect(html).toContain('role="dialog" aria-label="Edit rounds"');
    expect(html).toContain('<summary hidden=""');
    expect(html).toContain('<header class="review-dialog-pull">Edit rounds</header>');
  });

  it('retains the trigger label and heading', () => {
    const html = renderToStaticMarkup(
      <Popup label="Settings" heading="Edit rounds">
        Fixture
      </Popup>,
    );
    expect(html).toContain('role="dialog" aria-label="Settings: Edit rounds"');
  });

  it('retains the explicit accessible label and heading', () => {
    const html = renderToStaticMarkup(
      <Popup label={<span>Settings</span>} accessibleLabel="Review settings" heading="Edit rounds">
        Fixture
      </Popup>,
    );
    expect(html).toContain('role="dialog" aria-label="Review settings: Edit rounds"');
    expect(html).toContain('aria-label="Review settings"');
  });

  it('retains an explicit label with a non-string heading', () => {
    const html = renderToStaticMarkup(
      <Popup accessibleLabel="Review settings" heading={<span>Edit rounds</span>}>
        Fixture
      </Popup>,
    );
    expect(html).toContain('role="dialog" aria-label="Review settings"');
  });
});
