#!/usr/bin/env bash
set -euo pipefail

# Every Markdown page needs a complete metadata header. A page whose text
# changed without a later generated.at only gets a warning: requiring a new
# time would make every two pull requests that edit one page conflict.
#
# DOCS_BASE is the commit to compare edits with. CI passes the PR base; the
# default finds uncommitted edits.
base=$(git rev-parse --verify --end-of-options "${DOCS_BASE-HEAD}^{commit}")
# NOTICE.md is a legal notice, and CONTRIBUTING.md is the policy text that every
# kenn-io repository shares.
lint=(go run go.kenn.io/kit/cmd/kennlint@v0.86.0 frontmatter
  -exclude NOTICE.md -exclude CONTRIBUTING.md)

if ! "${lint[@]}"; then
  echo 'Follow https://github.com/kenn-io/kit/blob/main/docs/adopting-docs.md to repair the listed headers, then run make docs-frontmatter.' >&2
  exit 1
fi

if ! output=$("${lint[@]}" -changed "$base" 2>&1); then
  if ! stale=$(grep 'content changed without a later generated\.at' <<<"$output"); then
    echo "$output" >&2
    exit 1
  fi
  while IFS= read -r line; do
    if [[ ${GITHUB_ACTIONS-} == true ]]; then
      echo "::warning file=${line%%: *}::${line#*: }"
    else
      echo "warning: $line" >&2
    fi
  done <<<"$stale"
fi
