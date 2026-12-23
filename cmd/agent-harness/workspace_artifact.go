package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"agent-harness/internal/activation"
	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

func prepareWorkspaceArtifact(db *store.Store, m activation.Manifest, git, id, task string, version int, base string) (store.WorkspaceArtifactCapture, error) {
	return captureWorkspaceArtifact(db, m, git, id, task, version, base, workspaceCaptureAuthority{
		effect: func(action func() error) error { return action() },
		reserve: func(w store.Workspace, target store.CommittedArtifactVerificationTarget, revision string, _ *store.OpenEndedGitMeasurement) (store.WorkspaceArtifactCapture, error) {
			return db.ReserveWorkspaceArtifactCapture(w, target, revision)
		},
		confirm: db.ConfirmWorkspaceArtifactCapture,
	})
}

type workspaceCaptureAuthority struct {
	effect  func(func() error) error
	reserve func(store.Workspace, store.CommittedArtifactVerificationTarget, string, *store.OpenEndedGitMeasurement) (store.WorkspaceArtifactCapture, error)
	confirm func(store.Workspace, store.WorkspaceArtifactCapture) error
	fresh   func() error
}

func prepareCoordinatorWorkspaceArtifact(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant,
	id, task string, version int) (store.WorkspaceArtifactCapture, error) {
	if !workspaceIDPattern.MatchString(id) || !workspaceIDPattern.MatchString(task) || version < 1 {
		return store.WorkspaceArtifactCapture{}, errors.New("workspace capture requires exact workspace and task UUIDs and a current handoff version")
	}
	if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	var result store.WorkspaceArtifactCapture
	err := db.WithWorkspaceArtifactLock(task, func() error {
		return db.WithWorkspaceLock(id, func() error {
			w, recorded, exists, err := db.CoordinatorWorkspaceCaptureReplay(grant, id, task, version)
			if err != nil {
				return err
			}
			if exists {
				observed, err := replayCoordinatorWorkspaceCapture(db, binding, grant, w, recorded)
				if err != nil {
					return err
				}
				if observed {
					result = recorded
					result.State = "PRESERVED"
					return nil
				}
			}
			source, err := db.CoordinatorWorkspaceCaptureSource(grant, id, task, version)
			if err != nil {
				return err
			}
			if source.Workspace.Strategy != "GIT_WORKTREE" {
				return errors.New("Git artifact capture requires a managed worktree")
			}
			if err := activation.ValidateManagedWriterRoute(binding.Manifest, source.Workspace, grant.WritableCodexProfile); err != nil {
				return err
			}
			observe := func() (*nativecontrol.TurnState, error) {
				inspection, err := nativecontrol.InspectQuiescentManagedWorker(context.Background(), grant.NativeSocket, source.Workspace.Directory,
					grant.WritableCodexProfile, source.Worker.NativeSessionID)
				if err != nil {
					return nil, fmt.Errorf("managed writer quiescence is unconfirmed: %w", err)
				}
				if inspection.State != nativecontrol.Observed || inspection.Turn == nil {
					return nil, fmt.Errorf("managed writer quiescence is unconfirmed: %s", inspection.Reason)
				}
				if err := verifyFreshCaptureTurn(source, inspection); err != nil {
					return nil, err
				}
				return inspection.Turn, nil
			}
			var baseline *nativecontrol.TurnState
			checkQuiet := func() error {
				observed, err := observe()
				if err != nil {
					return err
				}
				if baseline != nil && *baseline != *observed {
					return errors.New("managed writer turn history changed during artifact capture")
				}
				baseline = observed
				return nil
			}
			authority := workspaceCaptureAuthority{
				fresh: checkQuiet,
				effect: func(action func() error) error {
					return db.WithDispatchLock(func() error {
						if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
							return err
						}
						if current, err := db.CoordinatorWorkspaceCaptureSource(grant, id, task, version); err != nil || current != source {
							return errors.New("delegated workspace capture source or grant changed")
						}
						return action()
					})
				},
				reserve: func(_ store.Workspace, _ store.CommittedArtifactVerificationTarget, revision string, measurement *store.OpenEndedGitMeasurement) (store.WorkspaceArtifactCapture, error) {
					if measurement != nil {
						return db.ReserveOpenEndedWorkspaceCapture(grant, source, *measurement)
					}
					return db.ReserveCoordinatorWorkspaceArtifactCapture(grant, source, revision)
				},
				confirm: func(_ store.Workspace, capture store.WorkspaceArtifactCapture) error {
					if baseline == nil {
						return errors.New("new delegated capture requires a native terminal turn observation")
					}
					observation := &store.WorkspaceCaptureObservation{Worker: source.Worker, TurnID: baseline.ID}
					return db.ConfirmCoordinatorWorkspaceArtifactCapture(grant, source.Workspace, capture, observation)
				},
			}
			result, err = captureWorkspaceArtifact(db, binding.Manifest, grant.ArtifactGitExecutable, id, task, version, source.Workspace.BaseRevision, authority)
			return err
		})
	})
	return result, err
}

