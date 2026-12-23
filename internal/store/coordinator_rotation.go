package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"

	"agent-harness/internal/core"
)

type RotationMission struct {
	MissionID         string `json:"mission_id"`
	IntegrationTarget string `json:"integration_target,omitempty"`
}

type missionRotation struct {
	Template           CoordinatorGrant  `json:"template"`
	Epoch              int               `json:"epoch"`
	MembershipRevision int               `json:"membership_revision"`
	Targets            []RotationMission `json:"targets"`
	TotalLimit         int               `json:"total_limit"`
}

type MissionRotationView struct {
	Targets            []RotationMission           `json:"targets"`
	MembershipRevision int                         `json:"membership_revision"`
	TotalBudget        NativeWorkerProvisionBudget `json:"total_budget"`
}

type MissionRotationReceipt struct {
	RequestID          string `json:"request_id"`
	MissionID          string `json:"mission_id"`
	GrantVersion       int    `json:"grant_version"`
	MembershipRevision int    `json:"membership_revision"`
}

func rotationKey(grant CoordinatorGrant) string {
	return "coordinator_mission_rotation/" + Marshal([]any{grant.ProjectID, grant.Version})
}

func (p missionRotation) target(mission string, version int) (CoordinatorGrant, bool) {
	for _, t := range p.Targets {
		if t.MissionID == mission {
			next := p.Template
			next.MissionID, next.Version, next.IntegrationTarget = mission, version, t.IntegrationTarget
			return next, true
		}
	}
	return CoordinatorGrant{}, false
}

func (p missionRotation) peers(mission string) []string {
	peers := []string{}
	for _, t := range p.Targets {
		if t.MissionID != mission {
			peers = append(peers, t.MissionID)
		}
	}
	return peers
}

func (p missionRotation) valid(grant CoordinatorGrant) bool {
	g := p.Template
	if !g.Active || !g.FreshWriterDelegated() || !g.WorkspaceWriters || !g.AllowWorkspaceCapture || g.MaxProvisionAttempts < 1 || g.SnapshotReviewerProfile == "" || g.WorkspacePrepareRoot == "" || g.InitializeMission || g.AllowObjectiveAmendment || g.AllowWriterInterrupt || g.AllowReviewerInterrupt || g.AllowManagedGoalPause || g.AllowOpenEndedGit || g.AllowScratchWorkspace || g.AllowArtifactWorkspace || g.IntegrationRecipePath != "" || g.IntegrationRecipeSHA256 != "" || g.Version < 1 || g.Version > grant.Version || p.Epoch < 1 || p.MembershipRevision < 1 || len(p.Targets) < 2 || len(p.Targets) > maxProjectReadPeers+1 || p.TotalLimit < 1 || p.TotalLimit > MaxNativeWorkerProvisionAttempts || p.TotalLimit > len(p.Targets)*g.MaxProvisionAttempts {
		return false
	}
	refs := map[string]bool{}
	for i, t := range p.Targets {
		if validateCoordinatorIdentifier("mission", t.MissionID) != nil || i > 0 && p.Targets[i-1].MissionID >= t.MissionID || (g.IntegrationTarget == "") != (t.IntegrationTarget == "") {
			return false
		}
		if t.IntegrationTarget != "" && (!IsIntegrationPreparationRef(t.IntegrationTarget) || refs[strings.ToLower(t.IntegrationTarget)]) {
			return false
		}
		refs[strings.ToLower(t.IntegrationTarget)] = true
	}
	initial, ok := p.target(g.MissionID, g.Version)
	current, found := p.target(grant.MissionID, grant.Version)
	return ok && initial == g && found && current == grant
}

