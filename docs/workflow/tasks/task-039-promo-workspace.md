---
type: task-contract
status: approved
review_verdict: PASS
task_id: task-039-promo-workspace
worker_model: gpt-6.2-sol
qa_worker_model: gpt-6.2-sol
base_commit: 7a0d848d52d9587b0d4a7a7f045f7a1d61d54406
spec_ref: docs/workflow/spec.md
---

## Task ID
task-039-promo-workspace
## Role
Generator and independent browser QA. Separate implementation and QA results.
## Goal
Rework /game-promo for repeat campaigns. Preserve the current local compact references work and current model eligibility, auth, and task infrastructure.
## Success Criteria
- Compact desktop 60/40 editing and previews, responsive narrow and phone navigation, persistent main actions, grid with single-image editing, history, replace, zoom and multi-selection. Switch between designs, size preview and independent application materials without scrolling past unrelated content.
- Separate project label from game name. Persist active project per login. Reuse game details and references for new campaigns. Categorize uploads. Preserve manual copy, AI, existing work and application exports.
- Stale versions excluded from current counts/ZIP/individual downloads and included in missing generation. Changing the fifth carousel copy only affects that design, preserves hero approval and all other images. Shared content changes invalidate all dependent images. Retain old versions for comparison. Preserve original 9/16 mapping and crops.
- Support missing, selected and full batches with clear scope, manual hero confirmation by default and explicit opt-in automatic continuation. Keep existing cancellation, submission guards, reference handling, reload safety and partial exports.
## Allowed Paths
web/src/app/game-promo/, web/src/lib/game-promo/, web/src/store/game-promo-projects.ts and task-039 workflow evidence. Root integrates page and maintains status and current-task documents.
## Denied Paths
Unrelated source, production, billing/auth, secrets, existing unrelated edits.
## Constraints
No live generation, commits, deployment or user project writes. Use isolated browser with local mock routes.
## Acceptance Commands
npm.cmd run build and npm.cmd run lint in web, game-promo assertions, Playwright review at desktop and narrow widths, controlled generation, selected updates, stale ZIP exclusion, reload and copy checks.
## Output
Scoped implementation, tests, browser evidence and explicit outstanding limits.
## Stop Rules
Stop on scope conflicts, live model or external service requirements. Preserve unrelated work.
