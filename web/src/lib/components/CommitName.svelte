<script lang="ts">
  import type { TrendCommit } from "../api/benchdb";
  import { githubLink, splitTitle } from "../dashboard/transform";

  let { repository, commit }: { repository: string; commit: TrendCommit } = $props();
  const pullRequest = $derived(splitTitle(commit.title).pullRequest);
  const href = $derived(pullRequest === null ? githubLink(repository, "commit", commit.sha) : githubLink(repository, "pull", pullRequest));
</script>

{#snippet name()}{#if pullRequest === null}<code>{commit.sha.slice(0, 8)}</code>{:else}<span class="numeric">#{pullRequest}</span>{/if}{/snippet}

{#if href !== null}<a {href} title={commit.title} target="_blank" rel="noreferrer">{@render name()}</a>{:else}<span title={commit.title}>{@render name()}</span>{/if}
