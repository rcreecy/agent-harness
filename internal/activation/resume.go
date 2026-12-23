package activation

import (
	"errors"
	"os"
	"path/filepath"
	"slices"

	"agent-harness/internal/store"
)

func Resume(m Manifest, expectedGeneration int, confirm bool) (Manifest, error) {
	if !confirm {
		return m, errors.New("explicit confirmation is required to resume dispatch")
	}
	if m.DispatchMode != "PAUSED" || m.hasOutstandingMissionWake() {
		return m, errors.New("resume requires paused dispatch and a reconciled mission wake")
	}
	if !rollbackAuthorityValid(m.RollbackOwner) || !m.CanaryVerified || !validCanaryEvidence(m, m.CanaryEvidence) ||
		!m.TaskCanaryVerified || m.TaskCanaryWakeID != m.CanaryScheduleID || !slices.Contains(m.ApprovedSessions, m.CoordinatorSession) || !PreflightReport(m).Ready {
		return m, errors.New("resume requires the recorded activation evidence and rollback authority")
	}
	db, err := store.Open(filepath.Join(m.StateRoot, "agent-harness.db"))
	if err != nil {
		return m, err
	}
	defer db.Close()
	path := filepath.Join(m.StateRoot, "manifest.json")
	var updated Manifest
	err = db.ResumeDispatchWithManifest(m.ProjectID, m.CoordinatorSession, expectedGeneration, func() (func() error, error) {
		current, err := readManifest(path)
		if err != nil {
			return nil, err
		}
		if current.ProjectID != m.ProjectID || current.Revision != m.Revision || !samePath(current.StateRoot, m.StateRoot) {
			return nil, errors.New("activation manifest changed during resume")
		}
		before, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		updated = current
		updated.DispatchMode = "ACTIVE"
		updated.Revision++
		updated.UpdatedAt = now()
		return func() error { return os.WriteFile(path, before, 0600) }, writeManifest(path, updated)
	})
	if err != nil {
		return m, err
	}
	return updated, nil
}
