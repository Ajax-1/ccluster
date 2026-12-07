#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# Succeed if nothing under ui/ or internal/server/ui/ changed since the merge base with
# main (origin/main, else main): no commit since then, and no staged, unstaged or
# untracked change. make pre-commit then skips ui-build and ui-test. Fail otherwise,
# including when no merge base can be found (no main branch, or a shallow clone), so the
# UI is built and tested rather than skipped.
set -euo pipefail

cd "$(dirname "$0")/.."

paths=(ui internal/server/ui)

[ "$(git rev-parse --is-shallow-repository)" = false ]
base=$(git merge-base HEAD origin/main 2>/dev/null || git merge-base HEAD main 2>/dev/null)
# Given one commit, git diff compares it with the working tree, so this covers the
# branch's commits and staged and unstaged changes alike.
git diff --quiet "$base" -- "${paths[@]}"
untracked=$(git ls-files --others --exclude-standard -- "${paths[@]}")
[ -z "$untracked" ]
