// @vitest-environment jsdom
// #0197: pressing on a value's text moves focus to the nearest focusable
// ancestor. The panel is that ancestor (tabindex=-1), so focus stays inside
// the facet and the panel stays open for the click; focus that really leaves
// (to AppShell's <main tabindex="-1"> or elsewhere) still closes it.
import { describe, it, expect, afterEach, vi } from 'vitest';
import { render, screen, fireEvent, cleanup } from '@testing-library/svelte';
import FacetFilter from './FacetFilter.svelte';

afterEach(cleanup);

const values = [
  { value: 'bluesky', clicks: 603 },
  { value: 'mastodon', clicks: 321 },
];

async function open() {
  const onchange = vi.fn();
  render(FacetFilter, { label: 'Source', values, selected: [], onchange });
  await fireEvent.click(screen.getByRole('button', { name: /Source/ }));
  return { onchange, panel: screen.getByRole('group', { name: 'Source values' }) };
}

describe('FacetFilter focus handling', () => {
  it('makes the panel the focus target for a press on non-focusable text', async () => {
    const { panel } = await open();
    expect(panel.getAttribute('tabindex')).toBe('-1');
  });

  it('stays open when focus moves from a checkbox to the panel, so the click ticks the value', async () => {
    const { onchange, panel } = await open();
    const box = screen.getByRole('checkbox', { name: /bluesky/ });
    await fireEvent.focusOut(box, { relatedTarget: panel });
    expect(screen.queryByRole('group', { name: 'Source values' })).not.toBeNull();
    await fireEvent.click(screen.getByText('bluesky'));
    expect(onchange).toHaveBeenCalledWith(['bluesky']);
  });

  it('closes when focus leaves the facet', async () => {
    await open();
    const outside = document.createElement('main');
    outside.tabIndex = -1;
    document.body.appendChild(outside);
    await fireEvent.focusOut(screen.getByRole('checkbox', { name: /bluesky/ }), { relatedTarget: outside });
    expect(screen.queryByRole('group', { name: 'Source values' })).toBeNull();
    outside.remove();
  });
});
