# Canvas: Sub2API Seedance compatibility

## Scope and acceptance

- Read-only gateway contract: Sub2API `fdbbacaa5`, `docs/seedance-api.md`, its public OpenAPI and gateway handlers. Use explicit published model IDs; pricing rows, arbitrary aliases and unknown models are not profiles.
- Route the four priced Ark models to native create/query and the six listed `sd_*_special` models to V2 create/query; keep existing APIMart model IDs and routing unchanged. Stop on canceled/expired/failed tasks and require a video URL on success. No automatic paid POST retries.
- Canvas must reflect resolution, duration, ratio, audio and output-format limits. Preserve the existing connected-image workflow; Ark uses typed content and V2 requires a public signed image URL from the existing authorized download path. No new video/audio upload controls or asset publishing.
- Run native Seedance only under the existing user-bound API Key mode. Fail before any reservation on the independent site's Studio mode; do not change Studio billing, team settlement, auth policy or Sub2API files. Do not make real paid calls, deploy or commit.
- Allowed: Canvas video controls/helpers, existing video creation routes and executor, focused tests and this task record. Preserve unrelated dirty changes and Task-037 status.
- Acceptance: mocked gateway POST/GET with exact bodies and auth, duplicate/local rejection and legacy cases; frontend profile assertions, build/lint, and browser UI if available.

## Pre-build scope review

The gateway's V2 route requires a real user API Key and handles billing independently. Ark's Studio-context usage charge is skipped by Sub2API, so routing the native profiles through the existing Studio image-price reservation would not verify the real video price. This contract keeps that integration out of scope and explicitly rejects that mode before submit. The current work is a local incremental change, not a dispatch of the in-progress Task-037 sprint.

## Local verification — 2026-12-08

- `go test ./...` passed. Mock gateway coverage includes Ark/V2 request and response contracts, quote filtering, authorized V2 reference images, terminal states, duplicate submission protection, and rejection before Studio reservation.
- The frontend build and lint passed (two existing Beads hook warnings). Canvas profile assertions passed. A Chromium smoke test with mocked API responses verified Ark/V2 model switching, quote-filtered resolutions, Ark automatic duration/4K/MOV/audio, V2's 15-second cap, outgoing payloads, and unknown model filtering.
- `git diff --check` passed for the changed tracked paths. No Sub2API files or unrelated Task-037 files were changed for this task.
- The user approved submitting and pushing this Canvas-only change after reviewing the mock preview. That approval does not cover a deployment or paid calls. Real upstream generation, playback of the resulting video, and charge verification on an authorized user-bound Sub2API Key remain unverified.