func replayCoordinatorWorkspaceCapture(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant,
	w store.Workspace, capture store.WorkspaceArtifactCapture) (bool, error) {
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: binding.Manifest.ProjectRoot}
	if !sameArtifactPath(w.Repository, g.root) || capture.Ref != "refs/agent-harness/candidates/"+w.ID {
		return false, errors.New("recorded capture does not match its approved repository and workspace ref")
	}
	ref, err := workspaceCandidateRef(g, capture.Ref)
	if err != nil || (ref == "" && capture.State == "PENDING") {
		return false, err
	}
	if ref != capture.Revision {
		return false, errors.New("recorded workspace capture reference is missing or changed")
	}
	if (capture.State != "PENDING" && capture.State != "PRESERVED") || !artifactGitOID.MatchString(capture.Revision) {
		return false, errors.New("recorded workspace capture state or revision is invalid")
	}
	if err := g.verifyCapturedWorkspaceCandidate(w.BaseRevision, capture); err != nil {
		return false, err
	}
	err = db.WithDispatchLock(func() error {
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		if ref, err := workspaceCandidateRef(g, capture.Ref); err != nil || ref != capture.Revision {
			return errors.New("recorded capture reference changed during replay")
		}
		settlementPending, err := db.FreshWriterSettlementPending(grant, capture)
		if err != nil {
			return err
		}
		var observation *store.WorkspaceCaptureObservation
		if settlementPending {
			source, err := db.CoordinatorWorkspaceCaptureSource(grant, w.ID, capture.TaskID, capture.TaskVersion)
			if err != nil {
				return err
			}
			if err := activation.ValidateManagedWriterRoute(binding.Manifest, w, grant.WritableCodexProfile); err != nil {
				return err
			}
			observed, err := nativecontrol.InspectQuiescentManagedWorker(context.Background(), grant.NativeSocket, w.Directory,
				grant.WritableCodexProfile, source.Worker.NativeSessionID)
			if err != nil {
				return err
			}
			if observed.State != nativecontrol.Observed || observed.Turn == nil {
				return fmt.Errorf("fresh workspace capture replay requires exact native quiescence: %s", observed.Reason)
			}
			if err := verifyFreshCaptureTurn(source, observed); err != nil {
				return err
			}
			observation = &store.WorkspaceCaptureObservation{Worker: source.Worker, TurnID: observed.Turn.ID}
		}
		if capture.State == "PENDING" || observation != nil {
			return holdVerifiedGitRefs(g, []string{capture.Ref}, capture.Revision, func(stillHeld func() error) error {
				if err := stillHeld(); err != nil {
					return err
				}
				return db.ConfirmCoordinatorWorkspaceArtifactCapture(grant, w, capture, observation)
			})
		}
		if current, recorded, found, err := db.CoordinatorWorkspaceCaptureReplay(grant, w.ID, capture.TaskID, capture.TaskVersion); err != nil || !found || current != w || recorded != capture {
			return errors.New("recorded workspace capture changed during replay")
		}
		return nil
	})
	return err == nil, err
}

