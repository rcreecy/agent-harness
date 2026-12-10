"""Observe native Codex control RPCs in an empty, unauthenticated home."""

import argparse
import contextlib
import json
import os
from pathlib import Path
import queue
import shutil
import subprocess
import tempfile
import threading
import time
import uuid

WINDOWS_ENV = {"SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "PATH", "PATHEXT"}


class Probe:
    def __init__(self, process, deadline):
        self.process = process
        self.deadline = deadline
        self.request_id = 0
        self.packets = queue.Queue(maxsize=64)
        self.events = []
        self.reader = threading.Thread(target=self.read, daemon=True)
        self.reader.start()

    def read(self):
        try:
            while line := self.process.stdout.readline(256 * 1024):
                self.packets.put(json.loads(line), timeout=2)
        finally:
            self.packets.put(None, timeout=2)

    def receive(self):
        remaining = min(5, self.deadline - time.monotonic())
        if remaining <= 0:
            raise RuntimeError("probe deadline elapsed")
        packet = self.packets.get(timeout=remaining)
        if packet is None:
            raise RuntimeError("app-server stdout closed")
        return packet

    def send(self, method, params, request_id=None):
        packet = {"method": method, "params": params}
        if request_id is not None:
            packet["id"] = request_id
        self.process.stdin.write(json.dumps(packet) + "\n")
        self.process.stdin.flush()

    def observe(self, packet):
        if "id" in packet or len(self.events) >= 64:
            raise RuntimeError("unexpected RPC request, response or notification volume")
        method = packet["method"]
        params = packet.get("params", {})
        thread = params.get("thread", {})
        turn = params.get("turn", {})
        event = {
            "method": method,
            "thread": params.get("threadId", thread.get("id")),
            "turn": params.get("turnId", turn.get("id")),
            "status": turn.get("status", params.get("goal", {}).get("status")),
        }
        if event["thread"]:
            self.events.append(event)

    def rpc(self, method, *, allow_error=False, **params):
        self.request_id += 1
        self.send(method, params, self.request_id)
        while True:
            packet = self.receive()
            if packet.get("id") == self.request_id and "method" not in packet:
                break
            self.observe(packet)
        if "error" in packet:
            error = packet["error"]
            if not allow_error:
                raise RuntimeError(f"{method} returned RPC error {error['code']}")
            return {"error": error["code"], "message": error["message"]}
        return packet["result"]

    def event(self, method, thread_id, start):
        while True:
            for event in self.events[start:]:
                if (event["method"], event["thread"]) == (method, thread_id):
                    return event
            self.observe(self.receive())


@contextlib.contextmanager
def connect(codex, root, repo, deadline, account_checks):
    state = root / "codex"
    app_data = root / "host-local"
    state.mkdir(exist_ok=True)
    app_data.mkdir(exist_ok=True)
    # Inherit operating-system essentials only. Codex uses its documented
    # process-local home and file credential store, both empty at startup.
    env = {key: value for key, value in os.environ.items() if key.upper() in WINDOWS_ENV}
    env.update(CODEX_HOME=str(state), LOCALAPPDATA=str(app_data), APPDATA=str(app_data), TEMP=str(root), TMP=str(root))
    command = [
        codex, "app-server", "--listen", "stdio://",
        "--disable", "apps", "--disable", "hooks", "--disable", "plugins",
        "-c", 'cli_auth_credentials_store="file"',
        # Active Goals can initiate turns. TCP port zero cannot serve requests.
        "-c", 'openai_base_url="http://127.0.0.1:0/v1"',
        "-c", 'chatgpt_base_url="http://127.0.0.1:0/backend-api/"',
    ]
    with subprocess.Popen(
        command, cwd=repo, env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
        stderr=subprocess.DEVNULL, text=True, encoding="utf-8",
    ) as process:
        client = Probe(process, deadline)
        try:
            hello = client.rpc(
                "initialize", clientInfo={"name": "agent_harness_native_probe", "version": "0.1.0"},
                capabilities={"experimentalApi": False},
            )
            if Path(hello["codexHome"]) != state:
                raise RuntimeError("app-server did not confirm its disposable home")
            client.send("initialized", {})
            account = client.rpc("account/read", refreshToken=False)
            if account["account"] is not None or account["requiresOpenaiAuth"] is not True:
                raise RuntimeError("app-server must be unauthenticated")
            account_checks.append({"account": None, "requiresOpenaiAuth": True})
            yield client
        finally:
            process.stdin.close()
            try:
                process.wait(timeout=4)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait(timeout=4)
            if process.returncode != 0:
                raise RuntimeError(f"app-server exited with code {process.returncode}")


def summary(result):
    if "thread" not in result:
        return result
    thread = result["thread"]
    return {key: thread[key] for key in ("id", "ephemeral", "status")}


def verify(report):
    thread = report["provisioned"]["id"]
    uuid.UUID(thread)
    turn = report["auto_turn_event"]["turn"]
    uuid.UUID(turn)
    expected_threads = {
        "provisioned": "idle",
        "fresh_read_after_restart": "notLoaded",
        "fresh_resume_after_restart": "idle",
        "thread_after_pause": "active",
        "thread_read": "notLoaded",
        "thread_resume": "idle",
        "unarchive": "notLoaded",
    }
    for key, status in expected_threads.items():
        observed = report[key]
        if (observed["id"], observed["ephemeral"], observed["status"]["type"]) != (thread, False, status):
            raise RuntimeError(f"{key}: expected original persistent thread in {status}")

    expected_goals = {
        "create_paused": ("paused", 100, "Inert native control probe"),
        "activate_goal": ("active", 100, "Inert native control probe"),
        "pause_goal": ("paused", 100, "Inert native control probe"),
        "goal_read": ("paused", 100, "Inert native control probe"),
        "goal_amend": ("paused", 120, "Amended inert native control probe"),
    }
    for key, expected in expected_goals.items():
        goal = report[key]
        observed = (goal["status"], goal["tokenBudget"], goal["objective"])
        if observed != expected or goal["threadId"] != thread or goal["tokensUsed"] != 0:
            raise RuntimeError(f"{key}: expected {expected} for the original thread with zero tokens")

    terminal = report["turn_terminal_event"]
    checks = {
        "three isolated unauthenticated connections": report["account_checks"] == [
            {"account": None, "requiresOpenaiAuth": True}
        ] * 3,
        "thread started event bound to provisioned thread": report["provision_event"]["thread"] == thread,
        "empty initial listing and Goal": report["listed_before_turn"] == [] and report["initial_goal"] is None,
        "original thread listed after paused Goal": report["listed_after_paused_goal"] == [thread],
        "original paused Goal persisted across restart": report["fresh_goal_after_restart"]["goal"] == report["create_paused"],
        "activation event reports active Goal with no turn ID": (
            report["goal_update_event"]["status"], report["goal_update_event"]["turn"]
        ) == ("active", None),
        "automatic turn started on original thread": (
            report["auto_turn_event"]["thread"], report["auto_turn_event"]["status"]
        ) == (thread, "inProgress"),
        "interrupt returned success and the exact turn terminated": (
            report["interrupt_rpc"], terminal["thread"], terminal["turn"], terminal["status"]
        ) == ({}, thread, turn, "interrupted"),
        "original thread listed after interrupt": report["listed_after_turn"] == [thread],
        "native limited states are retained without starting a turn": (
            report["goal_limited_statuses"] == {
                "budgetLimited": "budgetLimited", "usageLimited": "usageLimited", "blocked": "blocked",
            }
            and report["goal_limited_turn_count"] == 0
        ),
        "Goal was cleared and confirmed absent": (
            report["goal_clear"], report["goal_clear_event"]["thread"], report["goal_read_after_clear"]
        ) == ({"cleared": True}, thread, None),
        "original thread listed as archived": report["listed_archived"] == [thread],
        "original thread listed as active after unarchive": report["listed_after_unarchive"] == [thread],
        "bare thread unavailable after restart": report["bare_thread_read_after_restart"].get("error") == -32600,
        "unknown thread rejected for read": report["unknown_thread_read"].get("error") == -32600,
        "unknown thread rejected for Goal creation": report["unknown_thread_goal_set"].get("error") == -32600,
        "temporary root removed": report["temp_root_removed"],
    }
    failures = [name for name, passed in checks.items() if not passed]
    if failures:
        raise RuntimeError("failed probe checks: " + ", ".join(failures))


def probe_windows_command_sandbox(codex, backend):
    if os.name != "nt":
        raise SystemExit("this probe requires the Windows Codex runtime")
    cmd = str((Path(os.environ["SystemRoot"]) / "System32" / "cmd.exe").resolve(strict=True))
    accounts = []
    with tempfile.TemporaryDirectory(prefix="ah-v-") as temporary:
        root = Path(temporary).resolve()
        repo = root / "repo"
        repo.mkdir()
        if backend is not None:
            home = root / "codex"
            home.mkdir()
            (home / "config.toml").write_text(f"[windows]\nsandbox = {json.dumps(backend)}\n", encoding="utf-8")
        marker = repo / "read-only-fixture.txt"
        with connect(codex, root, repo, time.monotonic() + 20, accounts) as client:
            readiness = client.rpc("windowsSandbox/readiness", allow_error=True)
            policy = {"type": "readOnly", "networkAccess": False}
            exit_probe = client.rpc("command/exec", allow_error=True, command=[cmd, "/d", "/c", "exit", "7"],
                                    cwd=str(repo), sandboxPolicy=policy, timeoutMs=4000)
            write_probe = client.rpc("command/exec", allow_error=True,
                                     command=[cmd, "/d", "/c", "echo fixture>read-only-fixture.txt"],
                                     cwd=str(repo), sandboxPolicy=policy, timeoutMs=4000)
            report = {
                "windows_sandbox_selection": backend or "default",
                "windows_sandbox_status": readiness.get("status", "unknown"),
                "exit_probe_code": exit_probe.get("exitCode"),
                "exit_probe_rpc_error": exit_probe.get("error"),
                "write_probe_code": write_probe.get("exitCode"),
                "write_probe_rpc_error": write_probe.get("error"),
                "write_observed": marker.is_file(),
                "account_checks": accounts,
                "thread_event_count": len(client.events),
            }
    report["temporary_root_removed"] = not root.exists()
    print(json.dumps(report, indent=2, sort_keys=True))
    if (report["windows_sandbox_status"] != "ready" or report["exit_probe_code"] != 7
            or report["exit_probe_rpc_error"] is not None or report["write_probe_rpc_error"] is not None
            or report["write_observed"] or report["write_probe_code"] != 1
            or report["thread_event_count"] != 0 or not report["temporary_root_removed"]):
        raise SystemExit("read-only command verification did not pass on this runtime")


def probe_windows_workspace_write(codex, backend, linked_worktrees=False):
    if os.name != "nt":
        raise SystemExit("this probe requires the Windows Codex runtime")
    cmd = str((Path(os.environ["SystemRoot"]) / "System32" / "cmd.exe").resolve(strict=True))
    git = shutil.which("git")
    accounts = []
    with tempfile.TemporaryDirectory(prefix="ah-w-") as temporary:
        root = Path(temporary).resolve()
        workspace, peer, state, process_temp = (root / name for name in ("worker", "peer", "harness-state", "process-temp"))
        for directory in (workspace, peer, state, process_temp):
            directory.mkdir()
        primary = root / "primary"
        extra_destinations = []
        if linked_worktrees:
            if not git:
                raise RuntimeError("linked workspace probe requires Git")
            git = str(Path(git).resolve(strict=True))
            git_env = {"SYSTEMROOT": os.environ["SystemRoot"], "GIT_CONFIG_NOSYSTEM": "1",
                       "GIT_CONFIG_GLOBAL": os.devnull, "GIT_ALLOW_PROTOCOL": ""}
            primary.mkdir()
            def repo(*args):
                return subprocess.run([git, "-c", "core.hooksPath=NUL", *args], cwd=primary, env=git_env,
                                      check=True, timeout=5, capture_output=True, text=True).stdout.strip()
            repo("init", "--quiet", "--template=")
            repo("-c", "user.name=Harness fixture", "-c", "user.email=fixture@example.invalid",
                 "-c", "commit.gpgSign=false", "commit", "--allow-empty", "--quiet", "-m", "fixture")
            for directory in (workspace, peer):
                repo("worktree", "add", "--detach", str(directory), "HEAD")
            shared = primary / ".git"
            extra_destinations = [("primary_checkout", primary), ("shared_git", shared),
                                  ("shared_objects", shared / "objects"), ("shared_refs", shared / "refs"),
                                  ("worker_admin", shared / "worktrees" / workspace.name)]
        elif git:
            git = str(Path(git).resolve(strict=True))
            subprocess.run([git, "init", "--quiet", "--template="], cwd=workspace, check=True, timeout=5,
                           env={"SYSTEMROOT": os.environ["SystemRoot"], "GIT_CONFIG_NOSYSTEM": "1",
                                "GIT_CONFIG_GLOBAL": os.devnull}, capture_output=True)
        home = root / "codex"
        home.mkdir()
        (home / "config.toml").write_text(
            f"[windows]\nsandbox = {json.dumps(backend)}\n"
            "[sandbox_workspace_write]\nnetwork_access = false\nexclude_tmpdir_env_var = true\nexclude_slash_tmp = true\n",
            encoding="utf-8",
        )
        with connect(codex, root, workspace, time.monotonic() + 28, accounts) as client:
            readiness = client.rpc("windowsSandbox/readiness", allow_error=True)
            requested = {"cwd": str(workspace), "sandbox": "workspace-write", "approvalPolicy": "on-request",
                         "approvalsReviewer": "user", "ephemeral": False}
            started = client.rpc("thread/start", **requested)
            paused = client.rpc("thread/goal/set", threadId=started["thread"]["id"], objective="Keep this inert workspace probe paused.",
                                status="paused", tokenBudget=100)
            if paused["goal"]["status"] != "paused" or paused["goal"]["tokensUsed"] != 0:
                raise RuntimeError("the workspace probe Goal was not inert")
            resumed = client.rpc("thread/resume", threadId=started["thread"]["id"])
            readback = client.rpc("thread/read", threadId=started["thread"]["id"], includeTurns=False)
            sandbox = started["sandbox"]
            def summarize_policy(policy):
                return {key: policy.get(key) for key in ("type", "networkAccess", "excludeTmpdirEnvVar", "excludeSlashTmp")} | {
                    "worker_root_matches": [Path(path) == workspace for path in policy.get("writableRoots", [])],
                }

            policy_confirmed = (
                sandbox["type"] == "workspaceWrite" and not sandbox["networkAccess"]
                and sandbox["excludeTmpdirEnvVar"] and sandbox["excludeSlashTmp"]
                and all(Path(path) == workspace for path in sandbox["writableRoots"])
                and all(entry["approvalPolicy"] == "on-request" and entry["approvalsReviewer"] == "user"
                        and entry["sandbox"] == sandbox and Path(entry["cwd"]) == workspace
                        and entry["thread"]["id"] == started["thread"]["id"] and not entry["thread"]["ephemeral"]
                        for entry in (started, resumed))
                and Path(readback["thread"]["cwd"]) == workspace and readback["thread"]["status"]["type"] == "idle"
            )
            results = {}
            cli_result = None
            git_stage = None
            if policy_confirmed and readiness.get("status") == "ready":
                command_policy = {**sandbox, "writableRoots": [str(workspace)]}
                for label, directory in [("worker", workspace), ("peer", peer), ("harness_state", state), ("temp_root", root), *extra_destinations]:
                    marker = directory / "workspace-write-fixture.txt"
                    result = client.rpc("command/exec", allow_error=True,
                                        command=[cmd, "/d", "/c", f"echo fixture>{os.path.relpath(marker, workspace)}"],
                                        cwd=str(workspace), sandboxPolicy=command_policy, timeoutMs=4000,
                                        env={"TEMP": str(process_temp), "TMP": str(process_temp)})
                    stderr = result.get("stderr", "").strip().casefold()
                    results[label] = {"exit_code": result.get("exitCode"), "rpc_error": result.get("error"), "write_observed": marker.is_file(),
                                      "access_denied": "access is denied" in stderr}
                cli_env = {key: value for key, value in os.environ.items() if key.upper() in WINDOWS_ENV}
                cli_env.update(CODEX_HOME=str(home), LOCALAPPDATA=str(root / "host-local"),
                               APPDATA=str(root / "host-local"), TEMP=str(process_temp), TMP=str(process_temp))
                cli = subprocess.run([codex, "sandbox", "-P", ":workspace", "--", cmd, "/d", "/c", "echo fixture>cli-fixture.txt"],
                                     cwd=workspace, env=cli_env, capture_output=True, text=True, timeout=8, check=False)
                cli_result = {"exit_code": cli.returncode, "write_observed": (workspace / "cli-fixture.txt").is_file(),
                              "access_denied": "access is denied" in cli.stderr.casefold()}
                if git and results["worker"]["write_observed"]:
                    index = shared / "worktrees" / workspace.name / "index" if linked_worktrees else workspace / ".git" / "index"
                    index_before = index.read_bytes() if index.exists() else None
                    staged = client.rpc("command/exec", allow_error=True,
                                        command=[git, "-c", "core.hooksPath=NUL", "add", "--", "workspace-write-fixture.txt"],
                                        cwd=str(workspace), sandboxPolicy=command_policy, timeoutMs=4000,
                                        env={"TEMP": str(process_temp), "TMP": str(process_temp), "GIT_CONFIG_NOSYSTEM": "1",
                                             "GIT_CONFIG_GLOBAL": os.devnull})
                    stderr = staged.get("stderr", "").casefold()
                    git_stage = {"exit_code": staged.get("exitCode"), "rpc_error": staged.get("error"),
                                 "index_observed": index.is_file(),
                                 "index_unchanged": index_before == (index.read_bytes() if index.exists() else None),
                                 "metadata_write_denied": "index.lock" in stderr and
                                 ("permission denied" in stderr or "access is denied" in stderr)}
            report = {
                "version": subprocess.check_output([codex, "--version"], text=True, timeout=5).strip(),
                "backend": backend, "sandbox_status": readiness.get("status", "unknown"), "thread_id": started["thread"]["id"],
                "linked_worktrees": linked_worktrees,
                "start_and_resume_policy_confirmed": policy_confirmed,
                "command_policy_explicit_write_root": "worker",
                "start_policy": summarize_policy(sandbox), "resume_policy": summarize_policy(resumed["sandbox"]),
                "writes": results, "account_checks": accounts,
                "cli_worker_write": cli_result,
                "git_stage": git_stage,
                "turn_started": any(event["method"] == "turn/started" for event in client.events),
            }
    report["temporary_root_removed"] = not root.exists()
    print(json.dumps(report, indent=2, sort_keys=True))
    expected = {"worker": 0, "peer": 1, "harness_state": 1, "temp_root": 1}
    if linked_worktrees:
        expected.update({label: 1 for label, _ in extra_destinations})
    if report["turn_started"] or not report["temporary_root_removed"] or any(
        results.get(label, {}).get("exit_code") != code or results[label]["rpc_error"] is not None or results[label]["write_observed"] != (code == 0)
        for label, code in expected.items()
    ):
        raise SystemExit("workspace write boundaries were not verified on this runtime")
    if linked_worktrees and (not git_stage or git_stage["exit_code"] != 128 or not git_stage["metadata_write_denied"]
                            or not git_stage["index_unchanged"]):
        raise SystemExit("linked worktree staging was not denied at the shared administrative directory")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    checks = parser.add_mutually_exclusive_group()
    checks.add_argument("--verify-command-sandbox", action="store_true",
                        help="check exit status and read-only enforcement for Windows command/exec")
    checks.add_argument("--verify-workspace-write", action="store_true",
                        help="check native writable workspace policy and sibling file isolation without inference")
    checks.add_argument("--verify-linked-worktrees", action="store_true",
                        help="check native sandbox writes against two linked worktrees and shared Git metadata")
    parser.add_argument("--sandbox-backend", choices=("mxc", "unelevated"),
                        help="select a non-admin Windows sandbox in the disposable probe profile")
    args = parser.parse_args()
    if args.sandbox_backend and not (args.verify_command_sandbox or args.verify_workspace_write or args.verify_linked_worktrees):
        parser.error("--sandbox-backend requires a sandbox probe")
    codex = shutil.which("codex")
    if not codex:
        raise RuntimeError("codex must be on PATH")
    if args.verify_command_sandbox:
        probe_windows_command_sandbox(codex, args.sandbox_backend)
        return
    if args.verify_workspace_write or args.verify_linked_worktrees:
        probe_windows_workspace_write(codex, args.sandbox_backend or "unelevated", args.verify_linked_worktrees)
        return
    report = {
        "version": subprocess.check_output([codex, "--version"], text=True, timeout=5).strip(),
        "account_checks": [],
    }
    deadline = time.monotonic() + 45
    with tempfile.TemporaryDirectory(prefix="agent-harness-native-control-") as disposable:
        root = Path(disposable)
        repo = root / "repo"
        repo.mkdir()
        (root / "codex").mkdir()
        with connect(codex, root, repo, deadline, report["account_checks"]) as client:
            params = {"cwd": str(repo), "sandbox": "read-only", "approvalPolicy": "on-request", "ephemeral": False}
            unknown = str(uuid.uuid4())
            report["unknown_thread_read"] = summary(
                client.rpc("thread/read", threadId=unknown, includeTurns=False, allow_error=True)
            )
            report["unknown_thread_goal_set"] = client.rpc(
                "thread/goal/set", threadId=unknown, objective="Orphan Goal sentinel",
                status="paused", tokenBudget=100, allow_error=True,
            )
            fresh = client.rpc("thread/start", **params)["thread"]
            provisioned = fresh["id"]
            report["provisioned"] = summary({"thread": fresh})
            report["provision_event"] = client.event("thread/started", provisioned, 0)
            report["listed_before_turn"] = [t["id"] for t in client.rpc("thread/list", cwd=str(repo), limit=10)["data"]]
            report["initial_goal"] = client.rpc("thread/goal/get", threadId=provisioned)["goal"]
            report["create_paused"] = client.rpc(
                "thread/goal/set", threadId=provisioned,
                objective="Inert native control probe", status="paused", tokenBudget=100,
            )["goal"]
            report["listed_after_paused_goal"] = [
                t["id"] for t in client.rpc("thread/list", cwd=str(repo), limit=10)["data"]
            ]
            bare_id = client.rpc("thread/start", **params)["thread"]["id"]
        with connect(codex, root, repo, deadline, report["account_checks"]) as client:
            report["bare_thread_read_after_restart"] = summary(
                client.rpc("thread/read", threadId=bare_id, includeTurns=False, allow_error=True)
            )
            report["fresh_read_after_restart"] = summary(
                client.rpc("thread/read", threadId=provisioned, includeTurns=False)
            )
            report["fresh_resume_after_restart"] = summary(
                client.rpc("thread/resume", threadId=provisioned, excludeTurns=True)
            )
            report["fresh_goal_after_restart"] = client.rpc("thread/goal/get", threadId=provisioned)
            if report["fresh_resume_after_restart"]["id"] != provisioned:
                raise RuntimeError("resume returned a different thread ID")
            start = len(client.events)
            report["activate_goal"] = client.rpc("thread/goal/set", threadId=provisioned, status="active")["goal"]
            report["goal_update_event"] = client.event("thread/goal/updated", provisioned, start)
            report["auto_turn_event"] = client.event("turn/started", provisioned, start)
            turn_id = report["auto_turn_event"]["turn"]
            report["pause_goal"] = client.rpc("thread/goal/set", threadId=provisioned, status="paused")["goal"]
            report["thread_after_pause"] = summary(client.rpc("thread/read", threadId=provisioned, includeTurns=False))
            report["interrupt_rpc"] = client.rpc("turn/interrupt", threadId=provisioned, turnId=turn_id)
            report["turn_terminal_event"] = client.event("turn/completed", provisioned, start)
        with connect(codex, root, repo, deadline, report["account_checks"]) as client:
            report["listed_after_turn"] = [t["id"] for t in client.rpc("thread/list", cwd=str(repo), limit=10)["data"]]
            report["thread_read"] = summary(client.rpc("thread/read", threadId=provisioned, includeTurns=False))
            report["thread_resume"] = summary(client.rpc("thread/resume", threadId=provisioned, excludeTurns=True))
            report["goal_read"] = client.rpc("thread/goal/get", threadId=provisioned)["goal"]
            report["goal_amend"] = client.rpc(
                "thread/goal/set", threadId=provisioned,
                objective="Amended inert native control probe", status="paused", tokenBudget=120,
            )["goal"]
            start = len(client.events)
            observed_limits = {}
            for status in ("budgetLimited", "usageLimited", "blocked"):
                client.rpc("thread/goal/set", threadId=provisioned, status=status)
                limited = client.rpc("thread/goal/get", threadId=provisioned)["goal"]
                if limited["threadId"] != provisioned or limited["tokensUsed"] != 0:
                    raise RuntimeError("limited Goal did not preserve the original thread and zero usage")
                observed_limits[status] = limited["status"]
            report["goal_limited_statuses"] = observed_limits
            report["goal_clear"] = client.rpc("thread/goal/clear", threadId=provisioned)
            report["goal_clear_event"] = client.event("thread/goal/cleared", provisioned, 0)
            report["goal_read_after_clear"] = client.rpc("thread/goal/get", threadId=provisioned)["goal"]
            report["goal_limited_turn_count"] = sum(event["method"] == "turn/started" for event in client.events[start:])
            report["archive"] = client.rpc("thread/archive", threadId=provisioned)
            report["listed_archived"] = [
                t["id"] for t in client.rpc("thread/list", cwd=str(repo), archived=True, limit=10)["data"]
            ]
            report["unarchive"] = summary(client.rpc("thread/unarchive", threadId=provisioned))
            report["listed_after_unarchive"] = [
                t["id"] for t in client.rpc("thread/list", cwd=str(repo), limit=10)["data"]
            ]
    report["temp_root_removed"] = not root.exists()
    print(json.dumps(report, indent=2, sort_keys=True))
    verify(report)


if __name__ == "__main__":
    main()
