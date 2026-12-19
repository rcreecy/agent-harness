package store

import (
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"agent-harness/internal/core"
)

const (
	IndependentReviewGate     = "INDEPENDENT_REVIEW"
	OperatorAttestedAssurance = "OPERATOR_ATTESTED"
	reviewExplanationMaxBytes = 512
)

// ReviewAttestation is a provenance claim made through the operator's
// acceptance path. Enrollment of a different reviewer session does not
// authenticate independent human review or prove the artifact's revision.
type ReviewAttestation struct {
	Revision             string
	ArtifactID           string
	ReviewerSessionID    string
	Explanation          string
	ShareWithDependents  bool
	ShareDeliverable     bool
	UseSubmittedArtifact bool
	PassedGitChecks      []string
}

var reviewRevisionPattern = regexp.MustCompile("^(?:[0-9a-f]{40}|[0-9a-f]{64})$")
var reviewDigestPattern = regexp.MustCompile("^[0-9a-f]{64}$")

func (s *Store) ReviewHandoffSnapshot(projectID, taskID string, version int) (Workspace, bool, error) {
	var id string
	err := s.db.QueryRow(`SELECT r.workspace_id FROM workspace_native_reviewers r
		JOIN assignments a ON a.id=r.assignment_id JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
		JOIN missions m ON m.id=t.mission_id WHERE t.id=? AND t.version=? AND a.state='HANDOFF' AND m.project_id=?`,
		taskID, version, projectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, false, nil
	}
	if err != nil {
		return Workspace{}, false, err
	}
	w, err := s.Workspace(projectID, id)
	return w, err == nil, err
}

