package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
	"agent-harness/internal/mcp"
	"agent-harness/internal/observe"
	"agent-harness/internal/store"
)

func main() {
	dbPath := os.Getenv("AGENT_HARNESS_DB")
	if dbPath == "" {
		dbPath = filepath.Join(os.TempDir(), "agent-harness", "lab.db")
	}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: agent-harness doctor|bootstrap|setup|enroll|activate|demo|status|session|task|workspace|policy|coordinator|reconcile|outbox|hook|mcp")
		os.Exit(2)
	}
	if os.Args[1] == "doctor" {
		b, _ := json.Marshal(map[string]any{"schema_version": 1, "runtime": "go", "mode": "manual", "scheduler": "UNKNOWN", "network_listener": false})
		fmt.Println(string(b))
		return
	}
	if os.Args[1] == "hook" {
		runHook()
		return
	}
	if os.Args[1] == "mcp" {
		runMCP(dbPath)
		return
	}
	if os.Args[1] == "coordinator" {
		if err := runCoordinator(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "workspace" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: agent-harness workspace prepare|prepare-snapshot|prepare-scratch|list|preview|reconcile|retire|preserve-candidate")
			os.Exit(2)
		}
		if err := runWorkspace(os.Args[2], os.Args[3:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "integration" {
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: agent-harness integration prepare|status|check|reconcile-check|verify|promote|abandon-promotion|recover-acceptance")
			os.Exit(2)
		}
		if err := runIntegration(os.Args[2], os.Args[3:], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "session" && len(os.Args) > 2 && os.Args[2] == "native-status" {
		if err := runNativeStatus(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "session" && len(os.Args) > 2 && os.Args[2] == "reconcile-provision" {
		if err := runProvisionReconciliation(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "session" && len(os.Args) > 2 && os.Args[2] == "pause-goal" {
		if err := runPauseGoal(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "session" && len(os.Args) > 2 && os.Args[2] == "reconcile-goal" {
		if err := runGoalReconciliation(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "session" && len(os.Args) > 2 && os.Args[2] == "interrupt-turn" {
		if err := runNativeInterrupt(os.Args[3:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "session" && len(os.Args) > 2 && os.Args[2] == "reconcile-interrupt" {
		if err := runNativeInterruptReconciliation(os.Args[3:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "task" && len(os.Args) > 2 && os.Args[2] == "approve-review" {
		if err := runReviewApproval(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if os.Args[1] == "task" && len(os.Args) > 2 {
		var run func([]string) error
		switch os.Args[2] {
		case "repair-review":
			run = runReviewRepair
		case "authorize-capture-repair":
			run = runAuthorizeCaptureRepair
		case "close-capture-repair":
			run = runCloseCaptureRepair
		case "admit-artifact":
			run = runCommittedArtifactAdmission
		case "verify-artifact":
			run = runCommittedArtifactVerification
		case "prepare-artifact":
			run = func(args []string) error { return runArtifactCandidate(args, os.Stdout) }
		case "repair-native":
			run = runNativeTaskRepair
		case "archive-interrupted-writer":
			run = runManagedRepairArchive
		}
		if run != nil {
			if err := run(os.Args[3:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			return
		}
	}
	if os.Args[1] == "setup" {
		runSetup()
		return
	}
	if os.Args[1] == "bootstrap" {
		runBootstrap()
		return
	}
	if os.Args[1] == "enroll" {
		runEnroll()
		return
	}
	if os.Args[1] == "activate" {
		runActivate()
		return
	}
	if os.Args[1] == "restore" {
		runRestore()
		return
	}
	if os.Args[1] == "reconcile" {
		runReconcileReadOnly(dbPath)
		return
	}
	_ = os.MkdirAll(filepath.Dir(dbPath), 0700)
	s, err := store.Open(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer s.Close()
	switch os.Args[1] {
	case "session":
		runSession(s)
	case "finding":
		runFinding(s)
	case "knowledge":
		runKnowledge(s)
	case "backup":
		runBackup(s)
	case "demo":
		project := ""
		if len(os.Args) > 2 && os.Args[2] == "--project" && len(os.Args) > 3 {
			project = os.Args[3]
		}
		var v map[string]any
		var e error
		if project == "" {
			v, e = s.Demo()
		} else {
			v, e = s.DemoForProject(project)
		}
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(v))
	case "status":
		f := flag.NewFlagSet("status", flag.ExitOnError)
		id := f.String("task", "", "task id")
		project := f.String("project", "", "project id")
		_ = f.Parse(os.Args[2:])
		if *id == "" || *project == "" {
			fmt.Fprintln(os.Stderr, "--task and --project required")
			os.Exit(2)
		}
		v, e := s.StatusForProject(*id, *project)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(v))
	case "task":
		runTask(s)
	case "policy":
		runPolicy(s)
	case "outbox":
		runOutbox(s)
	case "reconcile":
		f := flag.NewFlagSet("reconcile", flag.ExitOnError)
		project := f.String("project", "", "project id")
		artifacts := f.String("artifacts", "", "artifact root")
		_ = f.Parse(os.Args[2:])
		if *project == "" {
			fmt.Fprintln(os.Stderr, "--project required")
			os.Exit(2)
		}
		v, e := s.ReconcileReport(*project, *artifacts)
		if e != nil {
			fmt.Fprintln(os.Stderr, e)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(v))
	default:
		_ = core.Pending
		fmt.Fprintln(os.Stderr, "unsupported command")
		os.Exit(2)
	}
}

func runPolicy(s *store.Store) {
	if len(os.Args) < 3 || (os.Args[2] != "get" && os.Args[2] != "set-concurrency") {
		fmt.Fprintln(os.Stderr, "usage: agent-harness policy get|set-concurrency --project <id>")
		os.Exit(2)
	}
	operation := os.Args[2]
	f := flag.NewFlagSet("policy "+operation, flag.ExitOnError)
	project := f.String("project", "", "project id")
	var result map[string]int
	var err error
	if operation == "set-concurrency" {
		version := f.Int("expected-version", 0, "current project policy version")
		limit := f.Int("limit", 0, "maximum simultaneous assignments, 1 through 4")
		confirm := f.Bool("confirm", false, "explicit operator authorization")
		_ = f.Parse(os.Args[3:])
		if !*confirm {
			fmt.Fprintln(os.Stderr, "--confirm is required to change project concurrency")
			os.Exit(2)
		}
		result, err = s.SetProjectConcurrency(*project, *version, *limit)
	} else {
		_ = f.Parse(os.Args[3:])
		result, err = s.ProjectConcurrency(*project)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "project_id": *project, "concurrency_policy": result}))
}

func runOutbox(s *store.Store) {
	if len(os.Args) < 3 || os.Args[2] != "reconcile" {
		fmt.Fprintln(os.Stderr, "usage: agent-harness outbox reconcile --project <id> --outbox <id> --request-id <id> --reason <text> --confirm")
		os.Exit(2)
	}
	f := flag.NewFlagSet("outbox reconcile", flag.ExitOnError)
	project := f.String("project", "", "project id")
	outbox := f.String("outbox", "", "unresolved directive outbox id")
	request := f.String("request-id", "", "idempotent reconciliation request id")
	reason := f.String("reason", "", "operator reconciliation disposition")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	_ = f.Parse(os.Args[3:])
	if !*confirm {
		fmt.Fprintln(os.Stderr, "--confirm is required")
		os.Exit(1)
	}
	result, err := s.ReconcileUnknownOutbox(*project, *outbox, *request, *reason)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	result["ok"] = true
	result["operation"] = "outbox_reconcile"
	fmt.Println(store.Marshal(result))
}

func runTask(s *store.Store) {
	if len(os.Args) < 3 || (os.Args[2] != "admit" && os.Args[2] != "recover" && os.Args[2] != "writer-status" && os.Args[2] != "block" && os.Args[2] != "unblock" && os.Args[2] != "prioritize") {
		fmt.Fprintln(os.Stderr, "usage: agent-harness task admit|admit-artifact|verify-artifact|approve-review|repair-review|authorize-capture-repair|close-capture-repair|recover|archive-interrupted-writer|repair-native|writer-status|block|unblock|prioritize ...")
		os.Exit(2)
	}
	if os.Args[2] == "block" || os.Args[2] == "unblock" {
		runTaskBlock(s, os.Args[2])
		return
	}
	if os.Args[2] == "prioritize" {
		runTaskPrioritize(s)
		return
	}
	if os.Args[2] == "writer-status" {
		f := flag.NewFlagSet("task writer-status", flag.ExitOnError)
		project := f.String("project", "", "project id")
		task := f.String("task", "", "task id")
		generation := f.Int("generation", 0, "assignment generation")
		_ = f.Parse(os.Args[3:])
		if *project == "" || *task == "" || *generation < 1 {
			fmt.Fprintln(os.Stderr, "--project, --task and --generation are required")
			os.Exit(2)
		}
		result, err := s.AssignmentWriterStatus(*project, *task, *generation)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		result["ok"] = true
		result["operation"] = "task_writer_status"
		fmt.Println(store.Marshal(result))
		return
	}
	if os.Args[2] == "recover" {
		f := flag.NewFlagSet("task recover", flag.ExitOnError)
		project := f.String("project", "", "project id")
		task := f.String("task", "", "task id")
		generation := f.Int("generation", 0, "stale assignment generation")
		reason := f.String("reason", "", "bounded operator recovery reason")
		confirm := f.Bool("confirm", false, "confirm the external writer is stopped and requeue is authorized")
		_ = f.Parse(os.Args[3:])
		if !*confirm {
			fmt.Fprintln(os.Stderr, "--confirm is required after verifying the external writer is stopped")
			os.Exit(1)
		}
		result, err := s.RecoverStaleAssignment(*project, *task, *generation, *reason)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		result["ok"] = true
		result["operation"] = "task_recover"
		fmt.Println(store.Marshal(result))
		return
	}
	f := flag.NewFlagSet("task admit", flag.ExitOnError)
	project := f.String("project", "", "project id")
	missionID := f.String("mission", "", "existing mission id")
	objective := f.String("objective", "", "bounded task objective")
	gate := f.String("gate", "", "required acceptance gate")
	role := f.String("role", "coordinator", "required worker role")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	var dependencies []string
	f.Func("depends-on", "prerequisite task id in this mission, repeatable", func(taskID string) error {
		dependencies = append(dependencies, taskID)
		return nil
	})
	_ = f.Parse(os.Args[3:])
	if !*confirm {
		fmt.Fprintln(os.Stderr, "explicit confirmation is required")
		os.Exit(1)
	}
	mission, task, err := s.AdmitTaskForMission(*project, *missionID, *objective, *gate, *role, dependencies)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "task_admit", "mission_id": mission.MissionID, "task_id": task.ID, "project_id": project, "state": task.State, "required_gate": task.RequiredGate, "required_role": task.RequiredRole}))
}

func runReconcileReadOnly(dbPath string) {
	f := flag.NewFlagSet("reconcile", flag.ExitOnError)
	project := f.String("project", "", "project id")
	artifacts := f.String("artifacts", "", "artifact root")
	_ = f.Parse(os.Args[2:])
	if *project == "" {
		fmt.Fprintln(os.Stderr, "--project required")
		os.Exit(2)
	}
	s, err := store.OpenReadOnly(dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer s.Close()
	v, err := s.ReconcileReport(*project, *artifacts)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(v))
}

func runSetup() {
	f := flag.NewFlagSet("setup", flag.ExitOnError)
	root := f.String("project-root", "", "canonical project root")
	profile := f.String("profile", "dogfood", "disposable, dogfood or production-like")
	_ = f.Parse(os.Args[2:])
	m, err := activation.Setup(*root, *profile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "setup", "manifest": m, "dispatch": "MANUAL"}))
}

func runBootstrap() {
	f := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	root := f.String("project-root", "", "canonical project root")
	profile := f.String("profile", "dogfood", "disposable, dogfood or production-like")
	_ = f.Parse(os.Args[2:])
	result, err := activation.Bootstrap(*root, *profile)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "bootstrap", "result": result, "next": "start a fresh native session in this project; approve enrollment when prompted"}))
}

func runEnroll() {
	if len(os.Args) < 3 || os.Args[2] != "self" {
		fmt.Fprintln(os.Stderr, "usage: agent-harness enroll self --project-root <path> --session <id> [--role coordinator|implementation|reviewer|watchdog|acquisition|security]")
		os.Exit(2)
	}
	f := flag.NewFlagSet("enroll self", flag.ExitOnError)
	root := f.String("project-root", "", "registered project root")
	session := f.String("session", "", "observed native session binding")
	role := f.String("role", "coordinator", "coordinator, implementation, reviewer, watchdog, acquisition or security")
	_ = f.Parse(os.Args[3:])
	m, err := activation.Load(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	e, err := activation.SelfEnroll(m, *session, *role)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "enroll", "status": "PENDING", "approval_code": e.Code, "expires_at": e.ExpiresAt, "project_id": m.ProjectID, "session_id": e.SessionID, "role": e.Role}))
}

func runActivate() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: agent-harness activate preflight|approve|rollback-authority|evidence|canary-start|canary-reconcile-canceled|canary-verify|task-canary-start|task-canary-verify|reconcile|mission-continue|mission-loop-check|mission-loop-start|mission-loop-stop|canary|dispatch|pause|resume ...")
		os.Exit(2)
	}
	subcommand := os.Args[2]
	f := flag.NewFlagSet("activate "+subcommand, flag.ExitOnError)
	root := f.String("project-root", "", "registered project root")
	code := f.String("code", "", "pending enrollment approval code")
	keepStable := f.Bool("keep-stable-workspace", false, "retain the linked disposable workspace during an approved coordinator transfer")
	owner := f.String("owner", "", "rollback owner")
	procedure := f.String("procedure", "", "rollback procedure")
	evidence := f.String("evidence", "", "operator-observed native canary evidence reference")
	codexPath := f.String("codex-path", "", "absolute Codex executable path for task canary")
	missionID := f.String("mission", "", "mission id for mission-continue")
	requestID := f.String("request-id", "", "idempotent continuation request id")
	everyMinutes := f.Int("every-minutes", 0, "bounded recurring mission wake interval")
	durationHours := f.Int("duration-hours", 0, "bounded mission wake lease duration")
	projectScheduler := f.Bool("project-scheduler-namespace", false, "use a dedicated scheduler directory for the activation wake")
	expectedGeneration := f.Int("expected-generation", 0, "current paused dispatch generation")
	limit := f.Int("limit", 1, "maximum tasks to reconcile (1-10)")
	confirm := f.Bool("confirm", false, "explicit operator confirmation")
	_ = f.Parse(os.Args[3:])
	if *keepStable && (subcommand != "approve" || !*confirm) {
		fmt.Fprintln(os.Stderr, "stable workspace transfer requires activate approve --confirm")
		os.Exit(2)
	}
	if *projectScheduler && subcommand != "canary-start" {
		fmt.Fprintln(os.Stderr, "--project-scheduler-namespace requires canary-start")
		os.Exit(2)
	}
	if subcommand == "mission-loop-check" {
		if *missionID == "" {
			fmt.Fprintln(os.Stderr, "--mission is required")
			os.Exit(2)
		}
		if err := activation.CheckMissionLoop(*root, *missionID); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "mission_loop_check", "route": "OBSERVED", "registration": "NOT_ATTEMPTED"}))
		return
	}
	m, err := activation.Load(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	switch subcommand {
	case "preflight":
		fmt.Println(store.Marshal(activation.PreflightReport(m)))
	case "approve":
		updated, enrollment, err := activation.ApproveWithStableWorkspace(m, *code, *keepStable)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "approve", "manifest": updated, "enrollment": enrollment}))
	case "rollback-authority":
		updated, err := activation.SetRollbackAuthority(m, *owner, *procedure)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "rollback_authority", "manifest": updated}))
	case "evidence":
		updated, err := activation.RecordEvidence(m)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "evidence", "manifest": updated}))
	case "canary-start":
		start := activation.StartCanary
		if *projectScheduler {
			start = activation.StartProjectCanary
		}
		updated, result, err := start(m, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "canary_start", "manifest": updated, "schedule": result}))
	case "canary-reconcile-canceled":
		updated, result, err := activation.ReconcileCanceledCanary(m, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "canary_reconcile_canceled", "manifest": updated, "schedule": result}))
	case "canary-verify":
		updated, result, err := activation.VerifyCanary(m, *evidence, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "canary_verify", "manifest": updated, "schedule": result}))
	case "task-canary-start":
		if *codexPath == "" {
			fmt.Fprintln(os.Stderr, "--codex-path is required")
			os.Exit(2)
		}
		updated, result, err := activation.StartTaskCanary(m, *codexPath, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "task_canary_start", "manifest": updated, "queue": result}))
	case "reconcile":
		result, err := activation.Reconcile(m, *codexPath, *limit, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "reconcile", "result": result}))
	case "mission-continue":
		if *missionID == "" || *requestID == "" || *codexPath == "" {
			fmt.Fprintln(os.Stderr, "--mission, --request-id and --codex-path are required")
			os.Exit(2)
		}
		result, err := activation.ContinueMission(m, *missionID, *requestID, *codexPath, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(result))
	case "mission-loop-start":
		if *missionID == "" || *everyMinutes < 1 || *durationHours < 1 {
			fmt.Fprintln(os.Stderr, "--mission, --every-minutes and --duration-hours are required")
			os.Exit(2)
		}
		updated, result, err := activation.StartMissionLoop(m, *missionID, *everyMinutes, *durationHours, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "mission_loop_start", "manifest": updated, "schedule": result}))
	case "mission-loop-stop":
		updated, result, err := activation.StopMissionLoop(m, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "mission_loop_stop", "manifest": updated, "schedule": result}))
	case "task-canary-verify":
		updated, err := activation.VerifyTaskCanary(m, *evidence, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "task_canary_verify", "manifest": updated}))
	case "canary", "dispatch":
		updated, err := activation.Activate(m, subcommand, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": subcommand, "manifest": updated}))
	case "pause":
		updated, err := activation.Pause(m)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "pause", "manifest": updated}))
	case "resume":
		updated, err := activation.Resume(m, *expectedGeneration, *confirm)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "resume", "manifest": updated}))
	default:
		fmt.Fprintln(os.Stderr, "usage: agent-harness activate preflight|approve|rollback-authority|evidence|canary-start|canary-reconcile-canceled|canary-verify|task-canary-start|task-canary-verify|reconcile|mission-continue|mission-loop-check|mission-loop-start|mission-loop-stop|canary|dispatch|pause ...")
		os.Exit(2)
	}
}