func readMissionRotation(tx *sql.Tx, grant CoordinatorGrant) (*missionRotation, error) {
	var raw sql.NullString
	err := tx.QueryRow(`SELECT CASE WHEN length(CAST(value AS BLOB))<=32768 THEN value END FROM runtime_state WHERE key=?`, rotationKey(grant)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p missionRotation
	if !raw.Valid || json.Unmarshal([]byte(raw.String), &p) != nil || Marshal(p) != raw.String || !p.valid(grant) {
		return nil, errors.New("invalid mission rotation policy")
	}
	return &p, nil
}

func checkMissionRotation(tx *sql.Tx, grant CoordinatorGrant, p missionRotation, revision int) error {
	if err := ensureDispatchEnabled(tx); err != nil {
		return err
	}
	epoch, err := readDispatchGeneration(tx)
	if err != nil || epoch != p.Epoch {
		return errors.New("mission rotation dispatch epoch changed")
	}
	pending, _, err := readRestoreCustody(tx)
	if err != nil || pending {
		return errors.New("mission rotation requires restored custody reconciliation")
	}
	member, err := readProjectReadMembership(tx, grant)
	if err != nil {
		return err
	}
	if member.Revision != revision || revision != p.MembershipRevision || member.Epoch != epoch || !slices.Equal(member.Peers, p.peers(grant.MissionID)) {
		return errors.New("mission rotation membership changed")
	}
	return nil
}

// AuthorizeMissionRotation is an operator-only operation. Ordinary replacement grants never inherit this delegation.
func (s *Store) AuthorizeMissionRotation(grant CoordinatorGrant, revision int, targets []RotationMission, total int) error {
	targets = append([]RotationMission{}, targets...)
	slices.SortFunc(targets, func(a, b RotationMission) int {
		if a.MissionID < b.MissionID {
			return -1
		}
		if a.MissionID > b.MissionID {
			return 1
		}
		return 0
	})
	return s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = requireCoordinatorGrantBinding(tx, grant); err != nil {
			return err
		}
		old, err := readMissionRotation(tx, grant)
		if err != nil {
			return err
		}
		if old != nil {
			return errors.New("mission rotation already authorized")
		}
		epoch, err := readDispatchGeneration(tx)
		if err != nil {
			return err
		}
		p := missionRotation{Template: grant, Epoch: epoch, MembershipRevision: revision, Targets: targets, TotalLimit: total}
		if !p.valid(grant) {
			return errors.New("invalid mission rotation scope")
		}
		if err := checkMissionRotation(tx, grant, p, revision); err != nil {
			return err
		}
		for _, t := range targets {
			g, _ := p.target(t.MissionID, grant.Version)
			m, err := readCoordinatorMission(tx, g)
			if err != nil {
				return err
			}
			if m.status != core.MissionActive {
				return errors.New("rotation requires active missions at authorization")
			}
		}
		if _, err = tx.Exec(`INSERT INTO runtime_state(key,value) VALUES(?,?)`, rotationKey(grant), Marshal(p)); err != nil {
			return err
		}
		if err = insertMissionEvent(tx, grant.MissionID, "COORDINATOR_MISSION_ROTATION_AUTHORIZED", map[string]any{"grant_version": grant.Version, "targets": targets, "total_limit": total, "membership_revision": revision}); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func (s *Store) RotateMission(grant CoordinatorGrant, target, request string, revision int) (MissionRotationReceipt, error) {
	var result MissionRotationReceipt
	if validateCoordinatorIdentifier("mission", target) != nil || validateCoordinatorIdentifier("request", request) != nil {
		return result, errors.New("invalid rotation request")
	}
	err := s.WithDispatchLock(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err = requireCoordinatorGrantBinding(tx, grant); err != nil {
			return err
		}
		p, err := readMissionRotation(tx, grant)
		if err != nil {
			return err
		}
		if p == nil {
			return errors.New("mission rotation not authorized")
		}
		if err = checkMissionRotation(tx, grant, *p, revision); err != nil {
			return err
		}
		key := "coordinator_mission_rotation_receipt/" + Marshal([]any{grant.ProjectID, p.Template.Version, request})
		var raw string
		err = tx.QueryRow(`SELECT value FROM runtime_state WHERE key=?`, key).Scan(&raw)
		if err == nil {
			if json.Unmarshal([]byte(raw), &result) != nil || Marshal(result) != raw || result.RequestID != request || result.MissionID != target || result.GrantVersion != grant.Version || result.MembershipRevision != revision {
				return errors.New("rotation request already used for a different or displaced grant")
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if grant.Version == math.MaxInt || target == grant.MissionID {
			return errors.New("rotation requires a different authorized mission")
		}
		next, ok := p.target(target, grant.Version+1)
		if !ok {
			return errors.New("mission outside rotation authorization")
		}
		m, err := readCoordinatorMission(tx, next)
		if err != nil {
			return err
		}
		if m.status != core.MissionActive && m.status != core.MissionBlocked {
			return errors.New("rotation target unavailable")
		}
		if err = writeCoordinatorGrant(tx, next, "COORDINATOR_GRANT_ISSUED", "operator-delegated mission rotation"); err != nil {
			return err
		}
		p.MembershipRevision = 1
		member := ProjectReadMembership{ProjectID: next.ProjectID, SessionID: next.SessionID, GrantVersion: next.Version, Revision: 1, Epoch: p.Epoch, Peers: p.peers(next.MissionID)}
		if err = writeProjectReadMembership(tx, next, member); err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO runtime_state(key,value) VALUES(?,?)`, rotationKey(next), Marshal(p)); err != nil {
			return err
		}
		result = MissionRotationReceipt{RequestID: request, MissionID: target, GrantVersion: next.Version, MembershipRevision: 1}
		if _, err = tx.Exec(`INSERT INTO runtime_state(key,value) VALUES(?,?)`, key, Marshal(result)); err != nil {
			return err
		}
		if err := insertMissionEvent(tx, next.MissionID, "COORDINATOR_MISSION_ROTATED", map[string]any{"request_id": request, "previous_grant_version": grant.Version, "previous_mission_id": grant.MissionID, "grant_version": next.Version, "membership_revision": 1}); err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return MissionRotationReceipt{}, err
	}
	return result, nil
}

const rotationAttemptCount = `SELECT count(*) FROM native_worker_provisions p LEFT JOIN workspace_writer_runtime_routes r ON r.reservation_id=p.id WHERE p.project_id=? AND COALESCE(r.provision_grant_version,p.grant_version) BETWEEN ? AND ?`

func rotationTotalBudget(tx *sql.Tx, grant CoordinatorGrant, p *missionRotation) (NativeWorkerProvisionBudget, error) {
	b := NativeWorkerProvisionBudget{Limit: p.TotalLimit}
	err := tx.QueryRow(rotationAttemptCount, grant.ProjectID, p.Template.Version, grant.Version).Scan(&b.Used)
	b.Remaining = max(0, b.Limit-b.Used)
	return b, err
}

func readNativeProvisionBudget(tx *sql.Tx, grant CoordinatorGrant) (NativeWorkerProvisionBudget, error) {
	b := NativeWorkerProvisionBudget{Limit: nativeWorkerProvisionLimit(grant)}
	p, err := readMissionRotation(tx, grant)
	if err != nil {
		return b, err
	}
	if p == nil {
		err = tx.QueryRow(countNativeWorkerAttempts, grant.ProjectID, grant.MissionID, grant.Version).Scan(&b.Used)
	} else {
		if err = tx.QueryRow(rotationAttemptCount+` AND p.mission_id=?`, grant.ProjectID, p.Template.Version, grant.Version, grant.MissionID).Scan(&b.Used); err != nil {
			return b, err
		}
		total, err := rotationTotalBudget(tx, grant, p)
		if err != nil {
			return b, err
		}
		b.Limit = min(b.Limit, b.Used+total.Remaining)
	}
	b.Remaining = max(0, b.Limit-b.Used)
	return b, err
}

func (s *Store) MissionRotationView(grant CoordinatorGrant) (*MissionRotationView, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err = requireCoordinatorGrantBinding(tx, grant); err != nil {
		return nil, err
	}
	p, err := readMissionRotation(tx, grant)
	if err != nil || p == nil {
		return nil, err
	}
	if err = checkMissionRotation(tx, grant, *p, p.MembershipRevision); err != nil {
		return nil, err
	}
	b, err := rotationTotalBudget(tx, grant, p)
	if err != nil {
		return nil, err
	}
	return &MissionRotationView{Targets: p.Targets, MembershipRevision: p.MembershipRevision, TotalBudget: b}, nil
}