// recordReviewAttestation validates and records the operator claim inside the
// acceptance transaction and returns the raw lowercase artifact SHA-256. The
// caller must verify authorization and the current assignment's generation,
// handoff state, and acceptance gate before using this helper.
func recordReviewAttestation(tx *sql.Tx, projectID string, a core.Assignment, evidenceID string, attestation ReviewAttestation, now string) (string, error) {
	if !reviewRevisionPattern.MatchString(attestation.Revision) {
		return "", errors.New("review requires an exact lowercase 40- or 64-hex revision")
	}
	stage, _, err := readTaskTeamStage(tx, a.TaskID)
	if err != nil {
		return "", err
	}
	if stage != nil && ((stage.RequiredShare == "DELIVERABLE" && !attestation.ShareDeliverable) ||
		(stage.RequiredShare == "REVIEW_REPORT" && !attestation.ShareWithDependents)) {
		return "", errors.New("workflow approval must share its required output with dependents")
	}
	var snapshotRevision, snapshotID string
	err = tx.QueryRow(`SELECT w.base_revision,w.id FROM workspace_native_reviewers r JOIN workspaces w ON w.id=r.workspace_id
		WHERE r.assignment_id=?`, a.ID).Scan(&snapshotRevision, &snapshotID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil && (snapshotRevision != attestation.Revision || !attestation.UseSubmittedArtifact) {
		return "", errors.New("snapshot review requires its pinned revision and exact submitted report")
	}
	if !attestation.UseSubmittedArtifact {
		var scratch bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_writers ww JOIN workspaces w ON w.id=ww.workspace_id
			WHERE ww.assignment_id=? AND w.strategy IN ('SCRATCH_DIRECTORY','ARTIFACT_DIRECTORY'))`, a.ID).Scan(&scratch); err != nil {
			return "", err
		}
		if scratch {
			return "", errors.New("scratch review requires its exact submitted report")
		}
	}
	if a.Generation < 1 {
		return "", core.ErrStaleGeneration
	}
	for _, field := range []struct{ name, value string }{
		{"project", projectID}, {"task", a.TaskID}, {"assignment", a.ID}, {"worker session", a.SessionID},
		{"reviewer session", attestation.ReviewerSessionID}, {"artifact", attestation.ArtifactID}, {"evidence", evidenceID},
	} {
		if err := validateCoordinatorIdentifier(field.name, field.value); err != nil {
			return "", err
		}
	}
	if strings.EqualFold(strings.TrimSpace(attestation.ReviewerSessionID), strings.TrimSpace(a.SessionID)) {
		return "", errors.New("reviewer session must differ from the assigned worker")
	}
	explanation := attestation.Explanation
	if strings.TrimSpace(explanation) == "" || len(explanation) > reviewExplanationMaxBytes ||
		!utf8.ValidString(explanation) || strings.IndexFunc(explanation, unicode.IsControl) >= 0 {
		return "", errors.New("review requires a bounded operator explanation without control characters")
	}

	var missionID, digest sql.NullString
	var size int64
	var sharedDeliverable *DirectoryDeliverable
	if attestation.UseSubmittedArtifact {
		if attestation.ArtifactID != evidenceID {
			return "", errors.New("submitted review artifact must match the evidence ID")
		}
		artifact, err := readNativeReviewArtifact(tx, projectID, "", a.TaskID, evidenceID)
		if err != nil {
			return "", err
		}
		var directory string
		err = tx.QueryRow(`SELECT w.id FROM workspace_native_writers ww JOIN workspaces w ON w.id=ww.workspace_id
			WHERE ww.assignment_id=? AND w.strategy='ARTIFACT_DIRECTORY'`, a.ID).Scan(&directory)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if directory != "" {
			deliverable, err := readDirectoryDeliverable(tx, directory)
			if err != nil || deliverable.EvidenceID != evidenceID || !reportPinsDirectoryDeliverable(artifact.Text, deliverable.SHA256) {
				return "", errors.New("artifact directory acceptance requires its verified preserved file and matching report")
			}
			if attestation.ShareDeliverable {
				sharedDeliverable = &deliverable
			}
		}
		digest = sql.NullString{String: artifact.SHA256, Valid: true}
		size = int64(len(artifact.Text))
		if err = tx.QueryRow(`SELECT mission_id FROM tasks WHERE id=?`, a.TaskID).Scan(&missionID); err != nil {
			return "", err
		}
	} else {
		err = tx.QueryRow(`
		SELECT CASE WHEN length(CAST(m.id AS BLOB))<=256 THEN m.id END,
		  CASE WHEN length(CAST(ar.sha256 AS BLOB))=64 THEN ar.sha256 END,ar.size
		FROM artifact_manifest ar JOIN tasks t ON t.id=ar.task_id
		JOIN missions m ON m.id=t.mission_id AND m.project_id=ar.project_id
		WHERE ar.id=? AND ar.project_id=? AND ar.task_id=?`, attestation.ArtifactID, projectID, a.TaskID).Scan(&missionID, &digest, &size)
		if errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("review artifact is not registered for this project and task")
		}
		if err != nil {
			return "", err
		}
	}
	if attestation.ShareDeliverable && sharedDeliverable == nil {
		return "", errors.New("deliverable sharing requires the exact submitted artifact directory report")
	}
	if !missionID.Valid || validateCoordinatorIdentifier("mission", missionID.String) != nil ||
		!digest.Valid || !reviewDigestPattern.MatchString(digest.String) {
		return "", errors.New("review artifact has invalid registered scope or digest")
	}
	if attestation.ShareWithDependents && (size < 0 || size > maxSharedReviewBytes) {
		return "", errors.New("review sharing requires an artifact within the text transfer size limit")
	}
	var enrolled bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions
		WHERE id=? AND project_id=? AND status='ENROLLED' AND role=?)`,
		attestation.ReviewerSessionID, projectID, core.RoleReviewer).Scan(&enrolled)
	if err != nil {
		return "", err
	}
	if !enrolled {
		return "", errors.New("review requires an explicitly enrolled reviewer in this project")
	}

	fields := map[string]any{
		"project_id": projectID, "mission_id": missionID.String, "task_id": a.TaskID, "assignment_id": a.ID,
		"generation": a.Generation, "worker_session_id": a.SessionID, "reviewer_session_id": attestation.ReviewerSessionID,
		"evidence_id": evidenceID, "artifact_id": attestation.ArtifactID, "artifact_sha256": digest.String,
		"revision": attestation.Revision, "explanation": explanation, "gate": IndependentReviewGate, "assurance": OperatorAttestedAssurance,
		"share_with_dependents": attestation.ShareWithDependents,
		"submitted_artifact":    attestation.UseSubmittedArtifact,
	}
	if sharedDeliverable != nil {
		fields["shared_deliverable_workspace_id"] = sharedDeliverable.WorkspaceID
		fields["shared_deliverable_sha256"] = sharedDeliverable.SHA256
	}
	var capture *DirectiveSnapshotCapture
	if snapshotID != "" {
		capture, err = readDirectiveSnapshotCapture(tx, snapshotID, a.TaskID)
		if err != nil {
			return "", err
		}
	}
	if capture != nil && capture.OpenEndedScope != "" {
		scope, err := ParseOpenEndedGitScope(capture.OpenEndedScope)
		if err != nil {
			return "", err
		}
		expected := make([]string, 0, len(scope.Checks))
		for _, check := range scope.Checks {
			expected = append(expected, check.ID)
			for _, peer := range check.PeerTasks {
				if _, err := readReviewPeerBinding(tx, capture.SourceTaskID, peer, true); err != nil {
					return "", err
				}
			}
		}
		slices.Sort(expected)
		provided := slices.Clone(attestation.PassedGitChecks)
		slices.Sort(provided)
		if !slices.Equal(provided, expected) {
			return "", errors.New("protected review must attest every approved behavioral check for the open-ended capture")
		}
		var fresh bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_reviewers r
			JOIN fresh_writer_contexts f ON f.reservation_id=r.reservation_id AND f.generation=?
			WHERE r.assignment_id=? AND f.started_turn_id IS NOT NULL AND f.started_turn_id=f.settled_turn_id)`, a.Generation, a.ID).Scan(&fresh); err != nil {
			return "", err
		}
		if !fresh {
			return "", errors.New("open-ended review requires settlement of the exact fresh reviewer turn")
		}
		fields["open_ended_capture_sha256"] = capture.SHA256
		fields["passed_git_checks"] = provided
	} else if len(attestation.PassedGitChecks) != 0 {
		return "", errors.New("behavioral check attestation requires a bound open-ended Git review")
	}
	payload := Marshal(fields)
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at)
		VALUES(?,'REVIEW_ATTESTED',?,?,?,?,?)`, core.NewID(), a.TaskID, a.ID, a.Generation, payload, now); err != nil {
		return "", err
	}
	return digest.String, nil
}
