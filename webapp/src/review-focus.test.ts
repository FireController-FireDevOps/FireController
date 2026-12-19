import { describe, expect, it, vi } from 'vitest';
import { handOffCarriedRowFocus } from './review-obligations';
import { focusAfterRoutedControlRemoval } from './review-routed-findings';

describe('review focus handoff', () => {
  it('only moves focus if it is still inside the retiring carried row', () => {
    const focused = {};
    const external = {};
    const document = { activeElement: focused };
    const row = { contains: (node: unknown) => node === focused, ownerDocument: document } as unknown as HTMLLIElement;
    const move = vi.fn();
    handOffCarriedRowFocus(row, move);
    expect(move).toHaveBeenCalledTimes(1);
    document.activeElement = external;
    handOffCarriedRowFocus(row, move);
    handOffCarriedRowFocus(null, move);
    expect(move).toHaveBeenCalledTimes(1);
  });

  it('moves from a removed routed control to the new fallback but not from surviving or external focus', () => {
    const body = {};
    const outside = {};
    const document = { activeElement: body, body };
    const control = { isConnected: false, ownerDocument: document };
    const focus = vi.fn();
    const fallback = () => ({ focus }) as unknown as HTMLElement;
    const run = () => focusAfterRoutedControlRemoval(control as unknown as HTMLButtonElement, fallback);
    run();
    expect(focus).toHaveBeenCalledTimes(1);
    control.isConnected = true;
    run();
    control.isConnected = false;
    document.activeElement = outside;
    run();
    expect(focus).toHaveBeenCalledTimes(1);
  });
});
