package mcp

import (
	"strings"
	"testing"

	"agent-harness/internal/store"
)

func TestProjectObjectiveHistory(t *testing.T) {
	db := newTestStore(t)
	defer db.Close()
	a, _ := projectFixtureTask(t, db, "Parser", "writer-a")
	b, _ := projectFixtureTask(t, db, "Guide", "writer-b")
	if err := db.EnrollSessionForProject("coordinator", "lab"); err != nil {
		t.Fatal(err)
	}
	gb, err := db.IssueCoordinatorObjectiveGrant("lab", b.MissionID, "coordinator", 0, 2, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorAmendObjective(gb, "r1", 1, "FAKE_FOREIGN_42"); err != nil {
		t.Fatal(err)
	}
	g, err := db.IssueCoordinatorObjectiveGrant("lab", a.MissionID, "coordinator", gb.Version, 2, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorAmendObjective(g, "r1", 1, "ARM64 draft"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CoordinatorAmendObjective(g, "r2", 2, `ARM64 with guide src/guide.md under "C:\Users\Example User\Private Ω\FAKE_PATH_71.txt"`); err != nil {
		t.Fatal(err)
	}
	next, err := db.IssueCoordinatorGrant("lab", a.MissionID, "coordinator", g.Version, 2)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Store: db, Project: "lab", Coordinator: &next}
	before := directorFixtureRows(t, db)
	view, err := callCoordinatorTaskFixture(t, s, "coordinator_project_history", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	changes := view["amendments"].([]any)
	if len(changes) != 2 || view["rationale"] != "UNAVAILABLE" || view["mission_version"] != float64(3) {
		t.Fatal("X09: scope, current version or missing rationale changed")
	}
	current, older := changes[0].(map[string]any), changes[1].(map[string]any)
	if current["request_id"] != "r2" || current["status"] != "CURRENT_OBJECTIVE" || older["request_id"] != "r1" || older["status"] != "SUPERSEDED" {
		t.Fatal("X09: revision ordering or status changed")
	}
	raw := store.Marshal(view)
	if strings.Contains(raw, "FAKE_FOREIGN_42") || strings.Contains(raw, "FAKE_PATH_71") || strings.Contains(raw, "Private Ω") || !strings.Contains(raw, "src/guide.md") {
		t.Fatal("X09: scope or private display marker leaked")
	}
	for _, server := range []*Server{{Store: db, Project: "lab"}, {Store: db, Project: "lab", Coordinator: &gb}, {Store: db, Project: "lab", Coordinator: &g}} {
		if v, err := callCoordinatorTaskFixture(t, server, "coordinator_project_history", map[string]any{}); err == nil || v != nil {
			t.Fatal("X09: unavailable authority read history")
		}
	}
	if _, err := callCoordinatorTaskFixture(t, s, "coordinator_project_history", map[string]any{"mission_id": b.MissionID}); err == nil {
		t.Fatal("X09: arbitrary lookup accepted")
	}
	if before != directorFixtureRows(t, db) {
		t.Fatal("X09: history read mutated rows")
	}
	t.Log("r1 superseded; r2 current; exact recorded objective and version; rationale unavailable, no simulated reason supplied.")
}
