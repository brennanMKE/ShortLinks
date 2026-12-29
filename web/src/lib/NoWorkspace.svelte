<!-- NoWorkspace (#0201) — signed in, but in no workspace: there is nothing to show. -->
<script lang="ts">
  import { currentUser } from './stores';
  import Panel from './Panel.svelte';
</script>

<div class="none">
<Panel title="No workspace">
  <p>
    You are signed in as <strong>{$currentUser?.email}</strong>, but this account is not in any workspace.
  </p>
  <p class="text-muted">Ask whoever manages your workspace to add you, then reload this page.</p>
</Panel>
</div>

<style>
  .none {
    max-width: 760px;
    margin: 0 auto;
    padding: var(--space-4);
  }
</style>
