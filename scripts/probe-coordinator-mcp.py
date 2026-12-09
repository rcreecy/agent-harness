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
    "coordinator_workstreams", "coordinator_workstream_create",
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


def read_tool(client, thread, server, tool):
    result = client.rpc("mcpServer/tool/call", threadId=thread, server=server, tool=tool, arguments={})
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


def run_probe(root, source, report, pending, amend):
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
    checked_output(["git", "init", "-q", str(worker)], cwd=root, env=env)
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
    mission_args = []
    if not pending:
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
                and context["mission_id"] == mission and context["grant_version"] == 1
                and context["available"] and context["initialization_pending"] == pending
            )
            if pending:
                write_fixture(exe, worker, workspace, lab_env, "coordinator_initialize", {
                    "request_id": "native-catalog-fixture", "objective": "Verify coordinator catalog continuity",
                })
                report["catalog_stable_after_initialization"] = (
                    discover(client, coordinator_thread, "agent_harness_control") == report["coordinator"]
                )
                activated = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_context")
                report["native_readback_after_fixture_initialization"] = (
                    activated["mutations_available"] and not activated["initialization_pending"]
                    and activated["mission_id"] == mission and activated["mission_state"] == "ACTIVE"
                )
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
    args = parser.parse_args()
    pending, amend = args.pending_initialization, args.objective_amendment
    source = Path(__file__).resolve().parent.parent
    report = {}
    with tempfile.TemporaryDirectory(prefix="agent-harness-mcp-discovery-") as disposable:
        root = Path(disposable)
        run_probe(root, source, report, pending, amend)
    report["temporary_root_removed"] = not root.exists()
    print(json.dumps(report, indent=2, sort_keys=True))
    worker, coordinator = report["worker"], report["coordinator"]
    expected = DELEGATED | READ_TOOLS | ({"coordinator_initialize"} if pending else set())
    if amend:
        expected.add("coordinator_amend_objective")
    if (
        report["server_exit"] != 0 or report["turn_started"] or not report["temporary_root_removed"]
        or not worker.get("initialized") or not coordinator.get("initialized")
        or "task_claim" not in worker["tools"] or DELEGATED.intersection(worker["tools"])
        or set(coordinator["tools"]) != expected
        or report["worker_delegated_negative"] != {"found": False}
        or report["coordinator_cooperative_negative"] != {"found": False}
        or not report["scoped_readback"]
        or report["workstream_readback"] != {"items": [], "truncated": False}
        or (pending and not all(report[k] for k in ("catalog_stable_after_initialization", "native_readback_after_fixture_initialization")))
        or (amend and not report["native_objective_readback"])
    ):
        raise SystemExit("native discovery did not match the expected coordinator/worker separation")


if __name__ == "__main__":
    main()
