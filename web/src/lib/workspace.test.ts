// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, cleanup } from '@testing-library/svelte';
import {
  chooseWorkspace, needsWorkspace, openWorkspace, rememberWorkspace, switchHash, withWorkspace, workspaceHref, LAST_KEY,
} from './workspace';
import { createLink, listAudit } from './api';
import { subscribeLinks, type EventSourceFactory } from './events';
import { qrPngUrl, qrSvgUrl } from './links';
import { campaignExportCsvUrl, campaignQrZipUrl } from './campaigns';
import { loadChannelPreset, saveChannelPreset } from './batchGrid';
import { returnToFromHash } from './portiko';
import { auditQueryString, hasAuditFilters, parseAuditQuery } from './admin';
import { navTabs } from './shell';
import { currentUser } from './stores';
import { get } from 'svelte/store';
import WorkspaceSwitcher from './WorkspaceSwitcher.svelte';
import type { User, Workspace } from './types';

const A: Workspace = { id: 'team-a', name: 'Team A', suspended: false };
const B: Workspace = { id: 'team-b', name: 'Team B', suspended: false };
const S: Workspace = { id: 'team-s', name: 'Team S', suspended: true };
const user = (workspaces?: Workspace[], workspace?: Workspace): User => ({
  id: 1, email: 'a@example.com', is_admin: false, base_url: 'https://x.test', workspaces, workspace,
});
const at = (url: string) => history.replaceState(null, '', url);

beforeEach(() => {
  const kept = new Map<string, string>();
  vi.stubGlobal('localStorage', {
    getItem: (k: string) => kept.get(k) ?? null,
    setItem: (k: string, v: string) => void kept.set(k, v),
  });
  at('/');
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  currentUser.set(null);
});

