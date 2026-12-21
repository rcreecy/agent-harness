# Portable coordinator inspection

The repository-owned skill lives in [harness](skills/harness/SKILL.md) outside automatic discovery directories. It is optional. No package is installed by building Agent Harness.

After a separately authorized setup, copy the harness directory to the approved coordinator project-local skill directory supported by the installed Codex version. Use the native skill discovery UI to confirm selection; remove only this copied directory to opt out. Do not install globally or edit an active coordinator configuration during this development track. Actual Desktop discovery remains untested.

In a fresh authorized coordinator chat, invoke $harness or ask for status in plain language. The skill first checks advertised reads and the configured project and then the delegated mission. A project-only connection can report permitted project facts. The existing coordinator enrollment path is required for mission inspection.

The source MCP catalog adds coordinator_director_briefing in the standard JSON envelope. On a stable connection, pass grant_version from coordinator_context as required by the advertised schema. Request no other arguments. The result includes brief, typed evidence, activity, blockers, decisions and recovery references. The observations are separately scoped reads rechecked against the original mission and dispatch epoch. They are not a serializable cross-runtime snapshot.

No unrestricted CLI database read is added. Use the existing bound MCP surface for mission data. Fixture renderings and reports run through Go tests. The skill does not execute even when asked to approve and run. The existing operator and coordinator commands remain the execution surfaces.


Use coordinator_director_plan for an explicit draft, with outcome, exclusions, deliverables, success_criteria, ordinary_workspaces, repair_workspaces, repair_allowance, capture_snapshots, execution_slots and provisions. Optional team_name and team_version pin the existing definition. The forecast never reserves resources or grants authority. See the [local verification handoff](development/director-ux/04-execution.md) for examples, fixture evidence and the separate attended gate.
The existing executable's usage is available by running the source command `go run -mod=readonly ./cmd/agent-harness` with no arguments. It lists the existing doctor, status, coordinator and other verbs and exits with usage status 2. To render the synthetic mobile briefing and Markdown without a configured project, run `go test -mod=readonly -count=1 ./internal/mcp -run '^TestDirector(BriefingProjection|HealthAndReport)$' -v`. Existing operator CLI semantics are unchanged.
## Director UX v1.1

The same two read-only tools keep their argument schemas. The briefing adds ordered attention, per-workstream outlook, separate advisory proposals and human-readable five-line output. The plan shows a labeled base/repair contingency estimate and an independently checked lower-peak alternative where available. A draft does not imply actual assignment or reviewer independence. Registered wake metadata is not current scheduler observation. Exact native decisions, historical disposition, protected acceptance and cleanup continue through existing governed surfaces. U14 is deferred; do not install the skill or initiate a connected trial without a separate instruction.