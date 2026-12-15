# Examples

`mission.example.json` illustrates semantic fields for a bounded local task. It is not an executable configuration, schema guarantee, authorization grant or actual project state. IDs are fabricated examples. Its missing deadline, example authority reference and `example_only` marker must prevent live admission. `DOCUMENTED_REVIEW_PROCESS` illustrates a semantic review requirement, not the `INDEPENDENT` evidence assurance class; the implementation must define its actual typed review predicate without elevating same-account assertions. The implementing agent should create valid local fixture contracts and a versioned JSON Schema as needed for its first vertical slice, then test admission/rejection. No example is permission to invoke native or scheduler actions.

## Publish and pin four specialists

Read the project's current agent definitions with `coordinator_agent_definitions`. Reuse an equivalent published profile by its exact name and version. When no equivalent exists, submit the corresponding object from [specialist-profiles.json](specialist-profiles.json) to `coordinator_agent_publish`. The example objects describe new names at version zero. Repeat an identical publication request to recover its first result. Use the actual current version for a deliberate update. Publishing a revision does not change task or workflow pins.

With the four new v1 pins and appropriate existing grants, these are `coordinator_team_publish_reference` arguments. The software digest is for the exact UTF-8 bytes `package calculator\n\nfunc Add(a, b int) int { return a + b }\n`.

```json
{
  "name": "calculator-delivery",
  "expected_version": 0,
  "reference": "software-development",
  "reference_version": 2,
  "artifact": {"path": "calculator.go", "expected_sha256": "cf349897263d8e8f872a51c182827e10936ece5b23d2d5a2d2a25d157cbdda3c"},
  "agents_by_stage": {
    "implement": {"name": "implementation-engineer", "version": 1},
    "validate": {"name": "code-reviewer", "version": 1}
  }
}
```

```json
{
  "name": "calculator-guide",
  "expected_version": 0,
  "reference": "technical-writing",
  "reference_version": 3,
  "agents_by_stage": {
    "draft": {"name": "technical-writer", "version": 1},
    "edit": {"name": "technical-editor", "version": 1},
    "revise": {"name": "technical-writer", "version": 1},
    "validate": {"name": "technical-editor", "version": 1}
  }
}
```

Pass the returned workflow name and version to `coordinator_team_instantiate`, with a stable request ID, team name and bounded objective. Use a disposable mission. Keep the protected capture review before acceptance and validate the accepted combined revision after integration. In the writing reference, the draft and revised files use artifact directories. Edit and validation use distinct read-only snapshots. The editor receives the exact approved shares. The examples set no runtime preferences and grant no permissions.

The Git example is a known-answer fixture. Open-ended work needs a versioned artifact policy with predeclared path scope and behavioral checks, verified capture of the exact candidate and digest, protected independent attestation and exact integration verification. Keep the existing pinned-digest policy. The [proposed policy and test matrix](../docs/decisions/020-open-ended-git-artifacts.md) await a Director decision.

Use these reserve specialties as selection guidance when work needs their distinct output contract. The examples publish only the first four profiles.

| Specialty | Select for | Expected result |
|---|---|---|
| Requirements analyst | Ambiguous objective | Testable outcomes, assumptions and unresolved decisions |
| Principal architect | Cross-component choice | Options, recommendation and migration consequences |
| Test engineer | Missing behavioral coverage | A regression check that fails on the broken baseline |
| Acceptance validator | Behavioral risk | Requirement-by-requirement results and unverified behavior |
| Evidence auditor | Disputed claim | A source-to-claim assessment at the exact revision |
| Research analyst | Unresolved fact | Attributed sources, alternatives and uncertainty |
| Release engineer | Packaging or integration | Reproducible candidate and rollback notes |
| Reliability engineer | Recurring failure | Reproduction, corrective artifact and measured improvement |

## Inspect a task neighborhood

Call `coordinator_task_neighborhood` on the scoped coordinator. Replace the illustrative task ID with the actual integration task ID.

```json
{"task_id":"D","direction":"inputs","depth":2,"relations":["DEPENDS_ON","PINS"],"limit":24}
```

In the diamond fixture, D depends on B and C. Both depend on A. The returned task nodes are D, B, C and A, with one node for A and four edges. A pinned D also includes a node such as `profile:implementation-engineer@1` and its exact `PINS` edge. Direction `consumers` at A with one hop returns B and C with the edges still pointing toward A. If the scope exceeds the cap, `truncated` is true and the response includes a narrowing hint.

To check an accepted Git output after worktree cleanup, include `ACCEPTED_WITH`. An edge with `from: "task:D"`, `rel: "ACCEPTED_WITH"` and `to: "evidence:E"` carries the recorded acceptance event and revision. Use the actual task and evidence IDs with `coordinator_read_committed_artifact` under its existing grant to verify the retained path, digest and bytes. A task node with `acceptance_status: "EVIDENCE_UNATTRIBUTED"` records an accepted disposition whose evidence cannot be attributed. An evidence node with `assurance: "CLAIM"` and only a `SUPPORTS` edge establishes that a claim was recorded. Returned task nodes can carry a current `blocker.unblock_condition`. Older assignment nodes have `prior_generation: true`. Use `coordinator_context` and native assignment readback for receipt recovery and custody.
