package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

type respecUpgradeFixture struct {
	Grant       CoordinatorGrant
	Profile     AgentDefinition
	Workspace   Workspace
	Reservation NativeWorkerReservation
	Assignment  core.Assignment
	Outbox      string
	Delivery    map[string]string
	EvidenceID  string
	Report      map[string]any
	Writer      respecUpgradeWriter
}

type respecUpgradeWriter struct {
	Workspace   Workspace
	Reservation NativeWorkerReservation
	Assignment  core.Assignment
	Outbox      string
	Delivery    map[string]string
}

// Copy this probe into the pre-respec source and run it there with
// AGENT_HARNESS_RESPEC_SEED set to a new database path. Then verify that
// database from this source with AGENT_HARNESS_RESPEC_VERIFY.
func TestRespecUpgradeFromBaseline(t *testing.T) {
	if path := os.Getenv("AGENT_HARNESS_RESPEC_SEED"); path != "" {
		seedRespecUpgrade(t, path)
		return
	}
	path := os.Getenv("AGENT_HARNESS_RESPEC_VERIFY")
	if path == "" {
		t.Skip("requires a database seeded by the pre-respec source")
	}
	body, err := os.ReadFile(path + ".expected.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected respecUpgradeFixture
	if err := json.Unmarshal(body, &expected); err != nil {
		t.Fatal(err)
	}
	// The seed is a closed SQLite backup. Upgrade a separate copy so the
	// historical fixture can validate another build without reseeding.
	legacyBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	upgradePath := filepath.Join(t.TempDir(), "upgrade.db")
	if err := os.WriteFile(upgradePath, legacyBytes, 0600); err != nil {
		t.Fatal(err)
	}
	legacy, err := OpenReadOnly(upgradePath)
	if err != nil {
		t.Fatal(err)
	}
	checkRespecSchema(t, legacy, false)
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		upgraded, err := Open(upgradePath)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = upgraded.Close() })
		checkRespecSchema(t, upgraded, true)
		actual := readRespecUpgrade(t, upgraded, expected)
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("upgrade changed legacy identity or provenance: got %+v, want %+v", actual, expected)
		}
		review, err := upgraded.CoordinatorAdmitTask(expected.Grant, "contending-review", "Independent ready review", IndependentReviewGate, core.RoleReviewer, nil)
		if err != nil || review.State != core.Ready {
			t.Fatalf("contending reviewer was ineligible: %+v, %v", review, err)
		}
		if _, err := upgraded.ReserveSnapshotReviewer(expected.Grant, "duplicate-after-upgrade", expected.Workspace.ID,
			review.ID, review.Version); err == nil || !strings.Contains(err.Error(), "exact unbound ready snapshot") {
			t.Fatal("upgraded store allowed another reservation on the owned snapshot")
		}
		write, err := upgraded.CoordinatorAdmitTask(expected.Grant, "contending-writer", "Independent ready implementation", "TEST", core.RoleImplementation, nil)
		if err != nil || write.State != core.Ready {
			t.Fatalf("contending writer was ineligible: %+v, %v", write, err)
		}
		if _, err := upgraded.ReserveWorkspaceWriter(expected.Grant, "duplicate-writer-after-upgrade", expected.Writer.Workspace.ID,
			write.ID, write.Version); err == nil || !strings.Contains(err.Error(), "workspace_native_writers.workspace_id") {
			t.Fatalf("upgraded store failed to preserve writer exclusivity: %v", err)
		}
		if err := upgraded.Close(); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("preserved grant %d, profile %s v%d, snapshot %s, outbox %s and pending evidence %s",
		expected.Grant.Version, expected.Profile.Name, expected.Profile.Version, expected.Workspace.ID, expected.Outbox, expected.EvidenceID)
	t.Logf("preserved writer assignment %s, worktree %s and outbox %s",
		expected.Writer.Assignment.ID, expected.Writer.Workspace.ID, expected.Writer.Outbox)
}

