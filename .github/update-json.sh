#!/usr/bin/env bash
#
# Writes update.json, which tells an updater what a release is and what it
# asks of the person running it. Attached to every GitHub release.
#
#   update-json.sh VERSION PREVIOUS IMAGE@DIGEST
#
#   manual_steps   manifests, settings or compose.yaml changed since PREVIOUS:
#                  swapping the image is not enough
#   schema_change  the database changes
#
# PREVIOUS is the release before this one, or "" for the first, which counts
# as both: there is nothing to compare with.
set -euo pipefail

version="$1" previous="$2" image="$3"
name="capture"
manual=(deploy/k8s compose.yaml .env.example)
schema=(internal/store/migrations)

[[ "$image" =~ @sha256:[0-9a-f]{64}$ ]] || { echo "no digest in '$image'" >&2; exit 1; }

# true if any of the paths differ between the two releases.
changed() {
    [[ -n "$previous" ]] || { echo true; return; }
    local rc=0
    git diff --quiet "$previous" "$version" -- "$@" || rc=$?
    case $rc in
        0) echo false ;;
        1) echo true ;;
        *) echo "cannot compare $previous with $version" >&2; return 1 ;;
    esac
}

manual_steps="$(changed "${manual[@]}")"
schema_change="$(changed "${schema[@]}")"

jq -n --arg v "$version" --arg p "$previous" --arg n "$name" --arg i "$image" \
    --argjson m "$manual_steps" --argjson s "$schema_change" \
    '{version: $v, previous: $p, images: {($n): $i}, manual_steps: $m, schema_change: $s}'
