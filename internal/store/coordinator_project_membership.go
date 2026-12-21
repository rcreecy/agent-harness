package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"agent-harness/internal/core"
)

const maxProjectReadPeers = 7

// ProjectReadMembership is a separate read grant. It never substitutes for
// the coordinator's exact mission mutation grant.
type ProjectReadMembership struct {
	ProjectID    string   `json:"project_id"`
	SessionID    string   `json:"session_id"`
	GrantVersion int      `json:"grant_version"`
	Revision     int      `json:"revision"`
	Epoch        int      `json:"dispatch_epoch"`
	Peers        []string `json:"peer_missions"`
}

type ProjectReadMission struct {
	MissionID        string
	Availability     CoordinatorMissionAvailability
	Progress         MissionProgress
	Workstreams      WorkstreamListing
	Reviews          []PendingNativeReview
	ReviewsTruncated bool
}

type ProjectReadSnapshot struct {
	Membership ProjectReadMembership
	Missions   []ProjectReadMission
}

func projectReadMembershipKey(grant CoordinatorGrant) string {
	return "coordinator_project_read_membership/" + Marshal([]any{grant.ProjectID, grant.Version})
}

func validProjectReadPeers(grant CoordinatorGrant, peers []string) bool {
	if len(peers) > maxProjectReadPeers || !slices.IsSorted(peers) {
		return false
	}
	for i, peer := range peers {
		if validateCoordinatorIdentifier("mission", peer) != nil || peer == grant.MissionID || i > 0 && peers[i-1] == peer {
			return false
		}
	}
	return true
}

func readProjectReadMembership(tx *sql.Tx, grant CoordinatorGrant) (ProjectReadMembership, error) {
	var raw sql.NullString
	err := tx.QueryRow(`SELECT CASE WHEN length(CAST(value AS BLOB))<=8192 THEN value END
		FROM runtime_state WHERE key=?`, projectReadMembershipKey(grant)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectReadMembership{}, nil
	}
	if err != nil {
		return ProjectReadMembership{}, err
	}
	var membership ProjectReadMembership
	if !raw.Valid || json.Unmarshal([]byte(raw.String), &membership) != nil || Marshal(membership) != raw.String ||
		membership.ProjectID != grant.ProjectID || membership.SessionID != grant.SessionID ||
		membership.GrantVersion != grant.Version || membership.Revision < 1 || membership.Epoch < 1 ||
		membership.Peers == nil || !validProjectReadPeers(grant, membership.Peers) {
		return ProjectReadMembership{}, errors.New("stored project read membership unavailable")
	}
	return membership, nil
}

func readProjectMember(ctx context.Context, tx *sql.Tx, project, mission string) (CoordinatorMissionAvailability, error) {
	var view CoordinatorMissionAvailability
	var objective sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(objective AS BLOB))<=16384 THEN objective END,
		status,version,policy_version FROM missions WHERE project_id=? AND id=?`, project, mission).
		Scan(&objective, &view.State, &view.Version, &view.PolicyVersion)
	if err != nil || !objective.Valid || view.Version < 1 || view.PolicyVersion < 1 ||
		(view.State != core.MissionActive && view.State != core.MissionPaused && view.State != core.MissionBlocked && view.State != core.MissionCompleted) {
		return CoordinatorMissionAvailability{}, errors.New("project read member unavailable")
	}
	view.Objective = objective.String
	return view, nil
}

// SetCoordinatorProjectReadMembership is an operator-side store operation.
// Only the scoped disposable operator CLI and fixtures may issue membership. No MCP mutation exposes it.
// Empty peers revoke additional access. Replacement grants never inherit it.
func (s *Store) SetCoordinatorProjectReadMembership(grant CoordinatorGrant, expectedRevision int, peers []string) (ProjectReadMembership, error) {
	if len(peers) > maxProjectReadPeers || expectedRevision < 0 || expectedRevision == math.MaxInt {
		return ProjectReadMembership{}, errors.New("invalid project read membership")
	}
	peers = append([]string{}, peers...)
	slices.Sort(peers)
	if !validProjectReadPeers(grant, peers) || grant.InitializeMission || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return ProjectReadMembership{}, errors.New("invalid project read membership")
	}
	var result ProjectReadMembership
	err := s.WithDispatchLock(func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
			return err
		}
		current, err := readProjectReadMembership(tx, grant)
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return core.ErrStaleVersion
		}
		epoch, err := readDispatchGeneration(tx)
		if err != nil {
			return err
		}
		pending, _, err := readRestoreCustody(tx)
		if err != nil || pending {
			return errors.New("project read membership requires restore reconciliation")
		}
		for _, peer := range peers {
			if _, err := readProjectMember(ctx, tx, grant.ProjectID, peer); err != nil {
				return err
			}
		}
		next := ProjectReadMembership{ProjectID: grant.ProjectID, SessionID: grant.SessionID,
			GrantVersion: grant.Version, Revision: current.Revision + 1, Epoch: epoch, Peers: peers}
		if err := writeProjectReadMembership(tx, grant, next); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		result = next
		return nil
	})
	return result, err
}

func writeProjectReadMembership(tx *sql.Tx, grant CoordinatorGrant, membership ProjectReadMembership) error {
	if _, err := tx.Exec(`INSERT INTO runtime_state(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, projectReadMembershipKey(grant), Marshal(membership)); err != nil {
		return err
	}
	return insertMissionEvent(tx, grant.MissionID, "COORDINATOR_PROJECT_READ_MEMBERSHIP_CHANGED", map[string]any{
		"project_id": grant.ProjectID, "grant_version": grant.Version, "membership_revision": membership.Revision,
		"dispatch_epoch": membership.Epoch, "peer_missions": membership.Peers})
}