func checkRespecSchema(t *testing.T, db *Store, want bool) {
	t.Helper()
	var present bool
	if err := db.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='fresh_writer_contexts')`).Scan(&present); err != nil || present != want {
		t.Fatalf("fresh execution schema present=%t, want %t: %v", present, want, err)
	}
}

// With the opt-in baseline seed, exercise rollback on a copy of the actual
// pre-respec database. The default fixture checks the same transaction boundary.
func TestRespecMigrationFailureRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "failed-upgrade.db")
	if seed := os.Getenv("AGENT_HARNESS_RESPEC_VERIFY"); seed != "" {
		body, err := os.ReadFile(seed)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := openDatabase(path, "")
	if err != nil {
		t.Fatal(err)
	}
	// Collide with a later-DDL table so migration reaches and then fails
	// creation of the governance index after the initial schema statements.
	if _, err := db.Exec(`CREATE TABLE governance_revisions (fixture_fault TEXT)`); err != nil {
		t.Fatal(err)
	}
	const schema = `SELECT COALESCE(group_concat(sql, char(10)), '') FROM
		(SELECT sql FROM sqlite_schema WHERE sql IS NOT NULL ORDER BY type, name)`
	var before string
	if err := db.QueryRow(schema).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if upgraded, err := Open(path); err == nil {
		_ = upgraded.Close()
		t.Fatal("migration accepted the injected schema failure")
	} else if !strings.Contains(err.Error(), "no such column: project_id") {
		t.Fatalf("migration did not reach the injected failure: %v", err)
	}
	db, err = openDatabase(path, "mode=ro&_pragma=query_only(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var after string
	if err := db.QueryRow(schema).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatal("failed migration changed the original schema")
	}
}

func seedRespecUpgrade(t *testing.T, path string) {
	t.Helper()
	f := newWorkerHoldFixture(t)
	checkRespecSchema(t, f.db, false)
	f.grant.SnapshotReviewerProfile = t.TempDir()
	f.grant.ArtifactGitExecutable = coordinatorExecutableFixture(t)
	f.grant.WorkspaceWriters, f.grant.AllowWorkspaceCapture = true, true
	f.grant.WritableCodexProfile = t.TempDir()
	f.grant.MaxConcurrency = 3
	grant := issueNativeWorkerFixture(t, f.db, f.grant)
	if _, err := f.db.SetProjectConcurrency(grant.ProjectID, 1, 3); err != nil {
		t.Fatal(err)
	}
	profile, err := f.db.CoordinatorPublishAgentDefinition(grant, "baseline-reviewer", 0, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Review the baseline snapshot", Instructions: "Use the exact retained snapshot.",
	})
	if err != nil {
		t.Fatal(err)
	}
	workflow, err := f.db.CoordinatorPublishTeamDefinition(grant, "baseline-workflow", 0, []TeamStage{{
		ID: "review", Role: core.RoleReviewer, Objective: "Review the baseline fixture", Gate: IndependentReviewGate, AgentDefinition: &profile.AgentDefinitionRef,
	}})
	if err != nil {
		t.Fatal(err)
	}
	team, err := f.db.CoordinatorInstantiateTeam(grant, "baseline-team", TeamInstanceInput{
		Name: "baseline-team", DefinitionName: workflow.Name, DefinitionVersion: workflow.Version, Objective: "Preserve legacy review custody",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.CoordinatorPublishAgentDefinition(grant, profile.Name, profile.Version, AgentDefinitionInput{
		Role: core.RoleReviewer, Description: "Later reviewer profile", Instructions: "This revision must leave the earlier workflow pin intact.",
	}); err != nil {
		t.Fatal(err)
	}
	task := team.Stages[0]
	workspace, err := f.db.ReserveRevisionSnapshot(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err = f.db.TransitionWorkspace(workspace, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err = f.db.RecordRevisionSnapshotDirectory(workspace, "fixture-identity")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err = f.db.TransitionWorkspace(workspace, "READY", workspace.AdminID, "")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := f.db.ReserveSnapshotReviewer(grant, "baseline-worker", workspace.ID, task.TaskID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	worker, err = f.db.FinishNativeWorker(grant, worker.ID, NativeWorkerObserved, "12345678-abcd-7abc-8abc-123456789abc")
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := f.db.ClaimAndQueueDelegatedTaskDirective(grant, task.TaskID, worker.NativeSessionID, task.Version, "baseline-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	const queue = "baseline-fixture-queue"
	if err := f.db.SetOutboxSubmittedUnknown(outbox, queue); err != nil {
		t.Fatal(err)
	}
	handoff, err := f.db.CompleteNativeHandoff(NativeHandoff{ProjectID: grant.ProjectID, Assignment: assignment, OutboxID: outbox,
		QueueID: queue, Receipt: "sha256:fixture", Payload: "Review report", Kind: IndependentReviewGate, Outcome: "PASS", ReviewText: "Baseline review fixture"})
	if err != nil {
		t.Fatal(err)
	}
	expected := readRespecUpgrade(t, f.db, respecUpgradeFixture{Grant: grant, Workspace: workspace, Reservation: worker,
		Assignment: assignment, Outbox: outbox, EvidenceID: handoff["evidence_id"], Writer: seedRespecWriter(t, f.db, grant)})
	// The baseline report projection omitted the claim outcome even though
	// the corresponding evidence already stored it.
	var outcome string
	if err := f.db.db.QueryRow(`SELECT outcome FROM evidence WHERE id=?`, expected.EvidenceID).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	expected.Report["claim_outcome"] = outcome
	if expected.Profile != profile || expected.Delivery["queued_message_id"] != queue || expected.Report["decision_state"] != "AWAITING_OPERATOR_ATTESTATION" {
		t.Fatalf("baseline fixture did not record the expected evidence: %+v", expected)
	}
	if err := f.db.Backup(path); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(expected)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".expected.json", body, 0600); err != nil {
		t.Fatal(err)
	}
}

func readRespecUpgrade(t *testing.T, db *Store, fixture respecUpgradeFixture) respecUpgradeFixture {
	t.Helper()
	var err error
	fixture.Grant, err = db.CoordinatorGrant(fixture.Grant.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	fixture.Reservation, _, err = db.CoordinatorNativeWorker(fixture.Grant, fixture.Reservation.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixture.Workspace, err = db.Workspace(fixture.Grant.ProjectID, fixture.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	status, err := db.DirectiveStatusForWorker(fixture.Grant.ProjectID, fixture.Assignment, fixture.Outbox)
	if err != nil {
		t.Fatal(err)
	}
	context, ok := status["task_context"].(DirectiveTaskContext)
	if !ok || context.AgentDefinition == nil || context.SnapshotRevision != fixture.Workspace.BaseRevision {
		t.Fatalf("legacy assignment lost its pinned profile or snapshot: %+v", status)
	}
	fixture.Profile = *context.AgentDefinition
	if err := db.db.QueryRow(`SELECT state FROM assignments WHERE id=? AND task_id=? AND generation=?`,
		fixture.Assignment.ID, fixture.Assignment.TaskID, fixture.Assignment.Generation).Scan(&fixture.Assignment.State); err != nil {
		t.Fatal(err)
	}
	fixture.Delivery, err = db.HistoricalDirectiveStatus(fixture.Grant.ProjectID, fixture.Assignment, fixture.Outbox)
	if err != nil {
		t.Fatal(err)
	}
	report, err := db.CoordinatorNativeReviewArtifact(fixture.Grant, fixture.Assignment.TaskID, fixture.EvidenceID)
	if err != nil {
		t.Fatal(err)
	}
	fixture.Report = nil
	if err := json.Unmarshal([]byte(Marshal(report)), &fixture.Report); err != nil {
		t.Fatal(err)
	}
	writer := &fixture.Writer
	writer.Workspace, err = db.Workspace(fixture.Grant.ProjectID, writer.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	writer.Reservation, _, err = db.CoordinatorNativeWorker(fixture.Grant, writer.Reservation.ID)
	if err != nil {
		t.Fatal(err)
	}
	writer.Delivery, err = db.DirectiveStatus(fixture.Grant.ProjectID, writer.Assignment, writer.Outbox)
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func seedRespecWriter(t *testing.T, db *Store, grant CoordinatorGrant) respecUpgradeWriter {
	t.Helper()
	_, task, err := db.AdmitTaskForMission(grant.ProjectID, grant.MissionID, "Write in the owned baseline worktree", "TEST", core.RoleImplementation, nil)
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := db.ReserveWorktree(grant.ProjectID, grant.MissionID, "", "repo", "pool", strings.Repeat("a", 40), "worktree")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err = db.TransitionWorkspace(workspace, "PROVISIONING", "", "")
	if err != nil {
		t.Fatal(err)
	}
	workspace, err = db.TransitionWorkspace(workspace, "READY", workspace.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	reservation, err := db.ReserveWorkspaceWriter(grant, "baseline-writer", workspace.ID, task.ID, task.Version)
	if err != nil {
		t.Fatal(err)
	}
	reservation, err = db.FinishNativeWorker(grant, reservation.ID, NativeWorkerObserved, "ac0a93e2-7765-7062-85f5-969c8e486a4b")
	if err != nil {
		t.Fatal(err)
	}
	assignment, outbox, _, err := db.ClaimAndQueueDelegatedTaskDirective(grant, task.ID, reservation.NativeSessionID, task.Version, "baseline-write-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetOutboxSubmittedUnknown(outbox, "baseline-writer-queue"); err != nil {
		t.Fatal(err)
	}
	return respecUpgradeWriter{Workspace: workspace, Reservation: reservation, Assignment: assignment, Outbox: outbox}
}
