#!/usr/bin/env bash
# Print the complete first-party tag set. No tag or repository is changed.
set -euo pipefail
cd "$(dirname "$0")/.."
version="$(tr -d '\r\n' < VERSION)"
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([.-].*)?$ ]] || { echo "invalid VERSION"; exit 1; }
module_tags=()
while IFS= read -r mod; do
  dir="${mod#./}"; dir="${dir%/go.mod}"
  [[ "$dir" == go.mod || "$dir" == examples/* ]] && continue
  module_tags+=("$dir/$version")
done < <(find . -name go.mod -type f | LC_ALL=C sort)
echo "# Review LICENSE, notices, CI, and release checks before tagging."
echo "# Run from the reviewed release commit; tags below point at HEAD."
for tag in "$version" "${module_tags[@]}"; do printf 'git tag -a %q -m %q\n' "$tag" "go-desktop $version"; done
if ((${#module_tags[@]})); then
  echo '# Push the module tags first. Continue only if that push succeeds.'
  printf 'git push --atomic origin'
  for tag in "${module_tags[@]}"; do printf ' %q' "refs/tags/$tag"; done
  printf '\n'
fi
echo '# Push the root tag separately to trigger GitHub Actions (a push of more than three tags does not emit tag events).'
printf 'git push origin %q\n' "$version"
