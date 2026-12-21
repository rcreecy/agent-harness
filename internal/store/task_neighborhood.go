package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"agent-harness/internal/core"
)

const (
	maxNeighborhoodNodes = 64
	maxNeighborhoodEdges = 128
	maxNeighborhoodBytes = 16 << 10
)

type TaskNeighborhoodInput struct {
	TaskID    string   `json:"task_id"`
	Direction string   `json:"direction"`
	Depth     int      `json:"depth"`
	Relations []string `json:"relations"`
	Limit     int      `json:"limit"`
}

type neighborhoodNode struct {
	ID               string           `json:"id"`
	Kind             string           `json:"kind"`
	State            string           `json:"state,omitempty"`
	Version          int              `json:"version,omitempty"`
	Generation       int              `json:"generation,omitempty"`
	Role             string           `json:"role,omitempty"`
	Assurance        string           `json:"assurance,omitempty"`
	Source           string           `json:"source,omitempty"`
	Outcome          string           `json:"outcome,omitempty"`
	AcceptanceStatus string           `json:"acceptance_status,omitempty"`
	Blocker          *blockerSnapshot `json:"blocker,omitempty"`
	PriorGeneration  bool             `json:"prior_generation,omitempty"`
}

type neighborhoodEdge struct {
	From      string `json:"from"`
	Relation  string `json:"rel"`
	To        string `json:"to"`
	Source    string `json:"source"`
	SourceID  string `json:"source_id,omitempty"`
	Basis     string `json:"basis"`
	Revision  string `json:"revision,omitempty"`
	Assurance string `json:"decision_assurance,omitempty"`
}

type TaskNeighborhood struct {
	Schema         int                `json:"schema"`
	MissionID      string             `json:"mission_id"`
	Anchor         string             `json:"anchor"`
	TaskVersion    int                `json:"task_version"`
	Coverage       string             `json:"coverage"`
	NativeActivity string             `json:"native_activity"`
	Enrichment     string             `json:"enrichment"`
	Nodes          []neighborhoodNode `json:"nodes"`
	Edges          []neighborhoodEdge `json:"edges"`
	Truncated      bool               `json:"truncated"`
	NarrowingHint  string             `json:"narrowing_hint,omitempty"`
}

func (in *TaskNeighborhoodInput) defaults() error {
	if in.Direction == "" {
		in.Direction = "both"
	}
	if in.Depth == 0 {
		in.Depth = 1
	}
	if in.Limit == 0 {
		in.Limit = 24
	}
	if len(in.Relations) == 0 {
		in.Relations = []string{"DEPENDS_ON", "PINS", "EXECUTES", "SUPPORTS", "ACCEPTED_WITH"}
	}
	if validateCoordinatorIdentifier("task", in.TaskID) != nil || in.Depth < 1 || in.Depth > 2 ||
		in.Limit < 1 || in.Limit > maxNeighborhoodNodes || len(in.Relations) > 5 ||
		!slices.Contains([]string{"inputs", "consumers", "both"}, in.Direction) {
		return errors.New("invalid task neighborhood scope or bounds")
	}
	for i, relation := range in.Relations {
		if !slices.Contains([]string{"DEPENDS_ON", "PINS", "EXECUTES", "SUPPORTS", "ACCEPTED_WITH"}, relation) ||
			slices.Contains(in.Relations[:i], relation) {
			return errors.New("invalid or duplicate task neighborhood relation")
		}
	}
	return nil
}

const neighborhoodTaskColumns = `CASE WHEN t.state IN ('PENDING','READY','ASSIGNED','RUNNING','VERIFYING','ACCEPTED',
	'BLOCKED','WAITING','ESCALATED','CANCELLED','SUPERSEDED') THEN t.state ELSE 'UNKNOWN' END,
	CASE WHEN length(CAST(t.required_gate AS BLOB))<=256 THEN t.required_gate ELSE '' END,t.version,t.generation`

type neighborhoodTask struct {
	ID, State, Gate               string
	Version, Generation, Distance int
	Acceptance                    taskAcceptance
	Blocker                       *blockerSnapshot
}

func (t neighborhoodTask) node() neighborhoodNode {
	return neighborhoodNode{ID: "task:" + t.ID, Kind: "task", State: t.State, Version: t.Version,
		Generation: t.Generation, AcceptanceStatus: t.Acceptance.Status, Blocker: t.Blocker}
}

