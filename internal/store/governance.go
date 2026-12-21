package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/idag"
)

const governanceSchema = `
CREATE TABLE IF NOT EXISTS governance_scopes (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id),
  sequence INTEGER NOT NULL CHECK(sequence>=0), PRIMARY KEY(project_id,mission_id)
);
CREATE TABLE IF NOT EXISTS governance_revisions (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL, sequence INTEGER NOT NULL CHECK(sequence>0),
  rule_id TEXT NOT NULL, predecessor INTEGER NOT NULL CHECK(predecessor>=0), body TEXT NOT NULL,
  authority TEXT NOT NULL, request_id TEXT NOT NULL, recorded_at TEXT NOT NULL,
  FOREIGN KEY(project_id,mission_id) REFERENCES governance_scopes(project_id,mission_id),
  PRIMARY KEY(project_id,mission_id,sequence), UNIQUE(project_id,mission_id,request_id)
);
CREATE INDEX IF NOT EXISTS governance_rule_lineage ON governance_revisions(project_id,mission_id,rule_id,sequence);
CREATE TABLE IF NOT EXISTS governance_heads (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL, rule_id TEXT NOT NULL, sequence INTEGER NOT NULL,
  FOREIGN KEY(project_id,mission_id,sequence) REFERENCES governance_revisions(project_id,mission_id,sequence),
  PRIMARY KEY(project_id,mission_id,rule_id)
);
CREATE TABLE IF NOT EXISTS governance_proposals (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL, request_id TEXT NOT NULL,
  proposal_hash TEXT NOT NULL, preview_hash TEXT NOT NULL, comparison_hash TEXT NOT NULL, preview TEXT NOT NULL,
  notice TEXT, disposition TEXT NOT NULL DEFAULT 'PROPOSED'
    CHECK(disposition IN ('PROPOSED','DECLINED','COMMITTED_IN_SIMULATION')), created_at TEXT NOT NULL,
  FOREIGN KEY(project_id,mission_id) REFERENCES governance_scopes(project_id,mission_id),
  PRIMARY KEY(project_id,mission_id,request_id)
);
CREATE INDEX IF NOT EXISTS governance_comparison ON governance_proposals(project_id,mission_id,comparison_hash);
CREATE TABLE IF NOT EXISTS governance_receipts (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL, request_id TEXT NOT NULL,
  decision_hash TEXT NOT NULL, delegation_id TEXT NOT NULL, body TEXT NOT NULL,
  FOREIGN KEY(project_id,mission_id,request_id) REFERENCES governance_proposals(project_id,mission_id,request_id),
  PRIMARY KEY(project_id,mission_id,request_id)
);
CREATE INDEX IF NOT EXISTS governance_delegation_use ON governance_receipts(project_id,mission_id,delegation_id);
`

const (
	maxGovernanceRules   = 16
	maxGovernancePreview = 12288
)

var errGovernanceUnavailable = errors.New("governance records are unavailable or inconsistent")

// governanceLifecycle is intentionally unwired. Tests provide distinct
// authorities and frozen effect/notice adapters. No local CLI or MCP input
// instantiates a decision provider.
type governanceLifecycle struct {
	store          *Store
	evaluate       idag.Evaluate
	verifyDecision func(idag.Preview, idag.Decision) bool
	verifyNotice   func(idag.Preview, idag.Notice) bool
}

type governanceRevision struct {
	Sequence    int64     `json:"revision"`
	Predecessor int64     `json:"predecessor"`
	Rule        idag.Rule `json:"rule"`
	Authority   string    `json:"authority_class"`
	Request     string    `json:"request_id"`
	RecordedAt  string    `json:"recorded_at"`
}

type governanceReceipt struct {
	Request     string `json:"request_id"`
	Project     string `json:"project_id"`
	Mission     string `json:"mission_id"`
	Digest      string `json:"preview_sha256"`
	Disposition string `json:"disposition"`
	Sequence    int64  `json:"revision"`
	Predecessor int64  `json:"predecessor"`
	Actor       string `json:"actor"`
	Authority   string `json:"authority_class"`
	Evidence    string `json:"authority_evidence"`
	Review      string `json:"review_evidence"`
	Delegation  string `json:"delegation_id,omitempty"`
	Evaluator   string `json:"evaluator,omitempty"`
	RecordedAt  string `json:"recorded_at"`
}