func runBackup(s *store.Store) {
	f := flag.NewFlagSet("backup", flag.ExitOnError)
	out := f.String("out", "", "new backup database path")
	artifacts := f.String("artifacts", "", "optional artifact root to copy")
	_ = f.Parse(os.Args[2:])
	if err := s.BackupWithArtifacts(*out, *artifacts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "backup", "path": *out, "integrity": "ok"}))
}

func runRestore() {
	f := flag.NewFlagSet("restore", flag.ExitOnError)
	in := f.String("in", "", "source backup database path")
	out := f.String("out", "", "new restored database path")
	artifacts := f.String("artifacts", "", "optional restored artifact root")
	_ = f.Parse(os.Args[2:])
	if err := store.RestoreWithArtifacts(*in, *out, *artifacts); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "restore", "path": *out, "integrity": "ok"}))
}

func runSession(s *store.Store) {
	if len(os.Args) < 3 || (os.Args[2] != "enroll" && os.Args[2] != "retire") {
		fmt.Fprintln(os.Stderr, "usage: agent-harness session enroll|retire ...")
		os.Exit(2)
	}
	if os.Args[2] == "retire" {
		f := flag.NewFlagSet("session retire", flag.ExitOnError)
		sessionID := f.String("session", "", "native session id")
		projectID := f.String("project", "", "explicit project id")
		confirm := f.Bool("confirm", false, "explicit operator confirmation")
		_ = f.Parse(os.Args[3:])
		if strings.TrimSpace(*sessionID) == "" || strings.TrimSpace(*projectID) == "" || !*confirm {
			fmt.Fprintln(os.Stderr, "--session, --project and --confirm are required")
			os.Exit(2)
		}
		if err := s.RetireSession(*projectID, *sessionID); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(map[string]any{"ok": true, "operation": "session_retire", "session_id": *sessionID, "project_id": *projectID, "status": "RETIRED"}))
		return
	}
	f := flag.NewFlagSet("session enroll", flag.ExitOnError)
	sessionID := f.String("session", "", "native session id")
	projectID := f.String("project", "", "explicit project id")
	role := f.String("role", "coordinator", "session role")
	_ = f.Parse(os.Args[3:])
	if strings.TrimSpace(*sessionID) == "" || strings.TrimSpace(*projectID) == "" {
		fmt.Fprintln(os.Stderr, "--session and --project are required")
		os.Exit(2)
	}
	if err := s.EnrollSessionForProjectRole(*sessionID, *projectID, *role); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "session_id": *sessionID, "project_id": *projectID, "role": *role, "mode": "operator_enrolled"}))
}

