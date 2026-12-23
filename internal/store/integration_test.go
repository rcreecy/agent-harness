package store

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"agent-harness/internal/core"
)

func TestCoordinatorIntegrationReadbackKeepsExactVerifierEvidence(t *testing.T) {
	s, grant, _ := sessionAuthorityFixture(t)
	foreign, _, err := s.AdmitProjectTask(grant.ProjectID, "different mission", "TEST")
	if err != nil {
		t.Fatal(err)
	}
	const base = "1111111111111111111111111111111111111111"
	const revision = "2222222222222222222222222222222222222222"
	root := t.TempDir()
	seed := func(mission, id string) IntegrationCandidate {
		t.Helper()
		w, err := s.ReserveWorktree(grant.ProjectID, mission, "", root, filepath.Join(root, "pool"), base, id)
		if err != nil {
			t.Fatal(err)
		}
		c := IntegrationCandidate{ID: id, ProjectID: grant.ProjectID, MissionID: mission, RequestID: id,
			TargetRef: "refs/heads/agent-harness/fixture", TargetRevision: base,
			LeftWorkspace: w.ID, LeftRevision: revision, Revision: revision, State: "READY"}
		if _, err := s.db.Exec(`INSERT INTO integration_candidates(`+integrationColumns+`,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,'','')`, c.ID, c.ProjectID, c.MissionID, c.RequestID, c.TargetRef, c.TargetRevision,
			w.ID, w.ID, c.LeftRevision, c.RightRevision, c.Revision, c.State, c.Evidence); err != nil {
			t.Fatal(err)
		}
		return c
	}
	unchecked := seed(grant.MissionID, "unchecked")
	rejected, err := s.RecordIntegrationCheck(seed(grant.MissionID, "rejected"), "REJECTED", IntegrationCheckEvidence{
		RecipeSHA256: strings.Repeat("a", 64), ExecutableSHA256: strings.Repeat("b", 64), ExitCode: 7, DurationMs: 11,
	})
	if err != nil {
		t.Fatal(err)
	}
	seed(foreign.MissionID, "foreign")
	want, found, err := s.IntegrationCheckEvidence(rejected)
	if err != nil || !found {
		t.Fatalf("expected recorded rejection: %+v, %v", want, err)
	}
	replacement, err := s.IssueCoordinatorGrant(grant.ProjectID, grant.MissionID, grant.SessionID, grant.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	read, err := OpenReadOnly(s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	if _, _, err := read.CoordinatorIntegrationCandidates(grant); !errors.Is(err, core.ErrStaleVersion) {
		t.Fatalf("displaced grant retained access: %v", err)
	}
	rows, truncated, err := read.CoordinatorIntegrationCandidates(replacement)
	if err != nil || truncated || len(rows) != 2 {
		t.Fatalf("unexpected scoped inventory: %+v, %v, %v", rows, truncated, err)
	}
	for _, item := range rows {
		switch item.ID {
		case rejected.ID:
			if item.IntegrationCandidate != rejected || item.ObservedCheck == nil || *item.ObservedCheck != want ||
				item.ObservedCheck.ID != rejected.Evidence || item.ObservedCheck.ExitCode != 7 {
				t.Fatalf("rejected candidate lost its exact recorded check: %+v", item)
			}
		case unchecked.ID:
			if item.IntegrationCandidate != unchecked || item.ObservedCheck != nil {
				t.Fatalf("unchecked candidate acquired verifier evidence: %+v", item)
			}
		default:
			t.Fatalf("foreign candidate disclosed: %+v", item)
		}
	}
}