func verifyFreshCaptureTurn(source store.WorkspaceCaptureSource, observed nativecontrol.Inspection) error {
	if source.FreshTurnID != "" && (observed.Goal != nil || observed.Turn == nil ||
		observed.Turn.ID != source.FreshTurnID || observed.Turn.Status == "inProgress") {
		return errors.New("fresh artifact capture requires the exact terminal turn without a Goal")
	}
	return nil
}

func captureWorkspaceArtifact(db *store.Store, m activation.Manifest, git, id, task string, version int, base string,
	authority workspaceCaptureAuthority) (store.WorkspaceArtifactCapture, error) {
	w, err := db.Workspace(m.ProjectID, id)
	if err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	if w.Strategy != "GIT_WORKTREE" || w.AdminID != w.ID || w.ID != filepath.Base(w.Directory) || base != w.BaseRevision ||
		!sameArtifactPath(w.Repository, m.ProjectRoot) || !nativecontrol.IsDirectLocalDirectory(m.ProjectRoot) {
		return store.WorkspaceArtifactCapture{}, errors.New("capture requires an identified worktree with the exact pinned base")
	}
	g := committedArtifactGit{executable: git, root: m.ProjectRoot}
	capture, reserved, err := db.WorkspaceArtifactCapture(w)
	if err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	ref := "refs/agent-harness/candidates/" + w.ID
	if reserved && (capture.Ref != ref || capture.TaskID != task || capture.TaskVersion != version) {
		return store.WorkspaceArtifactCapture{}, errors.New("workspace is already bound to a different artifact handoff")
	}
	target, targetErr := db.CommittedArtifactTarget(m.ProjectID, task)
	if targetErr != nil {
		if !reserved {
			return store.WorkspaceArtifactCapture{}, targetErr
		}
		accepted, err := db.AcceptedWorkspaceArtifact(w, capture)
		if err != nil || !accepted {
			return store.WorkspaceArtifactCapture{}, errors.New("artifact replay requires the same accepted handoff")
		}
		target.Path, target.ExpectedSHA256, target.OpenEndedScope = capture.Path, capture.SHA256, capture.ScopeJSON
	} else if target.Version != version || target.MissionID != w.MissionID {
		return store.WorkspaceArtifactCapture{}, errors.New("capture requires the current handoff in the workspace mission")
	}
	if target.OpenEndedScope != "" && authority.fresh == nil {
		return store.WorkspaceArtifactCapture{}, errors.New("open-ended Git capture is available only through the fresh delegated native route")
	}
	if reserved && !artifactGitOID.MatchString(capture.Revision) {
		return store.WorkspaceArtifactCapture{}, errors.New("workspace capture revision is invalid")
	}
	observed, err := workspaceCandidateRef(g, ref)
	if err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	if observed == "" {
		if authority.fresh != nil {
			if err := authority.fresh(); err != nil {
				return store.WorkspaceArtifactCapture{}, err
			}
		}
		if targetErr != nil {
			return store.WorkspaceArtifactCapture{}, errors.New("accepted handoff has no observed preserved artifact ref")
		}
		head, err := g.workspaceGit(66, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil || !artifactGitOID.MatchString(strings.TrimSpace(string(head))) {
			return store.WorkspaceArtifactCapture{}, errors.New("artifact capture requires a resolved primary HEAD")
		}
	}
	if reserved {
		if targetErr == nil && !capture.MatchesTarget(target) {
			return store.WorkspaceArtifactCapture{}, errors.New("workspace is already bound to a different artifact handoff")
		}
		if observed == "" && capture.State == "PRESERVED" {
			return store.WorkspaceArtifactCapture{}, errors.New("preserved artifact reference is missing")
		}
		if err := g.verifyCapturedWorkspaceCandidate(base, capture); err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		if capture.State == "PRESERVED" && observed == capture.Revision {
			return capture, authority.effect(func() error { return nil })
		}
	} else {
		if err := db.CheckNewWorkspaceArtifactCapture(w, target); err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		if observed != "" {
			return store.WorkspaceArtifactCapture{}, errors.New("candidate ref already exists without an artifact capture")
		}
		if !safeWorkspaceParent(m, filepath.Dir(w.Directory)) {
			return store.WorkspaceArtifactCapture{}, errors.New("capture requires a direct, separate workspace parent")
		}
		reg, found, err := g.workspaceRegistration(w.Directory)
		if err != nil || !found || !reg.Detached || reg.Lock != workspaceLock(w) {
			return store.WorkspaceArtifactCapture{}, errors.New("capture requires the exact locked detached worktree")
		}
		admin, err := verifiedWorkspaceAdmin(g, w)
		if err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		owner, err := directGitPointer(filepath.Join(g.root, ".git", "worktrees", admin, "agent-harness-owner"))
		if err != nil || owner != workspaceLock(w) {
			return store.WorkspaceArtifactCapture{}, errors.New("workspace ownership marker could not be confirmed")
		}
		err = authority.effect(func() error {
			current, found, err := g.workspaceRegistration(w.Directory)
			if err != nil || !found || !current.Detached || current.Head != reg.Head || current.Lock != workspaceLock(w) {
				return errors.New("workspace registration changed before capture")
			}
			revision := current.Head
			var measurement *store.OpenEndedGitMeasurement
			if target.OpenEndedScope != "" {
				scope, err := store.ParseOpenEndedGitScope(target.OpenEndedScope)
				if err != nil {
					return err
				}
				observed, err := g.buildOpenEndedGitCandidate(scope, w, m.StateRoot)
				if err != nil {
					return err
				}
				revision, measurement = observed.Revision, &observed
			} else if revision == base {
				artifact, err := g.buildArtifactCandidate(target, w.Directory, base, m.StateRoot)
				if err != nil {
					return err
				}
				revision = artifact.Revision
			} else if _, err := g.verifyArtifactCandidate(target, base, revision); err != nil {
				return err
			}
			capture, err = authority.reserve(w, target, revision, measurement)
			return err
		})
		if err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
	}
	if observed == "" {
		if authority.fresh != nil {
			if err := authority.fresh(); err != nil {
				return store.WorkspaceArtifactCapture{}, err
			}
		}
		if err := authority.effect(func() error {
			if current, err := db.CommittedArtifactTarget(m.ProjectID, task); err != nil || current != target {
				return errors.New("artifact handoff changed before publishing its reserved local ref")
			}
			if target.OpenEndedScope != "" {
				state, err := compareWorkspaceFiles(g, w, capture.Revision, true)
				if err != nil || state != "ELIGIBLE" {
					return errors.New("open-ended worktree changed before candidate publication")
				}
			}
			_, _ = g.workspaceGit(4096, "update-ref", "--no-deref", ref, capture.Revision, strings.Repeat("0", len(base)))
			return nil
		}); err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
		observed, err = workspaceCandidateRef(g, ref)
		if err != nil {
			return store.WorkspaceArtifactCapture{}, err
		}
	}
	if observed != capture.Revision {
		return store.WorkspaceArtifactCapture{}, errors.New("artifact capture reference could not be confirmed")
	}
	if err := authority.effect(func() error {
		return holdVerifiedGitRefs(g, []string{ref}, capture.Revision, func(stillHeld func() error) error {
			if err := stillHeld(); err != nil {
				return err
			}
			return authority.confirm(w, capture)
		})
	}); err != nil {
		return store.WorkspaceArtifactCapture{}, err
	}
	capture.State = "PRESERVED"
	return capture, nil
}