func runFinding(s *store.Store) {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: agent-harness finding record|disposition ...")
		os.Exit(2)
	}
	switch os.Args[2] {
	case "record":
		f := flag.NewFlagSet("finding record", flag.ExitOnError)
		project := f.String("project", "", "project id")
		task := f.String("task", "", "optional task id")
		revision := f.String("revision", "", "exact source revision")
		invariant := f.String("invariant", "", "invariant under review")
		impact := f.String("impact", "", "impact classification")
		confidence := f.String("confidence", "", "confidence classification")
		_ = f.Parse(os.Args[3:])
		v, err := s.RecordFinding(*project, *task, *revision, *invariant, *impact, *confidence)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(v))
	case "disposition":
		f := flag.NewFlagSet("finding disposition", flag.ExitOnError)
		id := f.String("id", "", "finding id")
		project := f.String("project", "", "project id")
		version := f.Int("version", 0, "expected finding version")
		disposition := f.String("disposition", "", "VERIFIED, REJECTED or SUPERSEDED")
		evidence := f.String("evidence", "", "bounded evidence reference")
		currentRevision := f.String("current-revision", "", "revision where disposition was verified")
		_ = f.Parse(os.Args[3:])
		v, err := s.DispositionFinding(*id, *project, *version, *currentRevision, *disposition, *evidence)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(v))
	default:
		fmt.Fprintln(os.Stderr, "usage: agent-harness finding record|disposition ...")
		os.Exit(2)
	}
}

