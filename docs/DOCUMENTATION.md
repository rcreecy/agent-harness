# Documentation maintenance · v1.0

Before implementation, identify the reader's task and the claims this change could invalidate. Check setup, commands, defaults, interfaces, architecture, diagrams, guarantees, limitations and prior evidence. Follow local authority, role, security and release rules. This process grants no new permissions.

## Finish the change

1. The implementer updates affected contracts, decisions, operator instructions and examples with the change. Record evidence at verification boundaries. Verify instructions against the actual revision in an allowed environment. Record skips and untested conditions. Never run a restricted live operation to satisfy this check.
2. If a public explanation could mislead, commit one public-safe JSON file per change under `docs/handoffs/<unique-slug>.json` using the example below. Pin the implementation commit first, then add the handoff. Refresh it if the implementation changes. Keep the source reachable or reconcile its replacement after a squash. Never put drafts, private paths, raw logs or sensitive details in public Git history.
3. Include one or more lines in the PR body or authorized checkpoint report. Replace the example text. Use one line per outcome. STAGED requires a changed handoff. DEFERRED requires an accountable owner and tracking issue. Correct unsafe or materially false instructions before acceptance. BLOCKED and DEFERRED remain open.

```text
Docs: UPDATED | README.md now describes the new default.
Docs: STAGED | docs/handoffs/example.json
Docs: UNCHANGED | Only fixture names changed. Output and instructions are identical.
Docs: DEFERRED | coordinator | #123 | Reconcile older illustrations.
Docs: BLOCKED | The required device is unavailable.
```

4. The reviewer compares the final diff with the assessment, follows evidence links and checks at least one plausible mistaken conclusion. Recheck after relevant edits. Record revision, actual checks, unresolved limits and reviewer identity under local rules. Never infer independent review from CI. The coordinator reconciles overlapping edits and tracks outstanding items through closure. The watchdog flags omissions at milestones, releases and weekly review. With no PR, preserve the same record in the existing project ledger.

## Writing and evidence

Start with what the reader can decide or do. Define unfamiliar terms, explain the mechanism with a concrete example and state what could change the conclusion. Preserve contrary evidence, attribution and uncertainty. Include a text explanation for visuals. Leave personal judgment and publication to the author. Suggest research only when a finding teaches something beyond progress.

Classify each material claim. Proposed means design only. Implemented means code exists. Verified means named checks passed under recorded conditions. Demonstrated means observed in the stated environment. Qualified requires explicit acceptance criteria met for that scope. Unsupported means explicitly unavailable or excluded. Unknown means insufficient evidence. A fixture cannot establish live qualification.

## Handoff example

Synthetic only. Replace every value with project evidence. Use a repository-relative tracked evidence file at the source commit. Routes must belong to the project. Record corrections in a new handoff with a reference to the earlier one. Preserve history.


```json
{
  "version": 1,
  "project": "agent-harness",
  "revision": "0123456789abcdef0123456789abcdef01234567",
  "evidence": "README.md",
  "pages": [
    "/projects/agent-harness/architecture/"
  ],
  "before": "A task diagram omitted pause.",
  "after": "The operator can pause a disposable local task.",
  "status": "verified",
  "conditions": "Local fixture with one task",
  "limitations": "No connected recovery trial.",
  "question": "What happens to a paused task?",
  "visual": true,
  "research": false
}
```

Run the advisory check with Node 24, full Git history and GITHUB_EVENT_PATH pointing to the pull_request event JSON. See .github/documentation.json for starting points. CI checks structure and evidence existence. Reviewers judge accuracy and completeness.
