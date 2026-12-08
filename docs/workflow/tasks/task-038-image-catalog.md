---
type: task-contract
status: approved
review_verdict: PASS
task_id: task-038-image-catalog
worker_model: gpt-6.2-sol
base_commit: a932af88d438bbe03efbefd051c0924144d9e636
spec_ref: docs/workflow/spec.md
---

## Task ID
task-038-image-catalog

## Role
Generator. Partition ownership by backend catalog, shared UI catalog, creation pages, canvas and promo. Independent evaluator checks resulting integration.

## Goal
All image menus and new image submissions use enabled, image-capable models from the active identity's catalog. Page-specific capabilities may only narrow the list.

## Success Criteria
- Sub2API Key and independent image-group paths never invent image models or fall back to another group's or local list. A disabled catalog entry stays disabled. Retain legitimate local-provider behavior and chat/video functionality.
- All image menus share one pure catalog filter; no static option, implicit auto, stale project model, or professional preset can submit when absent. An explicitly advertised auto is permitted. Locked presets need their advertised model; quick tools choose an available supported model or explain why unavailable.
- Visible empty/error state and a way to refresh after a failed read; no stale cross-session options. Preserve saved projects, history and local unsaved edits. Do not initiate paid requests during verification.

## Allowed Paths
Additionally, web/src/store/image-conversations.ts only for preserving existing nonempty image model identifiers when restoring image turns, including queued work and stored conversations without a turns array. Verify custom identifiers and explicit auto survive restoration; validate availability against the current catalog before any new submission. Do not change chat normalization, storage schema or queue scheduling.

web/src/components/sub2api-key-picker.tsx only to import its existing SUB2API_BINDING_CHANGED_EVENT from web/src/lib/api.ts in place of its local declaration. Preserve event name, detail and picker behavior.

internal/httpapi/canvas.go and relevant catalog tests; web/src/lib/api.ts, web/src/lib/game-promo and narrowly scoped catalog utilities/tests; web/src/app/{image,canvas,social,game-promo,ecommerce-suite}, shared catalog UI components; docs/workflow task-038 evidence.

## Denied Paths
Secrets, deployment, identity/permissions, billing, unrelated routes and workspace changes.

## Constraints
Use current API; no endpoint aliases or compatibility layer. No commit, push, deployment or live model invocation. Preserve prior edits in game-promo.

## Acceptance Commands
Targeted Go catalog tests, frontend build and lint, relevant TS assertions and isolated browser checks with controlled single/empty/disabled/error responses (no billable requests).

## Output
Scoped diff, verification results and explicit limitations.

## Stop Rules
Stop for conflicting concurrent changes, credentials, out-of-scope API or production dependencies.