func governanceBinding(tx *sql.Tx, grant CoordinatorGrant, mutate bool) error {
	if grant.WorkspaceCleanupOnly() || grant.WriterArchiveRecoveryOnly() || grant.InitializeMission {
		return errors.New("governance requires an initialized mission management grant")
	}
	mission, err := requireCoordinatorGrantBinding(tx, grant)
	if err != nil {
		return err
	}
	if !mutate {
		return nil
	}
	if !mission.isOpen(false) || mission.status == core.MissionPaused {
		return errors.New("governance changes require an unpaused open mission")
	}
	var paused bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runtime_state
		WHERE (key='restore_pending' AND value='1') OR (key='dispatch_mode' AND value='PAUSED'))`).Scan(&paused); err != nil {
		return err
	}
	if paused {
		return errors.New("governance changes are fenced by pause or restore")
	}
	return nil
}

func governanceEpoch(ctx context.Context, tx *sql.Tx) (string, error) {
	var epoch string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM runtime_state WHERE key='governance_epoch'),'initial')`).Scan(&epoch)
	if err == nil && epoch != "initial" && !validGovernanceDigest(epoch, 32) {
		return "", errGovernanceUnavailable
	}
	return epoch, err
}

func validGovernanceDigest(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func governanceScope(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant) (int64, bool, error) {
	var seq, highest, count int64
	var found, proposals bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM governance_scopes WHERE project_id=?1 AND mission_id=?2),
		COALESCE((SELECT sequence FROM governance_scopes WHERE project_id=?1 AND mission_id=?2),0),
		COALESCE((SELECT MAX(sequence) FROM governance_revisions WHERE project_id=?1 AND mission_id=?2),0),
		(SELECT count(*) FROM governance_revisions WHERE project_id=?1 AND mission_id=?2),
		EXISTS(SELECT 1 FROM governance_proposals WHERE project_id=?1 AND mission_id=?2)`,
		grant.ProjectID, grant.MissionID).Scan(&found, &seq, &highest, &count, &proposals)
	if err != nil {
		return 0, false, err
	}
	if seq != highest || seq != count || !found && proposals {
		return 0, false, errGovernanceUnavailable
	}
	return seq, found, nil
}

func governanceHeads(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant) ([]governanceRevision, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.sequence,r.predecessor,r.rule_id,
		CASE WHEN length(CAST(r.body AS BLOB))<=4096 THEN r.body ELSE '' END,r.authority,r.request_id,r.recorded_at,
		COALESCE(h.sequence,0)
		FROM governance_revisions r LEFT JOIN governance_heads h ON h.project_id=r.project_id AND h.mission_id=r.mission_id AND h.rule_id=r.rule_id
		WHERE r.project_id=?1 AND r.mission_id=?2 AND r.sequence=(SELECT MAX(n.sequence) FROM governance_revisions n
			WHERE n.project_id=r.project_id AND n.mission_id=r.mission_id AND n.rule_id=r.rule_id)
		ORDER BY r.rule_id LIMIT ?3`, grant.ProjectID, grant.MissionID, maxGovernanceRules+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []governanceRevision
	for rows.Next() {
		var record governanceRevision
		var body, ruleID string
		var head int64
		if err := rows.Scan(&record.Sequence, &record.Predecessor, &ruleID, &body, &record.Authority, &record.Request, &record.RecordedAt, &head); err != nil {
			return nil, err
		}
		if head != record.Sequence || !idag.ID(record.Request) || !validGovernanceAuthority(record.Authority) ||
			!decodeGovernance(body, &record.Rule) || idag.ValidateRule(record.Rule) != nil || record.Rule.ID != ruleID {
			return nil, errGovernanceUnavailable
		}
		if _, err := time.Parse(time.RFC3339Nano, record.RecordedAt); err != nil {
			return nil, errGovernanceUnavailable
		}
		out = append(out, record)
	}
	if len(out) > maxGovernanceRules {
		return nil, errGovernanceUnavailable
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for _, record := range out {
		item, err := readGovernanceProposal(ctx, tx, grant, record.Request)
		if err != nil {
			return nil, errGovernanceUnavailable
		}
		receipt, _, err := readGovernanceReceipt(ctx, tx, grant, record.Request, item)
		if err != nil || receipt.Sequence != record.Sequence || receipt.RecordedAt != record.RecordedAt {
			return nil, errGovernanceUnavailable
		}
	}
	return out, nil
}

func validGovernanceAuthority(authority string) bool {
	return authority == "SIMULATED_DIRECT" || authority == "SIMULATED_DELEGATED"
}

func decodeGovernance[T any](body string, value *T) bool {
	return json.Unmarshal([]byte(body), value) == nil && Marshal(*value) == body
}

// initialize deliberately has no operational enrollment route.
func (l governanceLifecycle) initialize(grant CoordinatorGrant) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if l.verifyDecision == nil {
		return errors.New("governance has no protected authority provider")
	}
	tx, err := l.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := governanceBinding(tx, grant, true); err != nil {
		return err
	}
	if _, found, err := governanceScope(ctx, tx, grant); err != nil || found {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO governance_scopes(project_id,mission_id,sequence) VALUES(?,?,0)`,
		grant.ProjectID, grant.MissionID); err != nil {
		return err
	}
	return tx.Commit()
}

func (l governanceLifecycle) compare(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, request string, proposal idag.Proposal) (idag.Preview, error) {
	head, found, err := governanceScope(ctx, tx, grant)
	if err != nil {
		return idag.Preview{}, err
	}
	if !found {
		return idag.Preview{}, errGovernanceUnavailable
	}
	if head != proposal.Head || head == math.MaxInt64 {
		return idag.Preview{}, core.ErrStaleVersion
	}
	records, err := governanceHeads(ctx, tx, grant)
	if err != nil {
		return idag.Preview{}, err
	}
	var before *idag.Rule
	var prior int64
	rules := make([]idag.Rule, 0, len(records))
	revisions := make(map[string]int64, len(records))
	for _, record := range records {
		rules = append(rules, record.Rule)
		revisions[record.Rule.ID] = record.Sequence
		if record.Rule.ID == proposal.Rule.ID {
			before, prior = &record.Rule, record.Sequence
		}
	}
	if prior != proposal.Predecessor {
		return idag.Preview{}, core.ErrStaleVersion
	}
	if before == nil && len(records) >= maxGovernanceRules {
		return idag.Preview{}, errors.New("governance scope reached its rule bound")
	}
	epoch, err := governanceEpoch(ctx, tx)
	if err != nil {
		return idag.Preview{}, err
	}
	preview, err := idag.Compare(idag.Preview{RequestID: request, Project: grant.ProjectID, Mission: grant.MissionID, Epoch: epoch,
		GrantVersion: grant.Version, Proposal: proposal, Before: before}, rules, l.evaluate)
	if err != nil {
		return idag.Preview{}, err
	}
	for i := range preview.SupportingRevisions {
		support := &preview.SupportingRevisions[i]
		support.Revision = revisions[support.RuleID]
	}
	return preview, nil
}

func (l governanceLifecycle) propose(grant CoordinatorGrant, request string, proposal idag.Proposal, now time.Time) (idag.Preview, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !idag.ID(request) {
		return idag.Preview{}, "", errors.New("invalid governance request identity")
	}
	tx, err := l.store.db.BeginTx(ctx, nil)
	if err != nil {
		return idag.Preview{}, "", err
	}
	defer tx.Rollback()
	if err := governanceBinding(tx, grant, true); err != nil {
		return idag.Preview{}, "", err
	}
	proposalHash, err := idag.Digest(proposal)
	if err != nil {
		return idag.Preview{}, "", err
	}
	old, err := readGovernanceProposal(ctx, tx, grant, request)
	if err == nil {
		if old.proposalHash != proposalHash {
			return idag.Preview{}, "", errors.New("governance request reused with different proposal")
		}
		return old.preview, old.digest, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return idag.Preview{}, "", err
	}
	if !now.Before(proposal.Expires) || proposal.Expires.Sub(now) > 24*time.Hour {
		return idag.Preview{}, "", errors.New("governance proposal expiry must be within one day")
	}
	preview, err := l.compare(ctx, tx, grant, request, proposal)
	if err != nil {
		return idag.Preview{}, "", err
	}
	buf, err := json.Marshal(preview)
	if err != nil || len(buf) > maxGovernancePreview {
		return idag.Preview{}, "", errors.New("governance preview exceeds its budget")
	}
	digest, err := idag.Digest(preview)
	if err != nil {
		return idag.Preview{}, "", err
	}
	if proposal.Intent.Kind != "STANDING_DIRECTIVE" && proposal.Intent.Kind != "CONSTITUTIONAL_NOMINATION" {
		return preview, digest, nil
	}
	comparison := preview
	comparison.GrantVersion = 0
	comparison.RequestID = ""
	comparison.Proposal.Expires = time.Time{}
	reviewHash, err := idag.Digest(comparison)
	if err != nil {
		return idag.Preview{}, "", err
	}
	var declined bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM governance_proposals
		WHERE project_id=? AND mission_id=? AND comparison_hash=? AND disposition='DECLINED')`,
		grant.ProjectID, grant.MissionID, reviewHash).Scan(&declined); err != nil {
		return idag.Preview{}, "", err
	}
	if declined {
		return idag.Preview{}, "", errors.New("the same governance comparison was declined")
	}
	if _, err := tx.Exec(`INSERT INTO governance_proposals(project_id,mission_id,request_id,proposal_hash,preview_hash,comparison_hash,preview,created_at)
		VALUES(?,?,?,?,?,?,?,?)`, grant.ProjectID, grant.MissionID, request, proposalHash, digest, reviewHash, string(buf), now.UTC().Format(time.RFC3339Nano)); err != nil {
		return idag.Preview{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return idag.Preview{}, "", err
	}
	return preview, digest, nil
}

type recordedGovernanceProposal struct {
	proposalHash string
	digest       string
	disposition  string
	preview      idag.Preview
	notice       idag.Notice
}

func readGovernanceProposal(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, request string) (recordedGovernanceProposal, error) {
	var item recordedGovernanceProposal
	var preview string
	var notice sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT proposal_hash,preview_hash,disposition,
		CASE WHEN length(CAST(preview AS BLOB))<=?4 THEN preview ELSE '' END,
		CASE WHEN length(CAST(notice AS BLOB))<=1024 THEN notice WHEN notice IS NOT NULL THEN '' END
		FROM governance_proposals WHERE project_id=?1 AND mission_id=?2 AND request_id=?3`,
		grant.ProjectID, grant.MissionID, request, maxGovernancePreview).Scan(&item.proposalHash, &item.digest, &item.disposition, &preview, &notice)
	if err != nil {
		return item, err
	}
	if !decodeGovernance(preview, &item.preview) || item.preview.Project != grant.ProjectID || item.preview.Mission != grant.MissionID || item.preview.RequestID != request ||
		notice.Valid && !decodeGovernance(notice.String, &item.notice) {
		return item, errGovernanceUnavailable
	}
	got, err := idag.Digest(item.preview)
	proposal, hashErr := idag.Digest(item.preview.Proposal)
	if err != nil || hashErr != nil || got != item.digest || proposal != item.proposalHash ||
		notice.Valid && item.notice.PreviewDigest != item.digest {
		return item, errGovernanceUnavailable
	}
	return item, nil
}

func (l governanceLifecycle) checkPreview(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, item recordedGovernanceProposal) error {
	current, err := l.compare(ctx, tx, grant, item.preview.RequestID, item.preview.Proposal)
	if err != nil {
		return err
	}
	digest, err := idag.Digest(current)
	if err != nil {
		return err
	}
	if digest != item.digest {
		return errors.New("governance preview changed and requires renewed review")
	}
	return nil
}

func (l governanceLifecycle) notice(grant CoordinatorGrant, request string, notice idag.Notice, now time.Time) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if !idag.ID(request) || !idag.ID(notice.Evidence) || l.verifyNotice == nil {
		return errors.New("verified governance notice required")
	}
	tx, err := l.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := governanceBinding(tx, grant, true); err != nil {
		return err
	}
	item, err := readGovernanceProposal(ctx, tx, grant, request)
	if err != nil {
		return err
	}
	if notice.PreviewDigest != item.digest || !now.Before(notice.CancelUntil) ||
		!notice.CancelUntil.Before(item.preview.Proposal.Expires) || !l.verifyNotice(item.preview, notice) {
		return errors.New("notice is unverified, stale or outside the cancellation period")
	}
	if _, _, err := readGovernanceReceipt(ctx, tx, grant, request, item); !errors.Is(err, sql.ErrNoRows) {
		if err == nil {
			return errors.New("governance decision is already recorded")
		}
		return err
	}
	if item.notice.Status == "" {
		if err := l.checkPreview(ctx, tx, grant, item); err != nil {
			return err
		}
		if notice.Status != "VISIBLE" && notice.Status != "INTERRUPTED" {
			return errors.New("invalid initial governance notice disposition")
		}
	} else if (item.notice.Status != "VISIBLE" && item.notice.Status != "INTERRUPTED") ||
		notice.Status != "CANCELLED" || !notice.CancelUntil.Equal(item.notice.CancelUntil) {
		return errors.New("governance notice is already recorded")
	}
	if _, err := tx.Exec(`UPDATE governance_proposals SET notice=? WHERE project_id=? AND mission_id=? AND request_id=?`,
		Marshal(notice), grant.ProjectID, grant.MissionID, request); err != nil {
		return err
	}
	return tx.Commit()
}

func readGovernanceReceipt(ctx context.Context, tx *sql.Tx, grant CoordinatorGrant, request string, item recordedGovernanceProposal) (governanceReceipt, string, error) {
	var r governanceReceipt
	var body, digest, delegation string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(body AS BLOB))<=2048 THEN body ELSE '' END,decision_hash,delegation_id
		FROM governance_receipts WHERE project_id=? AND mission_id=? AND request_id=?`,
		grant.ProjectID, grant.MissionID, request).Scan(&body, &digest, &delegation)
	if errors.Is(err, sql.ErrNoRows) {
		if item.disposition != "PROPOSED" {
			return r, "", errGovernanceUnavailable
		}
		var committed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM governance_revisions
			WHERE project_id=? AND mission_id=? AND request_id=?)`, grant.ProjectID, grant.MissionID, request).Scan(&committed); err != nil {
			return r, "", err
		}
		if committed {
			return r, "", errGovernanceUnavailable
		}
	}
	if err != nil {
		return r, "", err
	}
	if !decodeGovernance(body, &r) || !validGovernanceDigest(digest, 64) || r.Mission != grant.MissionID || r.Project != grant.ProjectID ||
		r.Request != request || r.Digest != item.digest || r.Disposition != item.disposition ||
		r.Predecessor != item.preview.Proposal.Predecessor || r.Delegation != delegation ||
		!validGovernanceAuthority(r.Authority) || !idag.ID(r.Actor) || !idag.ID(r.Evidence) || !idag.ID(r.Review) {
		return governanceReceipt{}, "", errGovernanceUnavailable
	}
	switch r.Disposition {
	case "DECLINED":
		if r.Sequence != 0 || r.Authority != "SIMULATED_DIRECT" {
			return governanceReceipt{}, "", errGovernanceUnavailable
		}
	case idag.Simulated:
		var matched bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM governance_revisions WHERE project_id=? AND mission_id=?
			AND sequence=? AND predecessor=? AND request_id=? AND body=? AND authority=?)`, grant.ProjectID, grant.MissionID,
			r.Sequence, r.Predecessor, request, Marshal(item.preview.Proposal.Rule), r.Authority).Scan(&matched); err != nil {
			return governanceReceipt{}, "", err
		}
		if !matched || r.Sequence-1 != item.preview.Proposal.Head {
			return governanceReceipt{}, "", errGovernanceUnavailable
		}
	default:
		return governanceReceipt{}, "", errGovernanceUnavailable
	}
	return r, digest, nil
}