func (t *neighborhoodTask) readBlocker(ctx context.Context, tx *sql.Tx) error {
	if t.State != core.Blocked {
		return nil
	}
	var blocker blockerSnapshot
	err := tx.QueryRowContext(ctx, `SELECT substr(CAST(b.cause AS BLOB),1,?2),substr(CAST(b.unblock_condition AS BLOB),1,?3)
		FROM task_blockers b JOIN tasks t ON `+currentTaskBlocker+` WHERE b.task_id=?1`,
		t.ID, taskBlockerCauseBytes+1, taskBlockerConditionBytes+1).Scan(&blocker.Cause, &blocker.UnblockCondition)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	blocker.validateText()
	t.Blocker = &blocker
	return nil
}

func (t *neighborhoodTask) readAcceptance(tx *sql.Tx, requested bool) error {
	if !requested || t.State != core.Accepted {
		return nil
	}
	if t.Gate == "" {
		t.Acceptance.Status = "EVIDENCE_UNATTRIBUTED"
		return nil
	}
	var err error
	t.Acceptance, err = readTaskAcceptance(tx, t.ID, t.Generation, t.Gate)
	return err
}

type neighborhoodBuilder struct {
	view  TaskNeighborhood
	nodes map[string]bool
	edges map[neighborhoodEdge]bool
	limit int
}

func (b *neighborhoodBuilder) truncate() {
	b.view.Truncated = true
	b.view.NarrowingHint = "Choose one direction, one hop or fewer relations."
}

// add appends the new node and its edge together, or leaves both out.
func (b *neighborhoodBuilder) add(node neighborhoodNode, edge neighborhoodEdge) bool {
	if b.edges[edge] {
		return true
	}
	newNode := !b.nodes[node.ID]
	if (newNode && len(b.view.Nodes) == b.limit) || len(b.view.Edges) == maxNeighborhoodEdges {
		b.truncate()
		return false
	}
	if newNode {
		b.view.Nodes = append(b.view.Nodes, node)
	}
	b.view.Edges = append(b.view.Edges, edge)
	data, err := json.Marshal(b.view)
	// Allow for the truncation marker and hint even if appended later.
	if err != nil || len(data) > maxNeighborhoodBytes-128 {
		b.view.Edges = b.view.Edges[:len(b.view.Edges)-1]
		if newNode {
			b.view.Nodes = b.view.Nodes[:len(b.view.Nodes)-1]
		}
		b.truncate()
		return false
	}
	b.nodes[node.ID], b.edges[edge] = true, true
	return true
}

