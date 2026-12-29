// Workspaces (#0201). When the server has them on, everything on the site
// belongs to the workspace that is open, and GET /api/me lists the ones this
// person is in. The open one is in the page's address, before the hash
// (`/?w=<id>#/links`), so each tab has its own, a reload keeps it, and a copied
// address opens the right one. Every request names it. With workspaces off,
// `User.workspaces` is absent and nothing here has any effect.

import type { User, Workspace } from './types';

/** The page address parameter. */
export const PAGE_PARAM = 'w';
/** The API's header, and its query parameter where no header can be sent. */
export const WORKSPACE_HEADER = 'X-Workspace';
export const WORKSPACE_PARAM = 'workspace';
/** The workspace this browser had open last: opened when an address names none. */
export const LAST_KEY = 'shortlinks.workspace';

/** The workspace id in a page's query string, or ''. */
export function workspaceFromSearch(search: string): string {
  return new URLSearchParams(search).get(PAGE_PARAM) ?? '';
}

/** The workspace id in this page's address, or ''. */
export function openWorkspaceId(): string {
  return typeof window === 'undefined' ? '' : workspaceFromSearch(window.location.search);
}

/** Headers naming the open workspace; none when there is none. */
export function workspaceHeaders(id = openWorkspaceId()): Record<string, string> {
  return id ? { [WORKSPACE_HEADER]: id } : {};
}

/** Adds the open workspace to an address the browser loads itself: a download, an image, the event stream. */
export function withWorkspace(url: string, id = openWorkspaceId()): string {
  if (!id) return url;
  return `${url}${url.includes('?') ? '&' : '?'}${WORKSPACE_PARAM}=${encodeURIComponent(id)}`;
}

/** True when the server has workspaces on. */
export function workspacesOn(user: User | null): boolean {
  return user?.workspaces !== undefined;
}

/** Which workspace a page should open: the named one, the last one used, else the first that is not suspended. */
export function chooseWorkspace(list: Workspace[], named: string, last: string): string {
  const has = (id: string) => list.some((w) => w.id === id);
  if (named && has(named)) return named;
  if (last && has(last)) return last;
  return (list.find((w) => !w.suspended) ?? list[0])?.id ?? '';
}

/** The page address of a workspace. */
export function workspaceHref(id: string, hash = '#/'): string {
  return `/${id ? `?${PAGE_PARAM}=${encodeURIComponent(id)}` : ''}${hash}`;
}

/**
 * Where switching goes from a route: the same section, because a link or
 * campaign of one workspace does not exist in another.
 */
export function switchHash(path: string): string {
  const section = path.split('/')[1] ?? '';
  if (section === 'admin') return `#${path}`;
  return ['links', 'campaigns', 'account', 'new'].includes(section) ? `#/${section}` : '#/';
}

/** Whether a route shows a workspace's data, so it cannot be used without one. */
export function needsWorkspace(path: string): boolean {
  return !/^\/(login|account|admin)(\/|$)/.test(path);
}

/** Error codes that mean the page's workspace can no longer be opened. */
export function lostWorkspace(code: string): boolean {
  return code === 'workspace_not_found' || code === 'workspace_required' || code === 'no_workspace';
}

export function lastWorkspace(): string {
  try {
    return localStorage.getItem(LAST_KEY) ?? '';
  } catch {
    return '';
  }
}

export function rememberWorkspace(id: string): void {
  try {
    localStorage.setItem(LAST_KEY, id);
  } catch {
    // Storage unavailable: the address still names it.
  }
}

/**
 * Loads the profile with a workspace open. When the address names none, or one
 * this person is not in, picks one and puts it in the address. `missing` is true
 * when the address named one that could not be opened.
 */
export async function openWorkspace(getMe: () => Promise<User>): Promise<{ user: User; missing: boolean }> {
  const user = await getMe();
  if (user.workspaces === undefined) return { user, missing: false };
  const named = openWorkspaceId();
  const id = chooseWorkspace(user.workspaces, named, lastWorkspace());
  const missing = named !== '' && named !== id;
  if (id) rememberWorkspace(id);
  if (id === named) return { user, missing };
  // The rest of the address is about another workspace's things: drop it.
  history.replaceState(history.state, '', workspaceHref(id, missing ? '#/' : window.location.hash));
  return { user: id ? await getMe() : user, missing };
}