func (l governanceLifecycle) decide(grant CoordinatorGrant, request string, d idag.Decision, now time.Time) (governanceReceipt, int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var empty governanceReceipt
	if !idag.ID(request) {
		return empty, 0, errors.New("invalid governance request identity")
	}
	tx, err := l.store.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, 0, err
	}
	defer tx.Rollback()
	if err := governanceBinding(tx, grant, false); err != nil {
		return empty, 0, err
	}
	head, found, err := governanceScope(ctx, tx, grant)
	if err != nil {
		return empty, 0, err
	}
	if !found {
		return empty, 0, errGovernanceUnavailable
	}
	item, err := readGovernanceProposal(ctx, tx, grant, request)
	if err != nil {
		return empty, 0, err
	}
	hash, err := idag.Digest(d)
	if err != nil {
		return empty, 0, err
	}
	old, oldHash, err := readGovernanceReceipt(ctx, tx, grant, request, item)
	if err == nil {
		if oldHash != hash {
			return empty, 0, errors.New("governance decision replay changed the request")
		}
		return old, head, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return empty, 0, err
	}
	if err := governanceBinding(tx, grant, true); err != nil {
		return empty, 0, err
	}
	if l.verifyDecision == nil || !l.verifyDecision(item.preview, d) {
		return empty, 0, errors.New("protected governance authority is unavailable")
	}
	if err := l.checkPreview(ctx, tx, grant, item); err != nil {
		return empty, 0, err
	}
	var used int
	var delegation string
	if d.Delegation != nil {
		if l.verifyNotice == nil || !l.verifyNotice(item.preview, item.notice) {
			return empty, 0, errors.New("verified governance notice is unavailable")
		}
		delegation = d.Delegation.ID
		if err := tx.QueryRow(`SELECT count(*) FROM governance_receipts WHERE project_id=? AND mission_id=? AND delegation_id=?`,
			grant.ProjectID, grant.MissionID, delegation).Scan(&used); err != nil {
			return empty, 0, err
		}
	}
	if err := idag.Authorize(item.preview, item.digest, grant.SessionID, d, item.notice, used, now); err != nil {
		return empty, 0, err
	}
	if item.notice.Status == "CANCELLED" && d.Outcome == "APPROVE" {
		return empty, 0, errors.New("the governance notice was cancelled")
	}
	receipt := governanceReceipt{Request: request, Project: grant.ProjectID, Mission: grant.MissionID,
		Digest: item.digest, Disposition: "DECLINED", Predecessor: item.preview.Proposal.Predecessor, Actor: d.Actor,
		Authority: "SIMULATED_" + d.Mode, Evidence: d.Evidence, Review: d.ReviewEvidence, Delegation: delegation,
		RecordedAt: now.UTC().Format(time.RFC3339Nano)}
	if item.preview.Simulation != nil {
		receipt.Evaluator = item.preview.Simulation.Evaluator
	}
	if d.Outcome == "APPROVE" {
		receipt.Sequence, receipt.Disposition = head+1, idag.Simulated
		if err := writeGovernanceRevision(tx, receipt, item.preview.Proposal.Rule); err != nil {
			return empty, 0, err
		}
		head++
	}
	inserted, err := tx.Exec(`INSERT INTO governance_receipts(project_id,mission_id,request_id,decision_hash,delegation_id,body)
		VALUES(?,?,?,?,?,?)`, grant.ProjectID, grant.MissionID, request, hash, delegation, Marshal(receipt))
	if err != nil {
		return empty, 0, err
	}
	if n, err := inserted.RowsAffected(); err != nil || n != 1 {
		return empty, 0, errors.New("governance receipt was not stored")
	}
	finished, err := tx.ExecContext(ctx, `UPDATE governance_proposals SET disposition=? WHERE project_id=? AND mission_id=?
		AND request_id=? AND disposition='PROPOSED'`, receipt.Disposition, grant.ProjectID, grant.MissionID, request)
	if err != nil {
		return empty, 0, err
	}
	if n, err := finished.RowsAffected(); err != nil || n != 1 {
		return empty, 0, core.ErrStaleVersion
	}
	if err := insertMissionEvent(tx, grant.MissionID, "GOVERNANCE_DECISION_RECORDED", map[string]any{
		"project_id": grant.ProjectID, "request_id": request, "disposition": receipt.Disposition, "governance_revision": receipt.Sequence,
	}); err != nil {
		return empty, 0, err
	}
	var events int
	if err := tx.QueryRow(`SELECT changes()`).Scan(&events); err != nil || events != 1 {
		return empty, 0, errors.New("governance decision event was not stored")
	}
	if err := tx.Commit(); err != nil {
		return empty, 0, err
	}
	return receipt, head, nil
}

func writeGovernanceRevision(tx *sql.Tx, r governanceReceipt, rule idag.Rule) error {
	result, err := tx.Exec(`UPDATE governance_scopes SET sequence=? WHERE project_id=? AND mission_id=? AND sequence=?`,
		r.Sequence, r.Project, r.Mission, r.Sequence-1)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return core.ErrStaleVersion
	}
	if _, err := tx.Exec(`INSERT INTO governance_revisions(project_id,mission_id,sequence,rule_id,predecessor,body,authority,request_id,recorded_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, r.Project, r.Mission, r.Sequence, rule.ID, r.Predecessor, Marshal(rule), r.Authority, r.Request, r.RecordedAt); err != nil {
		return err
	}
	result, err = tx.Exec(`INSERT INTO governance_heads(project_id,mission_id,rule_id,sequence)
		VALUES(?,?,?,?) ON CONFLICT(project_id,mission_id,rule_id) DO UPDATE SET sequence=excluded.sequence WHERE governance_heads.sequence=?`,
		r.Project, r.Mission, rule.ID, r.Sequence, r.Predecessor)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return core.ErrStaleVersion
	}
	return nil
}