// CoordinatorTaskNeighborhood projects current relations from a single
// snapshot. A fresh grant check after closing it fences replacement mid-read.
func (s *Store) CoordinatorTaskNeighborhood(grant CoordinatorGrant, in TaskNeighborhoodInput) (TaskNeighborhood, error) {
	if err := in.defaults(); err != nil {
		return TaskNeighborhood{}, err
	}
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return TaskNeighborhood{}, errors.New("task neighborhood requires a mission management grant")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return TaskNeighborhood{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return TaskNeighborhood{}, err
	}

	anchor := neighborhoodTask{ID: in.TaskID}
	err = tx.QueryRowContext(ctx, `SELECT `+neighborhoodTaskColumns+` FROM tasks t
		JOIN missions m ON m.id=t.mission_id WHERE t.id=? AND m.project_id=? AND m.id=?`, in.TaskID, grant.ProjectID, grant.MissionID).
		Scan(&anchor.State, &anchor.Gate, &anchor.Version, &anchor.Generation)
	if errors.Is(err, sql.ErrNoRows) {
		return TaskNeighborhood{}, errors.New("task is unavailable in the granted mission")
	}
	if err != nil {
		return TaskNeighborhood{}, err
	}

	includeAcceptance := slices.Contains(in.Relations, "ACCEPTED_WITH")
	if err := anchor.readAcceptance(tx, includeAcceptance); err != nil {
		return TaskNeighborhood{}, err
	}
	if err := anchor.readBlocker(ctx, tx); err != nil {
		return TaskNeighborhood{}, err
	}
	root := anchor.node()
	b := neighborhoodBuilder{view: TaskNeighborhood{Schema: 1, MissionID: grant.MissionID, Anchor: root.ID,
		TaskVersion: anchor.Version, Coverage: "current", NativeActivity: "not_observed", Enrichment: "disabled",
		Nodes: []neighborhoodNode{root}, Edges: []neighborhoodEdge{}},
		nodes: map[string]bool{root.ID: true}, edges: map[neighborhoodEdge]bool{}, limit: in.Limit}
	if encoded, err := json.Marshal(b.view); err != nil || len(encoded) > maxNeighborhoodBytes-128 {
		return TaskNeighborhood{}, errors.New("task neighborhood anchor exceeds the response budget")
	}
	tasks := []neighborhoodTask{anchor}
	if slices.Contains(in.Relations, "DEPENDS_ON") {
		for i := 0; i < len(tasks) && tasks[i].Distance < in.Depth; i++ {
			task := tasks[i]
			for _, reverse := range []bool{false, true} {
				if (reverse && in.Direction == "inputs") || (!reverse && in.Direction == "consumers") {
					continue
				}
				neighbors, err := readNeighborhoodDependencies(ctx, tx, grant.MissionID, task, reverse)
				if err != nil {
					return TaskNeighborhood{}, err
				}
				for _, peer := range neighbors {
					seen := b.nodes["task:"+peer.ID]
					if !seen {
						if err := peer.readAcceptance(tx, includeAcceptance); err != nil {
							return TaskNeighborhood{}, err
						}
						if err := peer.readBlocker(ctx, tx); err != nil {
							return TaskNeighborhood{}, err
						}
					}
					node := peer.node()
					from, to := task.node().ID, node.ID
					if reverse {
						from, to = to, from
					}
					if !b.add(node, neighborhoodEdge{From: from, Relation: "DEPENDS_ON", To: to, Source: "task_dependencies", Basis: "recorded"}) {
						break
					}
					if !seen {
						tasks = append(tasks, peer)
					}
				}
			}
		}
	}
	for _, task := range tasks {
		if err := b.readTaskRelations(ctx, tx, task, in.Relations); err != nil {
			return TaskNeighborhood{}, err
		}
	}
	if err := tx.Rollback(); err != nil {
		return TaskNeighborhood{}, err
	}
	if err := s.validateCoordinatorGrant(ctx, grant); err != nil {
		return TaskNeighborhood{}, err
	}
	return b.view, nil
}

