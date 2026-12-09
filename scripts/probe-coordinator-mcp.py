"""Check native MCP discovery and readback in disposable workspaces."""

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


def run_probe(root, source, report):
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
    mission = lab(
        "task", "admit", "--project", manifest["project_id"], "--objective",
        "Inert native tool discovery fixture", "--gate", "TEST", "--confirm",
    )["mission_id"]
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
                "coordinator", "enable", "--project-root", str(worker), "--mission", mission,
                "--expected-version", "0", "--max-concurrency", "2", "--confirm",
            )
            if Path(grant["coordinator_workspace"]) != workspace or grant["grant"]["session_id"] != enrollment_thread:
                raise RuntimeError("wiring disagrees with the CLI grant")
            coordinator_thread = start_thread(client, workspace)
            report["coordinator_thread"] = coordinator_thread
            report["worker"] = discover(client, worker_thread, "agent_harness")
            report["coordinator"] = discover(client, coordinator_thread, "agent_harness_control")
            report["worker_delegated_negative"] = discover(client, worker_thread, "agent_harness_control")
            report["coordinator_cooperative_negative"] = discover(client, coordinator_thread, "agent_harness")
            snapshot = read_tool(client, coordinator_thread, "agent_harness_control", "project_status")
            worker_snapshot = read_tool(client, worker_thread, "agent_harness", "project_status")
            context = read_tool(client, coordinator_thread, "agent_harness_control", "coordinator_context")
            report["scoped_readback"] = (
                snapshot["project_id"] == worker_snapshot["project_id"] == context["project_id"] == manifest["project_id"]
                and snapshot["task_states"].get("READY") == 1
                and snapshot["activation_mode"] == worker_snapshot["activation_mode"] == "MANUAL"
                and snapshot["dispatch_mode"] == worker_snapshot["dispatch_mode"] == "ENABLED"
                and context["mission_id"] == mission and context["grant_version"] == 1
                and context["available"] and not context["initialization_pending"]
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
    source = Path(__file__).resolve().parent.parent
    report = {}
    with tempfile.TemporaryDirectory(prefix="agent-harness-mcp-discovery-") as disposable:
        root = Path(disposable)
        run_probe(root, source, report)
    report["temporary_root_removed"] = not root.exists()
    print(json.dumps(report, indent=2, sort_keys=True))
    worker, coordinator = report["worker"], report["coordinator"]
    if (
        report["server_exit"] != 0 or report["turn_started"] or not report["temporary_root_removed"]
        or not worker.get("initialized") or not coordinator.get("initialized")
        or "task_claim" not in worker["tools"] or DELEGATED.intersection(worker["tools"])
        or set(coordinator["tools"]) != DELEGATED | READ_TOOLS
        or report["worker_delegated_negative"] != {"found": False}
        or report["coordinator_cooperative_negative"] != {"found": False}
        or not report["scoped_readback"]
    ):
        raise SystemExit("native discovery did not match the expected coordinator/worker separation")


if __name__ == "__main__":
    main()
