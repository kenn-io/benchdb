<script lang="ts">
  import { githubLink, splitTitle } from "../dashboard/transform";

  let { repository, title }: { repository: string; title: string } = $props();
  const parts = $derived(splitTitle(title));
  const href = $derived(parts.pullRequest === null ? null : githubLink(repository, "pull", parts.pullRequest));
</script>

{#if href !== null}<a class="numeric" {href} target="_blank" rel="noreferrer">#{parts.pullRequest}</a>{:else if parts.pullRequest !== null}<span class="numeric">#{parts.pullRequest}</span>{/if}
{parts.text}