func readNeighborhoodDependencies(ctx context.Context, tx *sql.Tx, mission string, task neighborhoodTask, reverse bool) ([]neighborhoodTask, error) {
	join, match := "d.prerequisite_id", "d.task_id"
	if reverse {
		join, match = match, join
	}
	// Both expressions are fixed column names. The anchor is already scoped.
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN length(CAST(t.id AS BLOB))<=256 THEN t.id ELSE '' END,`+neighborhoodTaskColumns+` FROM task_dependencies d
		JOIN tasks t ON t.id=`+join+` AND t.mission_id=? WHERE `+match+`=? ORDER BY `+join+` LIMIT ?`, mission, task.ID, maxNeighborhoodEdges+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var peers []neighborhoodTask
	for rows.Next() {
		peer := neighborhoodTask{Distance: task.Distance + 1}
		if err := rows.Scan(&peer.ID, &peer.State, &peer.Gate, &peer.Version, &peer.Generation); err != nil {
			return nil, err
		}
		if validateCoordinatorIdentifier("task", peer.ID) != nil {
			return nil, errors.New("invalid recorded task relationship")
		}
		peers = append(peers, peer)
	}
	return peers, rows.Err()
}

func (b *neighborhoodBuilder) readTaskRelations(ctx context.Context, tx *sql.Tx, task neighborhoodTask, relations []string) error {
	id := task.node().ID
	if slices.Contains(relations, "PINS") {
		pin, err := readTaskAgentDefinition(tx, task.ID)
		if err != nil {
			return err
		}
		if pin != nil {
			var source string
			if err := tx.QueryRowContext(ctx, `SELECT CASE WHEN EXISTS(SELECT 1 FROM team_stage_tasks WHERE task_id=?)
				THEN 'team_stage_tasks' ELSE 'task_profile_pins' END`, task.ID).Scan(&source); err != nil {
				return err
			}
			node := neighborhoodNode{ID: fmt.Sprintf("profile:%s@%d", pin.Name, pin.Version), Kind: "profile", Version: pin.Version, Role: pin.Role}
			b.add(node, neighborhoodEdge{From: id, Relation: "PINS", To: node.ID, Source: source, SourceID: task.ID, Basis: "recorded"})
		}
	}
	includeAssignments := slices.Contains(relations, "EXECUTES")
	includeEvidence := slices.Contains(relations, "SUPPORTS")
	var assignment string
	if includeAssignments || includeEvidence {
		var err error
		assignment, err = b.readAssignments(ctx, tx, task, includeAssignments)
		if err != nil {
			return err
		}
	}
	if acceptance := task.Acceptance; acceptance.Status == "RECORDED" {
		node := neighborhoodNode{ID: "evidence:" + acceptance.EvidenceID, Kind: "evidence", Generation: task.Generation,
			Assurance: acceptance.EvidenceAssurance, Source: acceptance.Source, Outcome: "PASS"}
		if node.Assurance == "" {
			node.Assurance = acceptance.Assurance
		}
		b.add(node, neighborhoodEdge{From: id, Relation: "ACCEPTED_WITH", To: node.ID, Source: "events", SourceID: acceptance.EventID,
			Basis: "recorded", Revision: acceptance.Revision, Assurance: acceptance.Assurance})
	}
	if assignment == "" || !includeEvidence {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN length(CAST(id AS BLOB))<=256 THEN id ELSE '' END,
		CASE WHEN assurance IN ('OBSERVED','CLAIM','FIXTURE') THEN assurance ELSE 'UNKNOWN' END,
		CASE WHEN outcome IN ('PASS','FAIL') THEN outcome ELSE 'UNKNOWN' END,
		CASE WHEN source IN ('LOCAL','WORKER','LEGACY') THEN source ELSE 'UNKNOWN' END FROM evidence
		WHERE task_id=? AND generation=? AND assignment_id=? ORDER BY id LIMIT ?`, task.ID, task.Generation, assignment, maxNeighborhoodEdges+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		node := neighborhoodNode{Kind: "evidence", Generation: task.Generation}
		var evidence string
		if err := rows.Scan(&evidence, &node.Assurance, &node.Outcome, &node.Source); err != nil {
			return err
		}
		if validateCoordinatorIdentifier("evidence", evidence) != nil {
			return errors.New("invalid recorded evidence")
		}
		node.ID = "evidence:" + evidence
		if !b.add(node, neighborhoodEdge{From: node.ID, Relation: "SUPPORTS", To: id, Source: "evidence", Basis: "recorded"}) {
			break
		}
	}
	return rows.Err()
}

// The task endpoint is scoped before reading any assignment. Older
// generations identify past attempts without lending their evidence to the
// current assignment.
func (b *neighborhoodBuilder) readAssignments(ctx context.Context, tx *sql.Tx, task neighborhoodTask, includeAssignments bool) (string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN length(CAST(id AS BLOB))<=256 THEN id ELSE '' END,generation,
		CASE WHEN state IN ('CLAIMED','ACTIVE','HANDOFF','RELEASED','QUARANTINED') THEN state ELSE 'UNKNOWN' END
		FROM assignments WHERE task_id=?1 AND (generation=?2 OR (?3 AND generation BETWEEN 1 AND ?2-1))
		ORDER BY generation DESC LIMIT ?4`, task.ID, task.Generation, includeAssignments, maxNeighborhoodEdges+1)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var assignment string
	for rows.Next() {
		var id string
		node := neighborhoodNode{Kind: "assignment"}
		if err := rows.Scan(&id, &node.Generation, &node.State); err != nil {
			return "", err
		}
		if validateCoordinatorIdentifier("assignment", id) != nil {
			return "", errors.New("invalid recorded assignment")
		}
		node.PriorGeneration = node.Generation < task.Generation
		if !node.PriorGeneration {
			assignment = id
		}
		if includeAssignments {
			node.ID = "assignment:" + id
			if !b.add(node, neighborhoodEdge{From: node.ID, Relation: "EXECUTES", To: "task:" + task.ID, Source: "assignments", Basis: "recorded"}) {
				break
			}
		}
	}
	return assignment, rows.Err()
}