func runKnowledge(s *store.Store) {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: agent-harness knowledge propose|query ...")
		os.Exit(2)
	}
	switch os.Args[2] {
	case "propose":
		f := flag.NewFlagSet("knowledge propose", flag.ExitOnError)
		project := f.String("project", "", "project id")
		kind := f.String("kind", "", "knowledge type")
		scope := f.String("scope", "", "scope")
		source := f.String("source", "", "evidence/source reference")
		confidence := f.String("confidence", "", "low, medium, high or unknown")
		proposition := f.String("proposition", "", "bounded proposition")
		_ = f.Parse(os.Args[3:])
		v, err := s.ProposeKnowledge(*project, *kind, *scope, *source, *confidence, *proposition)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(v))
	case "query":
		f := flag.NewFlagSet("knowledge query", flag.ExitOnError)
		project := f.String("project", "", "project id")
		terms := f.String("terms", "", "bounded search terms")
		limit := f.Int("limit", 50, "maximum results")
		_ = f.Parse(os.Args[3:])
		v, err := s.QueryKnowledge(*project, *terms, *limit)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(store.Marshal(v))
	default:
		fmt.Fprintln(os.Stderr, "usage: agent-harness knowledge propose|query ...")
		os.Exit(2)
	}
}

func runMCP(dbPath string) {
	f := flag.NewFlagSet("mcp", flag.ExitOnError)
	project := f.String("project", "", "explicit project scope")
	db := f.String("db", dbPath, "local database path")
	coordinatorRoot := f.String("coordinator-root", "", "approved project root for delegated coordinator MCP")
	grantVersion := f.Int("grant-version", 0, "delegated coordinator grant version")
	followGrant := f.Bool("follow-grant", false, "follow approved grant renewals in the stable coordinator workspace")
	_ = f.Parse(os.Args[2:])
	if *coordinatorRoot != "" || *grantVersion != 0 || *followGrant {
		explicitScope := false
		f.Visit(func(arg *flag.Flag) {
			explicitScope = explicitScope || arg.Name == "db" || arg.Name == "project"
		})
		if explicitScope {
			fmt.Fprintln(os.Stderr, "coordinator MCP derives its project and database from the approved manifest")
			os.Exit(2)
		}
		var server *mcp.Server
		var err error
		if *followGrant {
			if *coordinatorRoot == "" || *grantVersion != 0 {
				fmt.Fprintln(os.Stderr, "--follow-grant requires --coordinator-root without --grant-version")
				os.Exit(2)
			}
			server, err = openFollowingCoordinatorMCP(*coordinatorRoot)
		} else {
			server, err = openCoordinatorMCP(*coordinatorRoot, *grantVersion)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer server.Store.Close()
		if server.ConfirmPendingWorkspaceCleanup != nil {
			go func() {
				if summary, err := server.ConfirmPendingWorkspaceCleanup(); err != nil {
					fmt.Fprintln(os.Stderr, "workspace startup cleanup could not be confirmed")
				} else if summary != "" {
					fmt.Fprintln(os.Stderr, summary)
				}
			}()
		}
		if err := server.Serve(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if strings.TrimSpace(*project) == "" {
		fmt.Fprintln(os.Stderr, "--project required")
		os.Exit(2)
	}
	if *db == dbPath {
		_ = os.MkdirAll(filepath.Dir(dbPath), 0700)
	}
	s, err := store.Open(*db)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer s.Close()
	writer := mcp.DefaultWriterIdentityForProcess()
	server := &mcp.Server{Store: s, Project: *project, RuntimeID: writer.RuntimeID, ProcessID: writer.ProcessID, ProcessStartedAt: writer.ProcessStartedAt,
		ProjectRuntime: func() (string, activation.SchedulerObservation) {
			return activation.ObservedProjectRuntime(*db, *project)
		}, ReviewArtifactRoot: func() (string, error) { return activation.ObservedReviewArtifactRoot(*db, *project) },
		MeasureWorkerDeliverable: func(w store.Workspace) (store.DirectoryDeliverableMeasurement, error) {
			return measureWorkerDeliverable(*db, *project, w)
		},
		ReadCommittedPrerequisite: func(target store.CommittedPrerequisiteTarget) ([]byte, error) {
			root, err := activation.ObservedWorkerProjectRoot(*db, *project)
			if err != nil || !sameArtifactPath(root, target.Repository) {
				return nil, errors.New("committed prerequisite repository does not match the installed project")
			}
			g := committedArtifactGit{root: root, executable: target.GitExecutable}
			return g.readArtifactBlobWithMode(target.Revision, target.Path, target.Size, target.Mode)
		}}
	if err := server.Serve(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func runHook() {
	f := flag.NewFlagSet("hook", flag.ExitOnError)
	db := f.String("db", "", "local database path")
	instance := f.String("instance", "", "enrolled instance id")
	project := f.String("project", "", "optional project id")
	session := f.String("session", "", "optional enrolled session id")
	eventName := f.String("event", "", "native event name")
	source := f.String("source-version", "", "native source version")
	_ = f.Parse(os.Args[2:])
	if *db == "" || *instance == "" || *eventName == "" {
		fmt.Fprintln(os.Stderr, "--db, --instance and --event are required")
		os.Exit(2)
	}
	raw, err := readHookInput(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	event, normalizeErr := observe.Normalize(*instance, *project, *session, *eventName, *source, raw, time.Now().UTC())
	root := os.Getenv("AGENT_HARNESS_STATE_ROOT")
	if root == "" {
		root = filepath.Join(os.Getenv("LOCALAPPDATA"), "AgentHarness", "instances")
	}
	validatedDB, err := validateScopedDBPath(root, *db)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	s, openErr := store.Open(validatedDB)
	if openErr != nil {
		fmt.Fprintln(os.Stderr, openErr)
		os.Exit(1)
	}
	defer s.Close()
	id, duplicate, recordErr := s.RecordObservation(event)
	if normalizeErr != nil {
		fmt.Println(store.Marshal(map[string]any{"ok": false, "error": "INVALID_HOOK", "event": event}))
		os.Exit(2)
	}
	if recordErr != nil {
		fmt.Fprintln(os.Stderr, recordErr)
		os.Exit(1)
	}
	fmt.Println(store.Marshal(map[string]any{"ok": true, "observation_id": id, "duplicate": duplicate, "event": event}))
}

func readHookInput(r io.Reader) ([]byte, error) {
	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() { b, err := io.ReadAll(io.LimitReader(r, observe.MaxHookBytes+1)); ch <- result{b, err} }()
	select {
	case v := <-ch:
		return v.data, v.err
	case <-time.After(2 * time.Second):
		return nil, errors.New("hook input deadline exceeded")
	}
}

func validateScopedDBPath(root, db string) (string, error) {
	if root == "" || db == "" {
		return "", errors.New("state root and db path are required")
	}
	if strings.HasPrefix(db, `\\`) || strings.HasPrefix(db, `//`) || strings.HasPrefix(db, `\\?\`) || strings.HasPrefix(db, `\\.\`) {
		return "", errors.New("UNC/device db paths are not allowed")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if err = os.MkdirAll(rootAbs, 0700); err != nil {
		return "", err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", err
	}
	dbAbs, err := filepath.Abs(db)
	if err != nil {
		return "", err
	}
	volume := filepath.VolumeName(dbAbs)
	if strings.Contains(strings.TrimPrefix(dbAbs, volume), ":") {
		return "", errors.New("alternate data streams are not allowed")
	}
	parentReal, err := filepath.EvalSymlinks(filepath.Dir(dbAbs))
	if err != nil {
		return "", errors.New("db parent must exist inside state root")
	}
	rootPrefix := strings.ToLower(filepath.Clean(rootReal) + string(os.PathSeparator))
	if !strings.HasPrefix(strings.ToLower(filepath.Clean(parentReal)+string(os.PathSeparator)), rootPrefix) {
		return "", errors.New("db must be inside AGENT_HARNESS_STATE_ROOT")
	}
	if _, statErr := os.Stat(dbAbs); statErr == nil {
		dbReal, evalErr := filepath.EvalSymlinks(dbAbs)
		if evalErr != nil {
			return "", evalErr
		}
		if !strings.HasPrefix(strings.ToLower(filepath.Clean(dbReal)), rootPrefix) {
			return "", errors.New("db resolves outside AGENT_HARNESS_STATE_ROOT")
		}
		return dbReal, nil
	}
	return filepath.Join(parentReal, filepath.Base(dbAbs)), nil
}
