package activation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
	"agent-harness/internal/store"
)

func checkFreshInterruptedWriterRetry(t *testing.T, ctx context.Context, binding CoordinatorBinding, db *store.Store, grant store.CoordinatorGrant,
	control *productiveTaskObserver, old store.Workspace, writer store.NativeWorkerReservation, assignment core.Assignment,
	outbox, turn string, original store.DirectiveTaskContext,
) {
	t.Helper()
	if original.Artifact == nil || original.AgentDefinition == nil || original.Execution == nil {
		t.Fatalf("original writer has incomplete durable context: %+v", original)
	}
	stopCaptureFixtureTurn(t, ctx, grant, control, old, writer.ID, assignment.SessionID, turn, "coordinator_interrupt_writer")
	stopped, more, err := db.CoordinatorManagedWriterRepairs(grant)
	if err != nil || more || len(stopped) != 1 || stopped[0].State != "INTERRUPTED_ASSIGNMENT_RETAINED" ||
		stopped[0].TurnID != turn || stopped[0].OutboxID != outbox || stopped[0].AssignmentID != assignment.ID {
		t.Fatalf("fresh writer did not produce an observed interruption for the original turn: %+v, %v", stopped, err)
	}
	const partial = "Unaccepted fixture output from the interrupted generation.\n"
	oldFile := filepath.Join(old.Directory, original.Artifact.Path)
	if err := os.WriteFile(oldFile, []byte(partial), 0600); err != nil {
		t.Fatal(err)
	}
	newProfile := original.AgentDefinition.AgentDefinitionInput
	newProfile.Instructions = "Fixture profile revision published after the first assignment."
	if published, err := db.CoordinatorPublishAgentDefinition(grant, original.AgentDefinition.Name, original.AgentDefinition.Version, newProfile); err != nil ||
		published.Version != original.AgentDefinition.Version+1 {
		t.Fatalf("could not advance the available profile: %+v, %v", published, err)
	}
	if err := db.PauseDispatch(); err != nil {
		t.Fatal(err)
	}
	quarantine, err := db.RecoverStaleAssignment(grant.ProjectID, assignment.TaskID, assignment.Generation, "fixture observed exact terminal interruption and retained the first worktree")
	if err != nil || quarantine["state"] != core.Blocked {
		t.Fatalf("interrupted fresh writer did not enter quarantine: %+v, %v", quarantine, err)
	}
	if _, err := db.ReconcileUnknownOutbox(grant.ProjectID, outbox, "settle-fresh-retry-directive", "fixture operator settled the exact interrupted delivery"); err != nil {
		t.Fatal(err)
	}
	harness, root := os.Getenv("AGENT_HARNESS_PRODUCTIVE_TEST_HARNESS"), binding.Manifest.ProjectRoot
	archiveArgs := []string{"task", "archive-interrupted-writer", "--project-root", root, "--outbox", outbox, "--turn", turn, "--confirm-exclusive-runtime-custody"}
	repairArgs := []string{"task", "repair-native", "--project-root", root, "--task", assignment.TaskID,
		"--outbox", outbox, "--expected-version", fmt.Sprint(quarantine["version"]), "--generation", fmt.Sprint(assignment.Generation),
		"--request-id", "authorize-one-fresh-retry", "--reason", "Disposable fixture confirmed old workspace custody", "--confirm"}
	if output, err := exec.CommandContext(ctx, harness, repairArgs...).CombinedOutput(); err == nil || !strings.Contains(string(output), "verified archive") {
		t.Fatalf("retry authorization did not require archive first: %s, %v", output, err)
	}
	fixture, err := sql.Open("sqlite", binding.Database)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET started_turn_id=? WHERE reservation_id=?`, core.NewID(), writer.ID); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(ctx, harness, archiveArgs...).CombinedOutput(); err == nil || !strings.Contains(string(output), "exact quarantined writer") {
		t.Fatalf("archive accepted an interruption that no longer matches the recorded fresh turn: %s, %v", output, err)
	}
	if items, _, err := db.CoordinatorManagedWriterRepairs(grant); err != nil || len(items) != 0 {
		t.Fatalf("repair inventory advertised a mismatched fresh turn: %+v, %v", items, err)
	}
	if _, err := fixture.Exec(`UPDATE fresh_writer_contexts SET started_turn_id=? WHERE reservation_id=?`, turn, writer.ID); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"OBSERVED_ARCHIVED", "ARCHIVE_RECORDED"} {
		output, err := exec.CommandContext(ctx, harness, archiveArgs...).CombinedOutput()
		var archive WorkerStatus
		if err != nil || json.Unmarshal(output, &archive) != nil || archive.Execution != want || archive.Enrollment != core.SessionRetired ||
			archive.Provision.ID != writer.ID || archive.Provision.WorkspaceID != old.ID {
			t.Fatalf("fresh retry archive did not confirm the original reservation: %s, %v", output, err)
		}
	}
	output, err := exec.CommandContext(ctx, harness, repairArgs...).CombinedOutput()
	var repair struct {
		State   string
		Version int
	}
	if err != nil || json.Unmarshal(output, &repair) != nil || repair.State != core.Ready || repair.Version == 0 {
		t.Fatalf("could not authorize exactly one fresh retry: %s, %v", output, err)
	}
	generation, err := db.DispatchGeneration()
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ResumeDispatchWithManifest(grant.ProjectID, grant.SessionID, generation, nil); err != nil {
		t.Fatal(err)
	}
	var worktree store.Workspace
	if err := callProductiveCoordinator(ctx, control, "coordinator_workspace_prepare", map[string]string{
		"request_id": "fresh-retry-worktree", "workstream_id": old.WorkstreamID,
	}, &worktree); err != nil || worktree.State != "READY" || worktree.ID == old.ID || worktree.BaseRevision != old.BaseRevision {
		t.Fatalf("could not prepare the fresh retry worktree: %+v, %v", worktree, err)
	}
	if _, err := os.Lstat(filepath.Join(worktree.Directory, original.Artifact.Path)); !os.IsNotExist(err) {
		t.Fatalf("replacement started with an unaccepted partial file: %v", err)
	}
	args := map[string]any{"request_id": "launch-fresh-retry", "workspace_id": worktree.ID, "task_id": assignment.TaskID, "expected_version": repair.Version}
	var launched struct {
		Reservation store.NativeWorkerReservation
		Delivery    map[string]string
		Generation  int
		Turn        string `json:"started_turn_id"`
	}
	if err := callProductiveCoordinator(ctx, control, "coordinator_launch_fresh_writer", args, &launched); err != nil ||
		launched.Reservation.State != store.NativeWorkerObserved || launched.Reservation.NativeSessionID == assignment.SessionID ||
		launched.Turn == "" || launched.Turn == turn || launched.Generation != assignment.Generation+1 || launched.Delivery["outbox_id"] == outbox {
		t.Fatalf("replacement did not start a distinct fresh generation: %+v, %v", launched, err)
	}
	next := core.Assignment{ID: launched.Delivery["assignment_id"], TaskID: assignment.TaskID,
		SessionID: launched.Reservation.NativeSessionID, Generation: launched.Generation}
	receipt, err := db.DirectiveStatusForWorker(grant.ProjectID, next, launched.Delivery["outbox_id"])
	recovered, ok := receipt["task_context"].(store.DirectiveTaskContext)
	if err != nil || !ok || recovered.AgentDefinition == nil || *recovered.AgentDefinition != *original.AgentDefinition ||
		recovered.Execution == nil || recovered.Execution.Workspace != worktree.Directory || recovered.Execution.BaseRevision != old.BaseRevision ||
		recovered.Execution.Workflow != original.Execution.Workflow || recovered.Execution.WorkflowVersion != original.Execution.WorkflowVersion ||
		recovered.Objective != original.Objective || recovered.RequiredGate != original.RequiredGate ||
		recovered.Artifact == nil || *recovered.Artifact != *original.Artifact {
		t.Fatalf("replacement lost its durable objective, profile or artifact policy: %+v, %v", receipt, err)
	}
	readNativeFreshTaskProfile(t, ctx, grant.NativeSocket, grant.WritableCodexProfile, grant.ProjectID, next, launched.Delivery["outbox_id"], *original.AgentDefinition)
	prior, err := db.HistoricalDirectiveStatus(grant.ProjectID, assignment, outbox)
	if err != nil || prior["state"] != "RECONCILED_UNKNOWN" {
		t.Fatalf("replacement changed the earlier delivery disposition: %+v, %v", prior, err)
	}
	archived, err := db.ManagedWriterRepairForArchive(grant.ProjectID, outbox, turn, false)
	if err != nil || !archived.Archived || archived.TurnID != turn || archived.Worker.ID != writer.ID || archived.Workspace.ID != old.ID {
		t.Fatalf("replacement lost the exact archived turn and worktree: %+v, %v", archived, err)
	}
	checkProductiveWriterFile(t, oldFile, partial)
	t.Logf("fresh retry started native turn %s at generation %d with the original profile v%d and policy; archived turn %s and partial worktree %s remained recorded",
		launched.Turn, launched.Generation, recovered.AgentDefinition.Version, turn, old.ID)
}
