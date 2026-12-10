"""Check native MCP discovery and readback in disposable workspaces."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import time
import uuid


Probe = runpy.run_path(str(Path(__file__).with_name("probe-native-control.py")))["Probe"]
DELEGATED = {
    "coordinator_context", "coordinator_task_admit", "coordinator_set_concurrency",
    "coordinator_task_set_priority", "coordinator_task_block", "coordinator_task_unblock",
    "coordinator_workstreams", "coordinator_workstream_create", "coordinator_workstream_set_hold",
    "coordinator_integration_candidates",
    "coordinator_workspace_history",
    "coordinator_review_artifact",
    "coordinator_teams", "coordinator_team_definition", "coordinator_team_publish", "coordinator_team_instantiate",
    "coordinator_team_publish_reference",
    "coordinator_team_set_state",
    "coordinator_agent_definitions", "coordinator_agent_definition", "coordinator_agent_publish",
}
READ_TOOLS = {"project_status", "status_get", "task_get", "knowledge_query"}


def checked_output(args, *, cwd=None, env=None, timeout=10):
    return subprocess.check_output(args, cwd=cwd, env=env, timeout=timeout, text=True, encoding="utf-8").strip()


def start_thread(client, cwd):
    thread = client.rpc(
        "thread/start", cwd=str(cwd), sandbox="read-only", approvalPolicy="on-request",
        ephemeral=True,
    )["thread"]
    uuid.UUID(thread["id"])
    if thread["status"]["type"] != "idle" or Path(thread["cwd"]) != cwd:
        raise RuntimeError("runtime did not confirm an idle thread in the requested workspace")
    return thread["id"]


def discover(client, thread, name):
    result = client.rpc(
        "mcpServerStatus/list", threadId=thread, serverName=name,
        detail="toolsAndAuthOnly", limit=10, allow_error=True,
    )
    if "error" in result:
        return {"error": result["error"], "message": result["message"]}
    items = result["data"]
    if len(items) == 0:
        return {"found": False}
    if len(items) != 1 or items[0]["name"] != name or result.get("nextCursor") is not None:
        raise RuntimeError("unexpected native MCP discovery page")
    server = items[0]
    return {
        "found": True, "auth": server.get("authStatus"), "tools": sorted(server["tools"]),
        "initialized": server.get("serverCapabilities") is not None,
    }


def read_tool(client, thread, server, tool, arguments=None):
    result = client.rpc("mcpServer/tool/call", threadId=thread, server=server, tool=tool, arguments=arguments or {})
    content = result["content"]
    if result.get("isError") or len(content) != 1 or content[0].get("type") != "text":
        raise RuntimeError(f"native read-only {tool} did not return a text result")
    return json.loads(content[0]["text"])


def write_fixture(exe, worker, workspace, env, tool, arguments):
    requests = (
        {"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
            "protocolVersion": "2024-11-05", "capabilities": {},
            "clientInfo": {"name": "lab-fixture", "version": "1"},
        }},
        {"jsonrpc": "2.0", "method": "notifications/initialized"},
        {"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": tool, "arguments": arguments}},
    )
    command = [str(exe), "mcp", "--coordinator-root", str(worker), "--grant-version", "1"]
    result = subprocess.run(command, cwd=workspace, env=env, timeout=10, check=True, capture_output=True,
                            input="\n".join(map(json.dumps, requests)) + "\n", text=True, encoding="utf-8")
    response = [packet["result"] for packet in map(json.loads, result.stdout.splitlines()) if packet.get("id") == 2]
    if len(response) != 1 or response[0].get("isError"):
        raise RuntimeError(f"isolated stdio fixture did not complete {tool}")


def run_probe(root, source, report, pending, amend, verify_artifact, team_artifact=False):
    codex = shutil.which("codex")
    if not codex:
        raise RuntimeError("codex must be on PATH")
    exe = root / "agent-harness.exe"
    checked_output(["go", "build", "-trimpath", "-o", str(exe), "./cmd/agent-harness"], cwd=source, timeout=60)
    report["build_sha256"] = hashlib.sha256(exe.read_bytes()).hexdigest()
    report["version"] = checked_output([codex, "--version"])
    report["go"] = checked_output(["go", "version"])
    report["source_head"] = checked_output(["git", "rev-parse", "HEAD"], cwd=source)
    report["source_has_uncommitted_changes"] = bool(
        checked_output(["git", "status", "--porcelain"], cwd=source)
    )

    worker = root / "worker"
    state = root / "local"
    codex_home = root / "codex"
    for directory in (worker, state, codex_home):
        directory.mkdir()
    allowed = {"SYSTEMROOT", "WINDIR", "COMSPEC", "PATH", "PATHEXT"}
    env = {key: value for key, value in os.environ.items() if key.upper() in allowed}
    env.update(CODEX_HOME=str(codex_home), LOCALAPPDATA=str(state), APPDATA=str(state), TEMP=str(root), TMP=str(root))
    git_path = shutil.which("git")
    if not git_path:
        raise RuntimeError("Git must be on PATH")
    git = str(Path(git_path).resolve(strict=True))
    git_env = dict(env, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull, GIT_ALLOW_PROTOCOL="")
    checked_output([git, "init", "-q", str(worker)], cwd=root, env=git_env)
    lab_env = dict(env)
    host_local = root / "host-local"
    host_local.mkdir()
    env["LOCALAPPDATA"] = str(host_local)

    def lab(*args):
        return json.loads(checked_output([str(exe), *args], cwd=root, env=lab_env))

    manifest = lab("bootstrap", "--project-root", str(worker), "--profile", "disposable")["result"]["manifest"]
    state_root = Path(manifest["state_root"])
    workspace = state_root / "coordinator-1"
    lab_env["AGENT_HARNESS_DB"] = str(state_root / "agent-harness.db")
    mission_args, artifact = [], None
    if verify_artifact:
        artifact_path = "verified-artifact.txt"
        content = b"Agent Harness artifact probe\n"
        (worker / artifact_path).write_bytes(content)
        checked_output([git, "add", "--", artifact_path], cwd=worker, env=git_env)
        checked_output([git, "-c", "user.name=Agent Harness Fixture", "-c", "user.email=fixture@example.invalid",
                        "-c", "commit.gpgSign=false", "commit", "--quiet", "-m", "Artifact fixture"], cwd=worker, env=git_env)
        revision = checked_output([git, "rev-parse", "HEAD"], cwd=worker, env=git_env)
        artifact = lab("task", "admit-artifact", "--project-root", str(worker), "--objective", "Verify a committed fixture",
                       "--path", artifact_path, "--sha256", hashlib.sha256(content).hexdigest(), "--confirm")
        mission_args = ["--mission", artifact["mission_id"], "--artifact-git", git]
        if team_artifact:
            mission_args.append("--allow-team-artifact-admission")
    elif not pending:
        mission = lab(
            "task", "admit", "--project", manifest["project_id"], "--objective",
            "Inert native tool discovery fixture", "--gate", "TEST", "--confirm",
        )["mission_id"]
        mission_args = ["--mission", mission]
        if amend:
            mission_args.append("--allow-objective-amendment")
    # Trust only these two disposable paths in the child process's separate home.
    # Keep request-time approval on-request and never begin a turn.
    config = "\n".join(
        f"[projects.{json.dumps(str(path))}]\ntrust_level = \"trusted\"\n"
        for path in (worker, workspace)
    )
    (codex_home / "config.toml").write_text(config, encoding="utf-8")
    command = [
        codex, "app-server", "--listen", "stdio://",
        "--disable", "apps", "--disable", "hooks", "--disable", "plugins",
        "-c", 'cli_auth_credentials_store="file"',
        "-c", 'openai_base_url="http://127.0.0.1:0/v1"',
    ]
    deadline = time.monotonic() + 35
    with subprocess.Popen(
        command, cwd=worker, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL, text=True, encoding="utf-8",
    ) as process:
        client = Probe(process, deadline)
        try:
            hello = client.rpc(
                "initialize", clientInfo={"name": "agent_harness_coordinator_mcp_probe", "version": "0.1.0"},
                capabilities={"experimentalApi": False},
            )
            if Path(hello["codexHome"]) != codex_home:
                raise RuntimeError("app-server did not confirm the disposable home")
            client.send("initialized", {})
            account = client.rpc("account/read", refreshToken=False)
            if account["account"] is not None or account["requiresOpenaiAuth"] is not True:
                raise RuntimeError("app-server must be unauthenticated")
            report["account"] = None
            worker_thread = start_thread(client, worker)
            enrollment_thread = start_thread(client, worker)
            report.update(worker_thread=worker_thread, enrollment_thread=enrollment_thread)
            enrollment = lab("enroll", "self", "--project-root", str(worker), "--session", enrollment_thread)
            lab("activate", "approve", "--project-root", str(worker), "--code", enrollment["approval_code"])
            grant = lab(
                "coordinator", "enable", "--project-root", str(worker), *mission_args,
                "--expected-version", "0", "--max-concurrency", "2", "--confirm",
            )
            if Path(grant["coordinator_workspace"]) != workspace or grant["grant"]["session_id"] != enrollment_thread:
                raise RuntimeError("wiring disagrees with the CLI grant")
            mission = grant["grant"]["mission_id"]
            coordinator_thread = start_thread(client, workspace)
            report["coordinator_thread"] = coordinator_thread
            report["worker"] = discover(client, worker_thread, "agent_harness")
            report["coordinator"] = discover(client, coordinator_thread, "agent_harness_control")
            report["worker_delegated_negative"] = discover(client, worker_thread, "agent_harness_control")
            report["coordinator_cooperative_negative"] = discover(client, coordinator_thread, "agent_harness")
            snapshot = read_tool(client, coordinator_thread, "agent_harness_control", "project_status")
            worker_snapshot = read_tool(client, worker_thread, "agent_harness", "project_status")
            context = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_context")
            report["workstream_readback"] = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_workstreams")
            report["scoped_readback"] = (
                snapshot["project_id"] == worker_snapshot["project_id"] == context["project_id"] == manifest["project_id"]
                and snapshot["task_states"].get("READY", 0) == (0 if pending else 1)
                and snapshot["activation_mode"] == worker_snapshot["activation_mode"] == "MANUAL"
                and snapshot["dispatch_mode"] == worker_snapshot["dispatch_mode"] == "ENABLED"
                and snapshot["scheduler"] == worker_snapshot["scheduler"] == {
                    "recorded_check": "UNKNOWN", "registration": "NONE_RECORDED",
                    "autonomous_continuation": "NO_RECURRING_WAKE_RECORDED",
                }
                and snapshot["native_delivery"] == {"status": "LOCAL_STATE", "states": {}}
                and snapshot["hook_observation"] == {"coverage": "UNKNOWN"}
                and context["mission_id"] == mission and context["grant_version"] == 1
                and context["available"] and context["initialization_pending"] == pending
            )
            if pending:
                initialized = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_initialize", {
                    "request_id": "native-catalog-fixture", "objective": "Verify coordinator catalog continuity",
                })
                report["catalog_stable_after_initialization"] = (
                    discover(client, coordinator_thread, "agent_harness_control") == report["coordinator"]
                )
                activated = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_context")
                report["native_readback_after_initialization"] = (
                    activated["mutations_available"] and not activated["initialization_pending"]
                    and activated["mission_id"] == initialized["mission_id"] == mission and activated["mission_state"] == "ACTIVE"
                )
                lane = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_workstream_create", {
                    "request_id": "native-catalog-lane", "name": "Planning lane", "objective": "Verify dispatch hold readback",
                })
                lane_id = lane["workstream_id"]
                admitted = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_task_admit", {
                    "request_id": "native-catalog-task", "objective": "Prepare the disposable planning lane",
                    "required_gate": "TEST", "role": "implementation", "workstream_id": lane_id,
                })
                held = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_workstream_set_hold", {
                    "workstream_id": lane_id, "expected_version": 0, "held": True,
                })
                hold_listing = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_workstreams")
                released = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_workstream_set_hold", {
                    "workstream_id": lane_id, "expected_version": held["hold_version"], "held": False,
                })
                release_listing = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_workstreams")
                report["native_workstream_hold"] = {
                    "held": held, "released": released,
                    "readback_confirmed": (
                        len(hold_listing["items"]) == len(release_listing["items"]) == 1
                        and hold_listing["items"][0]["workstream_id"] == release_listing["items"][0]["workstream_id"] == lane_id
                        and hold_listing["items"][0]["held"] is True and hold_listing["items"][0]["hold_version"] == 1
                        and release_listing["items"][0]["held"] is False and release_listing["items"][0]["hold_version"] == 2
                        and hold_listing["items"][0]["task_counts"] == release_listing["items"][0]["task_counts"] == {"READY": 1}
                    ),
                }
                task_before = read_tool(client, coordinator_thread, "agent_harness_control", "task_get", {
                    "project_id": manifest["project_id"], "task_id": admitted["task_id"],
                })
                read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_task_set_priority", {
                    "task_id": admitted["task_id"], "expected_version": task_before["version"], "priority": 4,
                })
                read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_set_concurrency", {
                    "expected_version": snapshot["assignment_capacity"]["version"], "limit": 1,
                })
                updated = read_tool(client, coordinator_thread, "agent_harness_control", "project_status")
                task = next(task for task in updated["tasks"]["items"] if task["task_id"] == admitted["task_id"])
                report["native_planning_readback"] = {
                    "task_id": task["task_id"], "state": task["state"], "priority": task["priority"],
                    "effective_limit": updated["assignment_capacity"]["effective_limit"],
                    "live_assignments": updated["assignment_capacity"]["live_assignments"],
                }
                definition = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_publish", {
                    "name": "reviewed-work", "expected_version": 0,
                    "stages": [
                        {"id": "implement", "objective": "Prepare the disposable result", "role": "implementation", "gate": "TEST"},
                        {"id": "verify", "objective": "Check the disposable result", "role": "reviewer", "gate": "TEST",
                         "prerequisites": ["implement"]},
                    ],
                })
                request = {
                    "request_id": "native-team", "name": "feature-one", "definition_name": "reviewed-work",
                    "definition_version": definition["version"], "workstream_id": lane_id, "objective": "Exercise workflow admission",
                }
                team = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_instantiate", request)
                replay = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_instantiate", request)
                exact = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_definition", {
                    "name": "reviewed-work", "version": 1,
                })
                inventory = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_teams")
                hold = {"team_id": team["team_id"], "expected_version": 0, "state": "PAUSED"}
                paused = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_set_state", hold)
                resumed = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_set_state",
                                    dict(hold, expected_version=1, state="ACTIVE"))
                report["native_team_lifecycle"] = (
                    team["lifecycle"] == {"state": "ACTIVE", "lifecycle_version": 0}
                    and paused["lifecycle"] == {"state": "PAUSED", "lifecycle_version": 1}
                    and resumed["lifecycle"] == {"state": "ACTIVE", "lifecycle_version": 2}
                    and team["stages"] == paused["stages"] == resumed["stages"]
                )
                report["native_team_readback"] = {
                    "team": team, "confirmed": (
                        exact == definition and team == replay and team["workstream_id"] == lane_id
                        and inventory["teams"] == [team] and inventory["definitions"] == [{"name": "reviewed-work", "version": 1}]
                        and {stage["stage_id"]: stage["state"] for stage in team["stages"]} == {"implement": "READY", "verify": "PENDING"}
                    ),
                }
            if amend:
                new_objective = "Verify authorized objective amendment readback"
                write_fixture(exe, worker, workspace, lab_env, "coordinator_amend_objective", {
                    "request_id": "amend-fixture", "expected_version": context["mission_version"], "objective": new_objective,
                })
                updated = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_context")
                plan = read_tool(client, coordinator_thread, "agent_harness_control", "project_status")
                report["native_objective_readback"] = (
                    updated["objective_amendment_delegated"] and updated["mission_objective"] == new_objective
                    and updated["mission_version"] == context["mission_version"] + 1
                    and plan["task_states"].get("READY") == 1
                )
            if verify_artifact:
                if team_artifact:
                    profile = {
                        "name": "change-verifier", "expected_version": 0, "role": "reviewer",
                        "description": "Disposable change verifier", "instructions": "Verify the exact accepted revision.",
                    }
                    initial = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_agent_publish", profile)
                    pinned = {"name": initial["name"], "version": initial["version"]}
                    implementer = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_agent_publish", {
                        **profile, "name": "change-implementer", "role": "implementation",
                        "description": "Disposable implementer", "instructions": "Hand off the exact fixture bytes.",
                    })
                    definition = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_publish_reference", {
                        "name": "development", "expected_version": 0, "reference": "software-development", "reference_version": 1,
                        "artifact": {"path": artifact_path, "expected_sha256": artifact["sha256"]},
                        "agents_by_stage": {
                            "validate": pinned, "implement": {"name": implementer["name"], "version": implementer["version"]},
                        },
                    })
                    team = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_instantiate", {
                        "name": "build", "request_id": "build", "definition_name": definition["name"], "definition_version": definition["version"],
                        "objective": "Verify the expected feature bytes",
                    })
                    artifact["task_id"] = team["stages"][0]["task_id"]
                    updated = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_agent_publish", {
                        **profile, "expected_version": 1, "instructions": "Record which prerequisites were accepted.",
                    })
                    inventory = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_agent_definitions")
                    original = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_agent_definition", pinned)
                    workflow = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_definition", {
                        "name": definition["name"], "version": definition["version"],
                    })
                    validate = next(stage for stage in workflow["stages"] if stage["id"] == "validate")
                    report["agent_definition_readback"] = {
                        "workflow_pin": validate["agent_definition"], "latest": inventory["definitions"],
                        "confirmed": (original == initial and initial["version"] == 1 and updated["version"] == 2
                                      and validate["agent_definition"] == pinned
                                      and inventory["definitions"] == [{"name": implementer["name"], "version": 1},
                                                                         {"name": initial["name"], "version": 2}]),
                    }
                    writing = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_publish_reference", {
                        "name": "writing", "expected_version": 0, "reference": "technical-writing", "reference_version": 1,
                    })
                    consumer = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_team_instantiate", {
                        "name": "write", "request_id": "write", "definition_name": writing["name"], "definition_version": writing["version"],
                        "objective": "Document the result", "prerequisites": [artifact["task_id"]],
                    })
                    if any(stage["state"] != "PENDING" for stage in consumer["stages"]):
                        raise RuntimeError("consumer ran before its artifact gate")
                visible_hold = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_task_block", {
                    "task_id": artifact["task_id"], "expected_version": 1, "cause": "DEPENDENCY",
                    "detail": "Disposable review prerequisite is unavailable", "unblock_condition": "Fixture prerequisite confirmed",
                })
                blocked = read_tool(client, coordinator_thread, "agent_harness_control", "project_status")
                blocked_task = next(task for task in blocked["tasks"]["items"] if task["task_id"] == artifact["task_id"])
                report["blocker_readback"] = {
                    "task_id": blocked_task["task_id"], "state": blocked_task["state"], "blocker": blocked_task["blocker"],
                }
                if (blocked["task_states"].get("BLOCKED") != 1
                        or blocked_task["blocker"] != {"cause": "DEPENDENCY", "unblock_condition": "Fixture prerequisite confirmed"}):
                    raise RuntimeError("disposable blocker is not visible in the project snapshot")
                released = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_task_unblock", {
                    "task_id": artifact["task_id"], "expected_version": visible_hold["version"], "resolution": "Fixture prerequisite confirmed",
                })
                registered = read_tool(client, worker_thread, "agent_harness", "session_register", {
                    "project_id": manifest["project_id"], "session_id": worker_thread, "role": "implementation",
                })
                if not registered:
                    raise RuntimeError("worker registration did not return a scoped result")
                assignment = read_tool(client, worker_thread, "agent_harness", "task_claim", {
                    "project_id": manifest["project_id"], "task_id": artifact["task_id"], "session_id": worker_thread,
                    "expected_version": str(released["version"]), "request_id": "artifact-fixture-claim",
                })
                if team_artifact:
                    report["agent_definition_readback"]["claim_pin_confirmed"] = assignment.get("agent_definition") == implementer
                read_tool(client, worker_thread, "agent_harness", "task_checkpoint", {
                    "project_id": manifest["project_id"], "task_id": artifact["task_id"], "session_id": worker_thread,
                    "assignment_id": assignment["assignment_id"], "generation": str(assignment["generation"]), "payload": "{}",
                })
                task_args = {"project_id": manifest["project_id"], "task_id": artifact["task_id"]}
                handoff = read_tool(client, coordinator_thread, "agent_harness_control", "task_get", task_args)
                pending_handoffs = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_context")
                expected_handoff = {"task_id": artifact["task_id"], "expected_version": handoff["version"]}
                if (context["artifact_handoffs_status"] != "NONE" or pending_handoffs["artifact_handoffs_status"] != "PENDING"
                        or pending_handoffs["artifact_handoffs"] != [expected_handoff] or pending_handoffs["artifact_handoffs_truncated"]):
                    raise RuntimeError("current verification handoff was not discoverable from the delegated context")
                report["artifact_handoff_readback"] = pending_handoffs["artifact_handoffs"][0]
                report["artifact_verification"] = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_verify_artifact",
                                                            report["artifact_handoff_readback"])
                result = read_tool(client, coordinator_thread, "agent_harness_control", "task_get", task_args)
                evidence = report["artifact_verification"]
                accepted = read_tool(client, coordinator_thread, "agent_harness_control", "project_status")
                status_task = next(task for task in accepted["tasks"]["items"] if task["task_id"] == artifact["task_id"])
                report["acceptance_readback"] = status_task["acceptance"]
                resolved_handoffs = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_context")
                report["artifact_readback_confirmed"] = (
                    context["artifact_verification_delegated"] and handoff["state"] == "VERIFYING"
                    and resolved_handoffs["artifact_handoffs_status"] == "NONE" and "artifact_handoffs" not in resolved_handoffs
                    and result["state"] == "ACCEPTED" and evidence["state"] == "ACCEPTED" and evidence["assurance"] == "OBSERVED"
                    and evidence["revision"] == revision and evidence["sha256"] == artifact["sha256"]
                    and accepted["task_states"].get("ACCEPTED") == 1 and "blocker" not in status_task
                    and result["acceptance"] == status_task["acceptance"]
                    and result["acceptance"]["status"] == "RECORDED" and result["acceptance"]["decision_assurance"] == "OBSERVED"
                    and result["acceptance"]["evidence_source"] == "LOCAL" and result["acceptance"]["revision"] == revision
                    and result["acceptance"]["evidence_id"] == evidence["evidence_id"]
                )
                if team_artifact:
                    inventory = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_teams")
                    writer = next(item for item in inventory["teams"] if item["team_id"] == consumer["team_id"])
                    engineer = next(item for item in inventory["teams"] if item["team_id"] == team["team_id"])
                    writing_states = {stage["stage_id"]: stage["state"] for stage in writer["stages"]}
                    development_states = {stage["stage_id"]: stage["state"] for stage in engineer["stages"]}
                    report["team_artifact"] = {
                        "producer_task_id": artifact["task_id"], "consumer_task_id": writer["stages"][0]["task_id"],
                        "consumer_state": writer["stages"][0]["state"],
                        "writing_states": writing_states, "development_states": development_states,
                        "confirmed": (context["team_artifact_admission_delegated"]
                                      and writing_states == {"draft": "READY", "edit": "PENDING", "revise": "PENDING"}
                                      and development_states == {"implement": "ACCEPTED", "validate": "READY"}),
                    }
            report["turn_started"] = any(event["method"] == "turn/started" for event in client.events)
        finally:
            process.stdin.close()
            try:
                process.wait(timeout=4)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=4)
            report["server_exit"] = process.returncode


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--pending-initialization", action="store_true")
    modes.add_argument("--objective-amendment", action="store_true")
    modes.add_argument("--artifact-verification", action="store_true")
    modes.add_argument("--team-artifact", action="store_true")
    args = parser.parse_args()
    pending, amend = args.pending_initialization, args.objective_amendment
    source = Path(__file__).resolve().parent.parent
    report = {}
    with tempfile.TemporaryDirectory(prefix="agent-harness-mcp-discovery-") as disposable:
        root = Path(disposable)
        run_probe(root, source, report, pending, amend, args.artifact_verification or args.team_artifact, args.team_artifact)
    report["temporary_root_removed"] = not root.exists()
    print(json.dumps(report, indent=2, sort_keys=True))
    worker, coordinator = report["worker"], report["coordinator"]
    expected = DELEGATED | READ_TOOLS | ({"coordinator_initialize"} if pending else set())
    if amend:
        expected.add("coordinator_amend_objective")
    if args.artifact_verification or args.team_artifact:
        expected.update({"coordinator_verify_artifact", "coordinator_workspace_cleanup_preview"})
    if (
        report["server_exit"] != 0 or report["turn_started"] or not report["temporary_root_removed"]
        or not worker.get("initialized") or not coordinator.get("initialized")
        or "task_claim" not in worker["tools"] or DELEGATED.intersection(worker["tools"])
        or set(coordinator["tools"]) != expected
        or report["worker_delegated_negative"] != {"found": False}
        or report["coordinator_cooperative_negative"] != {"found": False}
        or not report["scoped_readback"]
        or report["workstream_readback"] != {"items": [], "truncated": False}
        or (pending and not all(report[k] for k in ("catalog_stable_after_initialization", "native_readback_after_initialization")))
        or (pending and not report["native_workstream_hold"]["readback_confirmed"])
        or (pending and not report["native_team_readback"]["confirmed"])
        or (pending and not report["native_team_lifecycle"])
        or (pending and any(report["native_planning_readback"][key] != expected for key, expected in
                            {"state": "READY", "priority": 4, "effective_limit": 1, "live_assignments": 0}.items()))
        or (amend and not report["native_objective_readback"])
        or ((args.artifact_verification or args.team_artifact) and ("coordinator_verify_artifact" in worker["tools"] or not report["artifact_readback_confirmed"]))
        or (args.team_artifact and not report["team_artifact"]["confirmed"])
        or (args.team_artifact and not all(report["agent_definition_readback"][key] for key in ("confirmed", "claim_pin_confirmed")))
    ):
        raise SystemExit("native discovery did not match the expected coordinator/worker separation")


if __name__ == "__main__":
    main()