describe('choosing', () => {
  it('takes the named one, then the last used, then the first not suspended', () => {
    expect(chooseWorkspace([A, B], 'team-b', 'team-a')).toBe('team-b');
    expect(chooseWorkspace([A, B], '', 'team-b')).toBe('team-b');
    expect(chooseWorkspace([A, B], 'gone', 'gone')).toBe('team-a');
    expect(chooseWorkspace([S, B], '', '')).toBe('team-b');
    expect(chooseWorkspace([S], '', '')).toBe('team-s');
    expect(chooseWorkspace([], 'team-a', 'team-a')).toBe('');
  });

  it('does nothing when the server has workspaces off', async () => {
    at('/#/links?q=x');
    const getMe = vi.fn(async () => user());
    expect((await openWorkspace(getMe)).missing).toBe(false);
    expect(getMe).toHaveBeenCalledTimes(1);
    expect(location.href).toMatch(/\/#\/links\?q=x$/);
    expect(localStorage.getItem(LAST_KEY)).toBeNull();
  });

  it('puts the chosen one in the address, keeps the route, and asks again', async () => {
    at('/#/campaigns/spring');
    rememberWorkspace('team-b');
    const getMe = vi.fn(async () => (location.search ? user([A, B], B) : user([A, B])));
    const got = await openWorkspace(getMe);
    expect(got).toEqual({ user: user([A, B], B), missing: false });
    expect(location.search + location.hash).toBe('?w=team-b#/campaigns/spring');
  });

  it('drops the route of a workspace that cannot be opened', async () => {
    at('/?w=other#/campaigns/spring');
    const got = await openWorkspace(async () => user([A], A));
    expect(got.missing).toBe(true);
    expect(location.search + location.hash).toBe('?w=team-a#/');
  });

  it('opens nothing for somebody in none', async () => {
    const getMe = vi.fn(async () => user([]));
    expect((await openWorkspace(getMe)).user.workspace).toBeUndefined();
    expect(getMe).toHaveBeenCalledTimes(1);
  });
});

describe('naming the workspace', () => {
  const urls = () => [qrSvgUrl('k'), qrPngUrl('k'), campaignQrZipUrl('s'), campaignQrZipUrl('s', ['k']), campaignExportCsvUrl('s', 'UTC')];

  it('adds it to everything the browser loads itself', () => {
    expect(urls().join()).not.toContain('workspace');
    at('/?w=team-b#/links');
    for (const u of urls()) expect(new URL(u, 'http://h').searchParams.get('workspace')).toBe('team-b');
    let opened = '';
    subscribeLinks(() => {}, ((url: string) => {
      opened = url;
      return { addEventListener() {}, close() {} };
    }) as unknown as EventSourceFactory);
    expect(opened).toBe('/api/events?workspace=team-b');
    expect(withWorkspace('/x', 'a b')).toBe('/x?workspace=a%20b');
  });

  it('sends the header on requests, and only when one is open', async () => {
    const fetchMock = vi.fn(async (_url: string, _init: RequestInit) => new Response('{}'));
    vi.stubGlobal('fetch', fetchMock);
    const header = (i: number) => (fetchMock.mock.calls[i]![1].headers as Record<string, string>)['X-Workspace'];
    await createLink({ destination_url: 'https://e.test' });
    at('/?w=team-b');
    await createLink({ destination_url: 'https://e.test' });
    await listAudit(1, 50, { workspace: 'team-a' });
    expect(header(0)).toBeUndefined();
    expect(header(1)).toBe('team-b');
    expect(fetchMock.mock.calls[2]![0]).toContain('workspace=team-a');
  });

  it('marks the workspace suspended when a change is refused for it', async () => {
    currentUser.set(user([A], A));
    vi.stubGlobal('fetch', async () => new Response('{"error":"workspace_suspended"}', { status: 403 }));
    await expect(createLink({ destination_url: 'https://e.test' })).rejects.toThrow('workspace_suspended');
    expect(get(currentUser)?.workspace?.suspended).toBe(true);
  });

  it('survives signing in', () => {
    expect(returnToFromHash('#/links?q=x', 'team-b')).toBe('/?w=team-b#/links?q=x');
    expect(returnToFromHash('#/', 'team-b')).toBe('/?w=team-b');
    expect(returnToFromHash('#/', '')).toBe('/');
  });

  it('remembers batch channels per workspace', () => {
    const row = { utm_source: 'flyer', utm_medium: 'print' } as Parameters<typeof saveChannelPreset>[0][number];
    at('/?w=team-a');
    saveChannelPreset([row]);
    expect(loadChannelPreset()).toHaveLength(1);
    at('/?w=team-b');
    expect(loadChannelPreset()).toEqual([]);
  });
});

describe('screens', () => {
  it('knows which routes need one', () => {
    for (const p of ['/', '/links', '/links/x', '/campaigns/x', '/new', '/accounts']) expect(needsWorkspace(p)).toBe(true);
    for (const p of ['/account', '/admin', '/admin/audit', '/login']) expect(needsWorkspace(p)).toBe(false);
    expect(navTabs(true, false).map((t) => t.label)).toEqual(['Admin']);
  });

  it('goes to the same section when switching, not to a detail page', () => {
    expect(['/links/abc', '/campaigns/spring', '/admin/audit', '/', '/zzz'].map(switchHash)).toEqual([
      '#/links', '#/campaigns', '#/admin/audit', '#/', '#/',
    ]);
    expect(workspaceHref('team-b', '#/links')).toBe('/?w=team-b#/links');
  });

  it('switches by loading the other address, and names a single one without a picker', async () => {
    const go = vi.fn();
    const { getByLabelText, unmount } = render(WorkspaceSwitcher, { open: A, list: [A, B, S], go });
    const select = getByLabelText('Workspace') as HTMLSelectElement;
    expect([...select.options].map((o) => o.text)).toEqual(['Team A', 'Team B', 'Team S (suspended)']);
    await fireEvent.change(select, { target: { value: 'team-b' } });
    expect(go).toHaveBeenCalledWith('/?w=team-b#/');
    expect(select.value).toBe('team-a');
    unmount();
    const one = render(WorkspaceSwitcher, { open: A, list: [A], go });
    expect(one.container.querySelector('select')).toBeNull();
    expect(one.container.textContent).toContain('Team A');
  });

  it('keeps the audit workspace filter in the address', () => {
    const f = parseAuditQuery(new URLSearchParams('workspace=team-a'));
    expect(f.workspace).toBe('team-a');
    expect(hasAuditFilters(f)).toBe(true);
    expect(auditQueryString(f)).toBe('?workspace=team-a');
  });
});