// CoordinatorProjectReadSnapshot reads explicitly authorized peers in one
// SQLite snapshot. It does not construct a synthetic mission mutation grant.
func (s *Store) CoordinatorProjectReadSnapshot(grant CoordinatorGrant) (ProjectReadSnapshot, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if grant.InitializeMission || grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() {
		return ProjectReadSnapshot{}, errors.New("project read membership unavailable")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ProjectReadSnapshot{}, err
	}
	defer tx.Rollback()
	if _, err := requireCoordinatorGrantBinding(tx, grant); err != nil {
		return ProjectReadSnapshot{}, err
	}
	membership, err := readProjectReadMembership(tx, grant)
	if err != nil {
		return ProjectReadSnapshot{}, err
	}
	view := ProjectReadSnapshot{Membership: membership}
	if membership.Revision > 0 {
		epoch, err := readDispatchGeneration(tx)
		pending, _, restoreErr := readRestoreCustody(tx)
		if err != nil || restoreErr != nil || epoch != membership.Epoch || pending {
			return ProjectReadSnapshot{}, errors.New("project read membership unavailable after dispatch fence change")
		}
		for _, id := range membership.Peers {
			availability, err := readProjectMember(ctx, tx, grant.ProjectID, id)
			if err != nil {
				return ProjectReadSnapshot{}, err
			}
			progress, err := readMissionProgress(ctx, tx, grant.ProjectID, id, availability.State, false, "")
			if err != nil {
				return ProjectReadSnapshot{}, err
			}
			workstreams, err := readMissionWorkstreams(ctx, tx, grant.ProjectID, id)
			if err != nil {
				return ProjectReadSnapshot{}, err
			}
			reviews, truncated, err := readPendingMissionReviews(ctx, tx, grant.ProjectID, id)
			if err != nil {
				return ProjectReadSnapshot{}, err
			}
			view.Missions = append(view.Missions, ProjectReadMission{MissionID: id, Availability: availability, Progress: progress, Workstreams: workstreams, Reviews: reviews, ReviewsTruncated: truncated})
		}
	}
	if err := tx.Rollback(); err != nil {
		return ProjectReadSnapshot{}, err
	}
	// A fresh snapshot verifies that the membership and coordinator remain
	// current after the authorizing snapshot closed.
	check, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ProjectReadSnapshot{}, err
	}
	defer check.Rollback()
	if _, err := requireCoordinatorGrantBinding(check, grant); err != nil {
		return ProjectReadSnapshot{}, err
	}
	current, err := readProjectReadMembership(check, grant)
	if err != nil || Marshal(current) != Marshal(membership) {
		return ProjectReadSnapshot{}, errors.New("project read membership changed during observation")
	}
	if membership.Revision > 0 {
		epoch, err := readDispatchGeneration(check)
		pending, _, restoreErr := readRestoreCustody(check)
		if err != nil || restoreErr != nil || epoch != membership.Epoch || pending {
			return ProjectReadSnapshot{}, errors.New("project read membership changed during observation")
		}
	}
	return view, nil
}
