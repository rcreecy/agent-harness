# ADR-020 — Capture-time identity for open-ended Git work

Accepted for implementation and disposable local validation. Production activation and external project enrollment require a separate decision. Existing tasks and the attended calculator retain the known-answer policy.

## Current digest contract

| Boundary | Current assumption |
|---|---|
| Admission | The software reference and ordinary committed-artifact admission require an immutable path and trusted expected SHA-256. Workflows pin the policy before task creation and dispatch. [Software reference](../../internal/store/team_reference.go#L17) · [Ordinary admission](../../internal/store/coordinator_control.go#L660) · [Policy validation](../../internal/store/committed_artifact.go#L377) |
| Capture | Candidate construction recomputes the exact working file digest, compares it to the pinned expectation, and verifies the candidate against the approved base. Capture binds the task version, assignment generation, path, digest and exact revision. [Candidate construction](../../cmd/agent-harness/artifact_candidate.go#L99) · [Capture reservation](../../internal/store/workspace_artifact_capture.go#L294) |
| Review | Snapshot preparation binds review to the preserved revision or exact accepted combined revision. Protected attestation verifies the actual revision and submitted report independently. A changed upstream revision requires a different binding. [Snapshot readback](../../internal/store/workspace_capture_snapshot.go#L102) · [Protected review](../../cmd/agent-harness/review_approval.go#L76) |
| Integration | The integration record carries input revisions and an exact checked candidate. Acceptance binds retained digest and size. Promotion verifies the target revision and uses a ref compare-and-set. [Integration acceptance](../../internal/store/integration_accept.go#L88) · [Promotion](../../cmd/agent-harness/integration.go#L566) |
| Replay | Pre-acceptance capture replay requires the original task version, assignment, generation, path and digest. Accepted replay uses the recorded accepted assignment. Git readback independently verifies the preserved revision and bytes. [Capture replay](../../internal/store/workspace_artifact_capture.go#L186) · [Replay verification](../../cmd/agent-harness/workspace_artifact.go#L123) |

## Opt-in policy

Define a separate versioned Git artifact policy. The Director explicitly delegates it for specific tasks. Before dispatch, pin the repository and approved base, exact allowed paths and file modes, change budget, and named behavioral checks. A profile or worker claim cannot select this policy or update those limits.

At exact native handoff, verify terminality and workspace ownership. Inspect the candidate against the frozen scope. Reject tracked or untracked changes outside the frozen scope and reject unauthorized file modes. Independently compute the captured blob digests and bind them with the task, assignment, generation, base, candidate revision and policy version. Keep the candidate immutable and unaccepted. Any worker-supplied digest must agree with the captured content. That agreement identifies content.

Require an independently attested verdict and applicable check results on the captured revision before acceptance. Bind the review to the manifest and exact candidate, and preserve the attestation and failed findings. Apply existing protected integration and promotion controls. Check applicable behavior on the exact combined revision and verify the target again before promotion. Changes to base, candidate, digest, policy or integration revision require the corresponding fresh verification and attestation. Preserve uncertain native or Git effects for reconciliation.

Exact replay returns the recorded observation or disposition after checking its binding. A direct `coordinator_verify_artifact` replay uses the original handoff version and exact revision. It rechecks the retained candidate and acceptance evidence, including after cleanup and mission completion. A replay cannot replace a manifest, reuse a decision for another generation, or promote again after an ambiguous result.

## Acceptance matrix

| Fixture | Required result |
|---|---|
| Unauthorized changes | Capture refuses an out-of-scope path, mode or extra file. There is no accepted artifact or promotion, and workspace custody remains recorded. |
| Revision changed after review | Acceptance refuses the new revision even when it contains the same selected bytes. A new capture and review bind the new revision. |
| Wrong digest | A mismatch between worker claim, computed bytes or recorded manifest blocks capture, or blocks later verification if observed during replay. |
| Stale attestation | A different task version, assignment generation, scope manifest or review record cannot authorize acceptance or promotion. |
| Combined revision drift | A changed integration candidate or target invalidates readiness. The exact candidate is reverified and the protected promotion check must pass again. |
| Exact replay and existing policy | Exact replay retains the same evidence and outcome without a new effect. Known-answer admission still rejects an absent or wrong digest. |

## Implementation status

The disposable coordinator opt-in is `coordinator enable --allow-open-ended-git` alongside the existing team artifact, Git worktree capture, pinned base, and snapshot reviewer delegations. Admission selects `artifact.open_ended` explicitly. Version 1 admits at most eight named repository-relative paths, with mode `100644`, a changed-file count and aggregate byte limit, and named behavioral checks. It supports adding and modifying files. The scope excludes deletion, mode changes and symlinks. The writer hands off a report. Candidate capture measures the changed file identities independently.

The pre-acceptance capture reviewer observes the exact measured snapshot. Protected `task approve-review` requires one `--passed-git-check` for every frozen check ID on that revision. The separate software v2 validation stage retains its existing post-acceptance role.

An open-ended integration acceptance grant MUST include a pinned recipe. Only a passing observation from `coordinator_integration_check` under the current recipe grant can mark an open-ended integration candidate VERIFIED. Direct acceptance of a protected open-ended capture still uses its exact-review policy.

See the [acceptance ledger](../development/CONTROL-PLANE-ACCEPTANCE.md#adr-020-disposable-capture-and-review). Disposable integration supports a single pending open-ended source worktree or a protected repair on the left with one pending open-ended peer on the right. The pair MUST have disjoint measured paths and at most eight distinct check IDs across both scopes. Integration MUST retain every measured file at the exact combined revision, pass the currently pinned independent recipe there, and record protected promotion with every approved `--passed-git-check`. A pending promotion fences direct acceptance of the source. Integration acceptance locks the source, combined and target refs while checking the exact files. A software v2 validator can consume the accepted combined revision in a fresh read-only snapshot after the source workspace is removed. Protected `task authorize-capture-repair --open-ended` reuses the rejected capture scope. It requires an exact settled failed review and admits one fresh repair without a predicted digest. Protected closeout requires changed measured bytes, a fresh review, the preserved original and corrected refs, and explicit permission to rebind pending dependents. An ordinary fresh Git writer can retrieve one measured direct prerequisite file per delivery-status request using the accepted evidence ID and exact repository-relative path. Acceptance of an open-ended repair pair MUST retain the repair's original protected acceptance and bind the pending peer to the promoted revision.

## Disposable software v2 example

Use the existing `implementation-engineer` and `code-reviewer` publications. Replace the base and profile versions below with the exact values from the disposable grant and profile catalog. Send this scope to `coordinator_team_publish_reference` under the open-ended delegation.

```json
{
  "name": "batch-calculator",
  "expected_version": 0,
  "reference": "software-development",
  "reference_version": 2,
  "agents_by_stage": {
    "implement": {"name": "implementation-engineer", "version": 1},
    "validate": {"name": "code-reviewer", "version": 1}
  },
  "artifact": {
    "open_ended": {
      "version": 1,
      "base_revision": "<approved disposable base>",
      "max_files": 5,
      "max_bytes": 4096,
      "paths": [
        {"path": "calculator.go", "mode": "100644"},
        {"path": "calculator_test.go", "mode": "100644"},
        {"path": "totals.go", "mode": "100644"},
        {"path": "totals_test.go", "mode": "100644"},
        {"path": "calculator-usage.md", "mode": "100644"}
      ],
      "checks": [
        {"id": "integer-sum", "requirement": "Add(13, -6) returns 7 and is covered by a repeatable test."},
        {"id": "batch-sum", "requirement": "Sum adds signed values, returns zero for an empty slice and has a usage example."}
      ]
    }
  }
}
```

Instantiate the returned definition revision with the objective to implement `Add` and `Sum` in separate source files, test signed and empty inputs, and document batch usage. The worker supplies a digest-free `COMMITTED_ARTIFACT` `UNKNOWN` handoff. Capture supplies the measured output. Independently test the exact snapshot using fixed inputs and assertions owned by the verifier. A passing worker-provided test alone cannot authorize approval. A failed report can supply the input to protected repair. Capture and review the repaired revision before closeout.

After protected review, check the exact integration revision and promote it under the existing operator control. Prepare the workflow validator from the accepted revision. An ordinary fresh Git successor can retrieve `totals.go` by the accepted evidence ID after the source workspace is removed. The `open-ended-integration` and `open-ended-repair` anonymous probes exercise these routes with fixture inputs and attestation. Start signed-in work only under a separately attended authorization.

The repair variant uses the same five-file scope and behavioral checks. Its initial fixture subtracts instead of adding. The independent check must observe `Add(13, -6) = 19, want 7` on the rejected snapshot before the fixture submits a failed report. For the corrected snapshot, it runs the same addition, signed batch, empty batch, and usage example checks before submitting a passing report. Use the [anonymous probe configuration](../development/CONTROL-PLANE-ACCEPTANCE.md#adr-020-disposable-capture-and-review) to reproduce these observations without a signed-in session.
