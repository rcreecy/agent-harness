# Evidence, knowledge and acceptance

Evidence is not a conversation summary. A completion claim is never equivalent to a verified acceptance result. This specification adopts the source/revision discipline of winbin-mcp and the separation of working context from durable observations highlighted by Norma.

## Assurance classes

| Class | Meaning | Eligible use |
|---|---|---|
| CLAIM | Agent/operator text or asserted result | Leads, checkpoints, semantic notes; not alone for mandatory execution gate |
| OBSERVED | Collector observed native event/command status with provenance | Applicable operational gate if collector and coverage satisfy policy |
| ARTIFACT | Bounded stored bytes with verified digest and producer metadata | Inspectable artifact; integrity only, not truth or independence |
| INDEPENDENT | Independently produced result with independently established provenance (e.g., authorized CI readback for exact revision) | Gate requiring independent execution, subject to trust source and coverage |
| FIXTURE | Synthetic input/output or simulated failure | Test of mechanics; never actual runtime/host capability evidence |

An evidence record can have artifact storage plus assurance class; artifact digest does not elevate trust. Independent reviewer *process* (separate native session, separate checkout and fresh evaluation) is distinguishable from authenticated independent authority. Same-user role labels, local CLI fields and signed-looking receipts are not cryptographic identity. A mandatory strong independence gate remains UNKNOWN unless a trusted source outside the shared identity actually establishes it. Use explicit human decisions or external CI where applicable; never claim CI proves all semantic correctness.

## Evidence schema

`evidence_id`, `project_id`, `task_id`, `assignment_id`, `generation`, `kind`, `assurance`, `producer_type`, `producer_ref`, `collector_version`, `observed_at`, `recorded_at`, `revision_context`, `artifact_refs[]`, `result` (structured code/status), `limitations[]`, `coverage`, `source_ref`, `sensitivity`, `supersedes` (optional). `artifact_refs` includes sha256 (raw stored bytes), byte length, media type and storage reference (not arbitrary user path). Git revision context includes repository identity, full algorithm-qualified commit ID, tree ID if obtainable, clean/dirty indicator, base/head for PR gates, relevant input/build configuration digest, and optional workspace snapshot identity. Do not claim test on commit if working tree differs; capture explicit dirty snapshot and require rerun or verified applicability for commit acceptance. A source proof is recorded as review evidence, not test execution. Store raw data only when specifically authorized, with bounds and redaction before persistence when possible. No sensitive source or logs in public comments.

### Capture and verification

For a required command test, prefer an explicitly authorized deterministic collector or CI readback rather than parsing model prose. Record command identity/arguments (redacted), cwd, runtime version, start/end time, exit status actually available, bounded stdout/stderr artifact digest and truncation flags. Use separate stream bounds and terminate the collector's own child only where it owns that process; do not kill native Desktop processes. Tool hook output may be model-facing text, not independently observed OS exit code; classify accordingly. Do not add a general-purpose shell-execution MCP endpoint. If deterministic local check is necessary, implement a narrow allowlisted test recipe with explicit authority, or use existing native CLI and mark weaker provenance. Never execute captured artifacts. Verify bytes on read when relevant; tamper/corrupt/missing -> gate UNKNOWN/FAIL as applicable and quarantine. SQLite and files under same OS identity are not tamper-proof; hash checks and append-only application API provide integrity detection, not malicious-user immutability.

## Acceptance gates

Each mission/task contract defines gate ID, type, requirement, exact applicability, required assurance, predicate, required source(s), and whether mandatory. Deterministic types initially: required evidence existence + assurance; expected structured test result; exact revision match; zero unresolved material findings; budget/authority valid; handoff/ownership reconciled. Semantic gates (design adequacy, correctness beyond automated checks) require documented review with scope, proof and limitations. Never evaluate arbitrary expressions or execute task-provided code to decide acceptance. Unsupported predicate type -> invalid contract, not auto-PASS.

