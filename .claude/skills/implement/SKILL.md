---
name: implement
description: >-
  Token-efficient workflow for implementing features or bug fixes.
  Use when starting any non-trivial code change to keep discovery, edits, and verification lean.
---

# Implement Workflow (Token-Optimized)

Follow this sequence strictly to minimize wasted reads and retry loops:

## 1. Orient Cheaply
1. Read `AI_CONTEXT/CURRENT_WORK.md` (if resuming) and `AI_CONTEXT/PROJECT_MAP.md` (if unfamiliar with the module).
2. Only read `AI_CONTEXT/ARCHITECTURE.md` or `AI_CONTEXT/CONVENTIONS.md` if the task crosses module boundaries or introduces new files/APIs.

## 2. Locate Without Bloat
- If the target spans > 2 unfamiliar files, delegate discovery to `code-explorer` (or run narrow targeted `grep` + line-sliced reads).
- Confirm exact symbols, callers, and constraints before editing.

## 3. Plan & Edit Minimally
- State a crisp 3–5 bullet plan (files to touch + verification command) before making multi-file edits.
- Apply the smallest behavior-preserving diff. Never touch generated files or unrelated formatting.

## 4. Verify Narrowly First
- Run the narrowest single-file lint/test command from `AGENTS.md` (delegate noisy suites to `test-specialist` when available).
- Fix all errors before running broader checks.
- For non-trivial diffs, run `code-reviewer` on `git diff`.

## 5. Leave Clean State
- Maintain untracked `.push.yml` (create via `push --init` if missing; update `branch:` when switching/creating branches and `exclude:` for scratch dirs) and `AI_CONTEXT/COMMIT_MSG.md` (overwrite if missing or starts with `<!-- COMMITTED:`; otherwise update/append the new changes to the pending message). If asked to commit or push, use `push -c` or `push`.
- Update `AI_CONTEXT/CURRENT_WORK.md` (<= 40 lines) if work continues in a later session.
- If top-level structure or invariants changed, update `AI_CONTEXT/PROJECT_MAP.md` or `ARCHITECTURE.md` in the same commit.
