---
name: audit-context
description: >-
  Audits Clyp's AI context (AGENTS.md, CLAUDE.md, AI_CONTEXT/, .claude/rules, skills, and ignore
  shields) for token bloat, duplicated rules, stale maps, and unshielded heavy or secret files.
---

# AI Context Audit (Clyp)

Report a short pass/fail table with a concrete fix per failure. Use `wc`, `grep`, and `ls`; **never open the files being shielded**.

1. **Size budgets**: `AGENTS.md` <= 100 lines; `CLAUDE.md` is only `@AGENTS.md`; `AI_CONTEXT/PROJECT_MAP.md` <= 100, `ARCHITECTURE.md` <= 150, `CONVENTIONS.md` <= 80, `CURRENT_WORK.md` <= 40 lines.
2. **One home per rule**: every rule lives in `AGENTS.md` or `AI_CONTEXT/` (read by all tools). `.claude/rules/*.md` only point there and each has `paths:` frontmatter. Flag repeated rule prose.
3. **Maps & commands are true**: paths named in `AI_CONTEXT/PROJECT_MAP.md` exist in `backend/`, `frontend/`, and `deploy/`; commands in `AGENTS.md` §2 match `backend/go.mod` and `frontend/package.json`.
4. **Cache stability & git hygiene**: `CURRENT_WORK.md` is not `@`-imported anywhere, and `AI_CONTEXT/CURRENT_WORK.md`, `AI_CONTEXT/COMMIT_MSG.md`, `.push.yml`, and `push.yml` are listed in `.gitignore`.
5. **Shields agree**: `.ignore`, `.freebuffignore`, `.claude/settings.json`, and `opencode.json` all cover `frontend/node_modules/`, `frontend/.next/`, `frontend/out/`, `frontend/bun.lock`, `frontend/playwright-report/`, `frontend/test-results/`, `backend/go.sum`, `backend/bin/`, `*.db`/`*.sqlite`, and real `.env*` secrets while still allowing `.env.example`.
6. **Skill sync**: `.agents/skills` is a symlink to `../.claude/skills`.