Results `PASS`, `FAIL`, `UNKNOWN`, or `NOT_APPLICABLE` only if contract expressly permits and reason recorded. Required gate must PASS or explicitly allowed N/A; missing/incomplete/truncated evidence cannot pass. On any new head, base, policy, contract or relevant artifact change, invalidate affected approval. Preserve prior receipts for audit. Evaluation is read-only; commit acceptance atomically only after rechecking current versions and authority, no unresolved relevant P0/P1 or material unknown. Do not accept on budget exhaustion. Task completion does not imply mission completion or external merge authority.

### Committed artifact gate

`COMMITTED_ARTIFACT` applies when the operator knows the expected bytes for one deliverable. `task admit-artifact` records the exact Git path and SHA-256 with the task. `task verify-artifact` reads a regular blob at that path in the exact commit, checks the digest and records an `OBSERVED` result alongside acceptance. It reads local Git objects with a bounded byte count. It uses fixed Git operations, so the working-tree file and configured content filters do not define the result.

This gate covers an ordinary local repository with its own object store. The verifier rejects linked worktrees, alternate object stores, repository config includes, and nonregular tree entries. It observes and rechecks HEAD near acceptance. An external Git writer can still move HEAD after the last check. The durable evidence applies to the recorded commit. This gate covers byte verification. General test execution and independent semantic review have separate evidence requirements.

`task prepare-artifact` prepares a local candidate from a quiescent writer's working file for the current handoff. It uses an isolated index, compares the raw bytes to the pinned digest, and rechecks the candidate’s single changed path and committed blob. It writes Git objects and emits a candidate ID. Only verification after integration records acceptance evidence. [Operator workflow](OPERATIONS.md#verify-a-committed-artifact) · [Git update-index](https://git-scm.com/docs/git-update-index) · [Git hash-object](https://git-scm.com/docs/git-hash-object)

### Git/CI profile (M4, read-only external integration)

Generalize winbin-mcp's base/head receipt: record exact repo, PR/branch, full reviewed base and head, reviewer session provenance, review coverage, findings and actual CI run/job IDs. Check current remote state from authorized read-only API/CLI, not comments. Validate actual PR integration test revision/ancestry and required jobs; skipped/cancelled/neutral/missing are not successful. Local builds may be sufficient for a local-only task but not a required remote CI gate. A new base/head invalidates old receipt by default; only a documented independent applicability proof allows a specific finding proof to carry forward. Do not merge automatically; a future merge feature would need native protection, actual reviewed-head guard and explicit base-race treatment. A `--match-head-commit` guard is not atomic base fencing. Post-merge main CI is a separate gate in applicable contracts, not inferred from PR checks. No need to implement a full GitHub client before local acceptance works.

## Findings and knowledge

Record stable finding ID, severity (P0-P4), confidence (`REPRODUCED`, `SOURCE_PROOF`, `PROBABLE`, `HYPOTHESIS`), invariant/requirement, exact source revision, expected/actual, reachability, impact, minimal reproduction/evidence, minimum remediation, regression criterion, owner and next trigger. Deduplicate root causes; findings transition per DOMAIN. Probable material mandatory uncertainty blocks on missing evidence, not falsely confirmed defect. Verify repair against original failure and relevant current revision; closure administrative only after verification. Nonblocking findings do not stop acceptance except explicit contract. Keep an escape ledger for defects missed by earlier gates; add targeted regression for root cause where material.

Knowledge categories: FACT, DECISION, INVARIANT, DEFECT, HYPOTHESIS, PROCEDURE. Record scope, provenance/evidence, confidence, validation status, version, author/provenance and supersession. Hypothesis remains proposed until reviewed; duplicate claims do not increase assurance. Initially use bounded SQLite indexed text lookup; full-text search only if justified by measured need. No vector DB, automated memory extraction or storing full transcripts. Retrieval is read-only and scope-limited. Knowledge never overrides requirements or authority.
