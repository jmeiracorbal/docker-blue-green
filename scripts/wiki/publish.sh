#!/usr/bin/env bash
set -euo pipefail

: "${GITHUB_REPOSITORY:?}"
: "${GH_TOKEN:?}"
source_root="$(git rev-parse --show-toplevel)"
source_dir="$source_root/.wiki"
source_commit="$(git -C "$source_root" rev-parse HEAD)"
source_tree="$(git -C "$source_root" rev-parse 'HEAD:.wiki')"
workspace="$(mktemp -d)"
trap 'rm -rf -- "$workspace"' EXIT
wiki_dir="$workspace/wiki"

auth="$(printf 'x-access-token:%s' "$GH_TOKEN" | base64 -w0)"
printf '::add-mask::%s\n' "$auth"
export GIT_CONFIG_COUNT=1
export GIT_CONFIG_KEY_0=http.https://github.com/.extraheader
export GIT_CONFIG_VALUE_0="AUTHORIZATION: basic $auth"

git clone --quiet "https://github.com/${GITHUB_REPOSITORY}.wiki.git" "$wiki_dir"

if git -C "$wiki_dir" rev-parse --verify HEAD >/dev/null 2>&1; then
    current_tree="$(git -C "$wiki_dir" rev-parse 'HEAD^{tree}')"
    if [[ "$current_tree" == "$source_tree" ]]; then
        echo "Wiki is already current."
        exit 0
    fi

    message="$(git -C "$wiki_dir" log -1 --format=%s --grep='^Publish wiki from [0-9a-f]\{40\}
    if [[ "$message" =~ ^Publish\ wiki\ from\ ([0-9a-f]{40})$ ]]; then
        previous="${BASH_REMATCH[1]}"
        git -C "$source_root" merge-base --is-ancestor "$previous" "$source_commit"
        previous_tree="$(git -C "$source_root" rev-parse "$previous:.wiki")"
        if [[ "$current_tree" != "$previous_tree" ]]; then
            echo "Wiki differs from the previously published source; reconcile it before publication." >&2
            exit 1
        fi
    else
        # The first publication must not discard pages or assets absent from source.
        git -C "$wiki_dir" ls-files -z > "$workspace/tracked"
        while IFS= read -r -d '' path; do
            if [[ ! -f "$source_dir/$path" ]]; then
                printf 'Unmigrated wiki file: %s\n' "$path" >&2
                exit 1
            fi
        done < "$workspace/tracked"
    fi
fi

rsync -a --exclude='/.git' --delete "$source_dir/" "$wiki_dir/"
git -C "$wiki_dir" add -A
if [[ "$(git -C "$wiki_dir" write-tree)" != "$source_tree" ]]; then
    echo "Staged wiki does not match the reviewed source tree." >&2
    exit 1
fi
if git -C "$wiki_dir" diff --cached --quiet; then
    echo "Wiki is already current."
    exit 0
fi
git -C "$wiki_dir" -c user.name='github-actions[bot]' \
    -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
    commit -m "Publish wiki from $source_commit"
git -C "$wiki_dir" push -u origin HEAD
)"
    if [[ "$message" =~ ^Publish\ wiki\ from\ ([0-9a-f]{40})$ ]]; then
        previous="${BASH_REMATCH[1]}"
        git -C "$source_root" merge-base --is-ancestor "$previous" "$source_commit"
        previous_tree="$(git -C "$source_root" rev-parse "$previous:.wiki")"
        if [[ "$current_tree" != "$previous_tree" ]]; then
            echo "Wiki differs from the previously published source; reconcile it before publication." >&2
            exit 1
        fi
    else
        # The first publication must not discard pages or assets absent from source.
        git -C "$wiki_dir" ls-files -z > "$workspace/tracked"
        while IFS= read -r -d '' path; do
            if [[ ! -f "$source_dir/$path" ]]; then
                printf 'Unmigrated wiki file: %s\n' "$path" >&2
                exit 1
            fi
        done < "$workspace/tracked"
    fi
fi

rsync -a --exclude='/.git' --delete "$source_dir/" "$wiki_dir/"
git -C "$wiki_dir" add -A
if [[ "$(git -C "$wiki_dir" write-tree)" != "$source_tree" ]]; then
    echo "Staged wiki does not match the reviewed source tree." >&2
    exit 1
fi
if git -C "$wiki_dir" diff --cached --quiet; then
    echo "Wiki is already current."
    exit 0
fi
git -C "$wiki_dir" -c user.name='github-actions[bot]' \
    -c user.email='41898282+github-actions[bot]@users.noreply.github.com' \
    commit -m "Publish wiki from $source_commit"
git -C "$wiki_dir" push -u origin HEAD
