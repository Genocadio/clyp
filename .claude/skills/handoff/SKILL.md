---
name: handoff
description: >-
  Creates a compact cross-agent handoff in AI_CONTEXT/CURRENT_WORK.md so you can reset a heavy session
  or switch seamlessly between Claude Code, Antigravity, Freebuff, and OpenCode with minimal tokens.
---

# Cross-Agent Handoff Workflow

Use this before clearing/compacting a long session or switching AI tools:

1. Check `git status --short` and `git diff --stat` (do not dump full diffs).
2. Overwrite `AI_CONTEXT/CURRENT_WORK.md` staying **strictly <= 40 lines**:
   - **Active Goal**: 1 line.
   - **Branch & Completed**: 2–5 short bullets.
   - **In Flight**: exact file paths + 1-line status each.
   - **Open Blockers / Decisions**: only unresolved items.
   - **Exact Next Step**: 1–2 concrete actions + exact verification command to run next.
3. Ensure `.push.yml` exists (create via `push --init` if missing) and reflects the target `branch:` (existing or new) and `exclude:` paths; if there are uncommitted code changes, ensure `AI_CONTEXT/COMMIT_MSG.md` accurately captures all pending changes (append/update if uncommitted; overwrite if missing or marked `<!-- COMMITTED:`).
4. Reply to the user with a 3-line confirmation that the repo is ready for a fresh session or another agent.
