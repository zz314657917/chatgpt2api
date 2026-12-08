---
type: task-contract
status: approved
review_verdict: PASS
task_id: task-038-image-catalog-qa
worker_model: gpt-6.2-sol
base_commit: a932af88d438bbe03efbefd051c0924144d9e636
spec_ref: docs/workflow/tasks/task-038-image-catalog.md
---

## Task ID
task-038-image-catalog-qa
## Role
Independent QA. Prepare fixture while implementation completes. Run final checks against frozen sources.
## Goal
Prove menus reflect the current binding and an unavailable model cannot be submitted in the web UI.
## Success Criteria
Exercise image, arena, canvas, ecommerce, social and game-promo. Controlled catalogs must cover single enabled image, disabled item, empty, transient error/retry, and a binding switch with late previous response. Check professional mode and a stale selection. Distinguish exercised paths from code inspection.
## Allowed Paths
docs/workflow/evidence/task-038-image-catalog, docs/workflow/qa-reports/task-038-image-catalog-qa.md.
## Denied Paths
Source files, user browser sessions, keys, paid services, deployment and unrelated fixtures.
## Constraints
Use disposable browser context and intercept API locally. No billable traffic or commits. Stop owned processes after verification.
## Acceptance Commands
Run browser harness and record check outcomes. Root independently runs unit/build/lint checks.
## Output
QA report with verdict, paths exercised and limitations.
## Stop Rules
Stop and report if observed behavior fails or cannot be demonstrated safely.
