# Inspection references

Use only advertised read operations; grant-sensitive reads use the current context version where required.

| Mode | Allowlisted reads |
|---|---|
| Discovery | project_status, coordinator_context |
| Status and decisions | coordinator_director_briefing, coordinator_native_assignments, coordinator_approval_inbox, coordinator_task_neighborhood |
| Recovery diagnosis | coordinator_director_briefing, coordinator_native_assignments, coordinator_task_neighborhood, coordinator_integration_candidates |
| Planning | coordinator_director_plan, coordinator_teams, coordinator_team_definition, coordinator_agent_definitions, coordinator_agent_definition, coordinator_capacity_plan |
| Doctor and report | project_status, coordinator_context, coordinator_director_briefing |

Inspect exact references only in the authorized mission. Keep source time and collection time distinct. A truncated list supports lower bounds, not an assertion of absence. Suppress historical, expired or superseded requests from actionable counts. Report local blockage separately from mission closure; native wait retains its slot.

## Synthetic walkthroughs

- Fresh ordinary chat: “Where are we?” → project identity and activation facts only; request the configured coordinator connection.
- Pending initialization: “Where are we?” → ask for an outcome to draft; no admission.
- Status: “Three accepted tasks with evidence. One active turn. Review waits for tests. Unattended starts unconfirmed.”
- Recovery: “The recorded original receipt is present. The handoff remains unconfirmed. Inspect the original reservation. No recovery action ran.”
- Planning: “Three slots and seven total provisions requested; six provisions available. One provision short. Staggering alone cannot cover the budget.”
- Approval: “This inspection skill cannot authorize execution. The current ceiling is three; the requested four needs a delegation change. Use the existing protected operator route.”
- Unrelated coding: do not load this skill for ordinary editing, testing or debugging unconnected to Harness coordination.

These examples specify routing and meaning, not actual mission observations or proof of model selection.
