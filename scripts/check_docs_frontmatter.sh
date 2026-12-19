#!/usr/bin/env bash
set -euo pipefail

# Compare the working tree (including staged additions) with HEAD locally.
# CI supplies the PR base instead. An invalid base must fail even for an empty diff.
base=$(git rev-parse --verify --end-of-options "${DOCS_BASE-HEAD}^{commit}")
git diff --name-only -z --diff-filter=AMR "$base" -- ':(icase)*.md' | {
  files=()
  while IFS= read -r -d '' file; do
    files+=("$file")
  done

  # With no paths kennlint would check every tracked page.
  if ((${#files[@]})); then
    go run go.kenn.io/kit/cmd/kennlint@v0.71.0 frontmatter \
      -changed "$base" -exclude NOTICE.md -- "${files[@]}" || {
        echo 'Follow https://github.com/kenn-io/kit/blob/main/docs/adopting-docs.md to repair the listed headers, then run make docs-frontmatter.' >&2
        exit 1
      }
  fi
}
