<!--
  WorkspaceSwitcher (#0201) — names the open workspace in the header, always, and
  switches between them. Switching is a full page load of the other workspace's
  address, so nothing of the previous one stays in memory. A native select: it is
  the system picker on a phone and works from the keyboard.
-->
<script lang="ts">
  import type { Workspace } from './types';
  import { getRoute } from './hashRouter.svelte';
  import { switchHash, workspaceHref } from './workspace';

  interface Props {
    open: Workspace;
    list: Workspace[];
    go?: (url: string) => void;
  }
  let { open, list, go = (url) => window.location.assign(url) }: Props = $props();

  function change(e: Event & { currentTarget: HTMLSelectElement }) {
    const id = e.currentTarget.value;
    e.currentTarget.value = open.id; // until the new page loads, this one is still open
    go(workspaceHref(id, switchHash(getRoute().path)));
  }
</script>

{#if list.length > 1}
  <select class="ws" aria-label="Workspace" value={open.id} onchange={change}>
    {#each list as w (w.id)}
      <option value={w.id}>{w.name}{w.suspended ? ' (suspended)' : ''}</option>
    {/each}
  </select>
{:else}
  <span class="ws ws-one" title="Workspace: {open.name}"><span class="sr-only">Workspace: </span>{open.name}</span>
{/if}

<style>
  .ws {
    box-sizing: border-box;
    min-width: 0;
    max-width: 14rem;
    min-height: 36px;
    font-family: var(--font);
    font-size: var(--fs-base);
    color: var(--text);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  select.ws {
    padding: 0 var(--space-2);
    background: var(--bg-subtle);
    border: var(--border-w) solid var(--border-strong);
    border-radius: var(--radius);
  }
  .ws-one {
    line-height: 36px;
    color: var(--text-muted);
  }
  .sr-only {
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip-path: inset(50%);
  }
  @media (max-width: 600px) {
    .ws {
      min-height: 40px;
      max-width: 100%;
    }
    .ws-one {
      line-height: 40px;
    }
    /* 16px or iOS zooms the page when the select takes focus. */
    select.ws {
      font-size: 16px;
    }
  }
</style>
