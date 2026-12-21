package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

var integrationTargetRef = regexp.MustCompile(`^refs/heads/[A-Za-z0-9][A-Za-z0-9._/-]{0,119}$`)

func runIntegration(operation string, args []string, output io.Writer) error {
	f := flag.NewFlagSet("integration "+operation, flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	git := f.String("git", "", "approved absolute local Git executable")
	request := f.String("request-id", "", "stable integration preparation request")
	mission := f.String("mission", "", "mission owning the integrated workspaces")
	left := f.String("left", "", "first preserved workspace UUID")
	right := f.String("right", "", "optional second preserved workspace UUID")
	target := f.String("target", "", "exact local branch ref")
	base := f.String("base", "", "expected full target commit")
	id := f.String("id", "", "integration candidate UUID")
	revision := f.String("revision", "", "exact combined revision tested")
	successorID := f.String("successor-id", "", "exact accepted successor candidate for protected recovery")
	successorRevision := f.String("successor-revision", "", "exact accepted successor revision")
	expectedGrant := f.Int("expected-grant", 0, "current grant version for protected recovery")
	evidence := f.String("evidence", "", "independent verification evidence reference")
	pass := f.Bool("pass", false, "record a passing combined check")
	fail := f.Bool("fail", false, "record a failing combined check")
	confirm := f.Bool("confirm", false, "authorize candidate creation or attest independent verification")
	verifyCodex := f.String("codex", "", "approved direct Codex executable for isolated MXC verification")
	recipeExe := f.String("recipe-exe", "", "approved absolute local verification executable")
	recipeSHA := f.String("recipe-exe-sha256", "", "expected exact SHA-256 of the approved executable")
	var recipeArgs, passedGitChecks repeatedStrings
	f.Var(&passedGitChecks, "passed-git-check", "attest an independently verified open-ended behavioral check on the exact combined revision, repeatable")
	f.Var(&recipeArgs, "recipe-arg", "one literal operator-approved argument, repeat in order")
	checkTimeout := f.Duration("timeout", 15*time.Second, "bounded native verification time limit")
	checkFailure := f.Int("failure-exit-code", 1, "recipe exit code meaning a completed failing check")
	snapshotParent := f.String("snapshot-root", "", "approved direct disposable verification parent outside the project")
	custody := f.Bool("confirm-exclusive-git-custody", false, "confirm exclusive control of the repository and its linked worktrees during promotion")
	checkCustody := f.Bool("confirm-snapshot-custody", false, "confirm exclusive Harness custody of this disposable verification parent during the check")
	checkQuiesced := f.Bool("confirm-check-quiescence", false, "attest that the exact previous verification runtime has fully stopped")
	if err := f.Parse(args); err != nil {
		return err
	}
	if len(passedGitChecks) > 8 || (len(passedGitChecks) > 0 && operation != "promote") {
		return errors.New("named Git checks apply only to protected open-ended promotion")
	}
	if operation != "recover-acceptance" && (*successorID != "" || *successorRevision != "" || *expectedGrant != 0) {
		return errors.New("successor and grant arguments apply only to protected acceptance recovery")
	}
	if f.NArg() != 0 || *root == "" {
		return errors.New("integration operation requires the installed project root")
	}
	binding, err := activation.BindCoordinator(*root)
	if err != nil {
		return err
	}
	open := store.Open
	if operation == "status" {
		open = store.OpenReadOnly
	}
	db, err := open(binding.Database)
	if err != nil {
		return err
	}
	defer db.Close()
	g := committedArtifactGit{executable: *git, root: binding.Manifest.ProjectRoot}
	project := binding.Manifest.ProjectID
	var record store.IntegrationCandidate
	switch operation {
	case "recover-acceptance":
		if !*confirm || !*custody || !workspaceIDPattern.MatchString(*id) || !workspaceIDPattern.MatchString(*successorID) ||
			!artifactGitOID.MatchString(*revision) || !artifactGitOID.MatchString(*successorRevision) || *expectedGrant < 1 {
			return errors.New("protected recovery requires exclusive custody, both exact candidate IDs and revisions, and the current grant")
		}
		grant, err := db.CoordinatorGrant(project)
		if err != nil || grant.Version != *expectedGrant || grant.ArtifactGitExecutable != *git {
			return errors.New("protected recovery requires the current exact Git delegation")
		}
		result, err := recoverPromotedAcceptance(db, binding, grant, *id, *revision, *successorID, *successorRevision)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(output, store.Marshal(result))
		return err
	case "prepare":
		if !*confirm || *mission == "" || *request == "" || len(*request) > 256 || !workspaceIDPattern.MatchString(*left) ||
			strings.IndexFunc(*request, unicode.IsControl) >= 0 || (*right != "" && !workspaceIDPattern.MatchString(*right)) || *left == *right || !integrationTargetRef.MatchString(*target) || !artifactGitOID.MatchString(*base) {
			return errors.New("integration preparation requires confirmation, a request and mission, one or two exact workspaces and a local branch at a pinned commit")
		}
		record, err = prepareIntegration(db, g, store.IntegrationCandidate{ProjectID: project, MissionID: *mission, RequestID: *request,
			TargetRef: *target, TargetRevision: *base, LeftWorkspace: *left, RightWorkspace: *right})
	case "status", "verify", "check", "reconcile-check", "promote", "abandon-promotion":
		if !workspaceIDPattern.MatchString(*id) {
			return errors.New("integration requires its exact candidate UUID")
		}
		var found bool
		record, found, err = db.IntegrationCandidate(project, *id)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("integration candidate is outside the installed project")
		}
		if operation == "verify" {
			if !*confirm || *pass == *fail || strings.TrimSpace(*evidence) == "" || len(*evidence) > 256 || strings.IndexFunc(*evidence, unicode.IsControl) >= 0 ||
				!artifactGitOID.MatchString(*revision) || record.Revision != *revision {
				return errors.New("verification requires independent operator attestation, one outcome, evidence and the exact combined revision")
			}
			record, err = verifyIntegration(db, g, record, *pass, *evidence)
		}
		if operation == "check" {
			if !*confirm || !*checkCustody || *pass || *fail || *evidence != "" || !artifactGitOID.MatchString(*revision) || record.Revision != *revision ||
				!safeWorkspaceParent(binding.Manifest, *snapshotParent) {
				return errors.New("integration check requires operator confirmation, an approved disposable parent and the exact combined revision")
			}
			record, err = runIntegrationCheck(db, g, record, integrationRecipe{
				Codex: *verifyCodex, Executable: *recipeExe, ExecutableSHA256: *recipeSHA, Args: recipeArgs, Timeout: *checkTimeout, FailureExitCode: *checkFailure,
			}, *snapshotParent)
		}
		if operation == "reconcile-check" {
			if !*confirm || !*checkQuiesced || record.Revision == "" || record.Revision != *revision {
				return errors.New("verification reconciliation requires exact candidate revision and confirmed runtime quiescence")
			}
			err = reconcileIntegrationCheck(db, record)
		}
		if operation == "promote" {
			if !*confirm || !*custody || *target != record.TargetRef || *base != record.TargetRevision || *revision != record.Revision ||
				!store.IsIntegrationPreparationRef(*target) || !artifactGitOID.MatchString(*base) || !artifactGitOID.MatchString(*revision) {
				return errors.New("promotion requires operator confirmation of exclusive Git custody, the dedicated Harness local branch and exact recorded base and revision")
			}
			if len(passedGitChecks) == 0 {
				record, err = promoteIntegration(db, g, record)
			} else {
				record, err = promoteIntegrationWithChecks(db, g, record, binding, passedGitChecks)
			}
		}
		if operation == "abandon-promotion" {
			if !*confirm || !*custody || strings.TrimSpace(*evidence) == "" || len(*evidence) > 256 || strings.IndexFunc(*evidence, unicode.IsControl) >= 0 ||
				*target != record.TargetRef || *base != record.TargetRevision || *revision != record.Revision {
				return errors.New("abandonment requires exclusive Git custody, exact recorded revisions and operator reconciliation evidence")
			}
			record, err = abandonIntegrationPromotion(db, g, record, *evidence)
		}
	default:
		return errors.New("unknown integration operation")
	}
	if err != nil {
		return err
	}
	if operation == "status" || operation == "check" {
		freshness := "UNOBSERVED"
		if *git != "" {
			freshness = "UNKNOWN"
			actual, err := workspaceCandidateRef(g, record.TargetRef)
			if err == nil {
				switch actual {
				case record.TargetRevision:
					freshness = "PINNED_BASE_CURRENT"
				case record.Revision:
					if actual != "" {
						freshness = "AT_CANDIDATE"
					} else {
						freshness = "STALE"
					}
				default:
					freshness = "STALE"
				}
			}
		}
		check, found, err := db.IntegrationCheckEvidence(record)
		if err != nil {
			return err
		}
		var observed *store.IntegrationCheckEvidence
		if found {
			observed = &check
		}
		var obligation string
		if record.State == "READY" {
			obligation, err = db.IntegrationCheckObligation(record)
			if err != nil {
				return err
			}
		}
		_, err = fmt.Fprintln(output, store.Marshal(struct {
			store.IntegrationCandidate
			TargetFreshness string                          `json:"target_freshness"`
			ObservedCheck   *store.IntegrationCheckEvidence `json:"observed_check,omitempty"`
			PendingSnapshot string                          `json:"pending_check_snapshot,omitempty"`
		}{record, freshness, observed, obligation}))
		return err
	}
	_, err = fmt.Fprintln(output, store.Marshal(record))
	return err
}

func prepareIntegration(db *store.Store, g committedArtifactGit, requested store.IntegrationCandidate) (store.IntegrationCandidate, error) {
	return prepareIntegrationCandidate(db, g, requested, localIntegrationPreparation(db))
}

func localIntegrationPreparation(db *store.Store) integrationPreparation {
	return integrationPreparation{
		check: func() error { return nil }, effect: func(fn func() error) error { return fn() },
		reserve: db.ReserveIntegrationCandidate, confirm: func(c store.IntegrationCandidate) (store.IntegrationCandidate, error) {
			return db.TransitionIntegrationCandidate(c, "READY", "")
		},
	}
}

func prepareCoordinatorIntegration(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant,
	request, left, right, base string) (store.IntegrationCandidate, error) {
	if strings.TrimSpace(request) == "" || len(request) > 256 || !utf8.ValidString(request) || strings.IndexFunc(request, unicode.IsControl) >= 0 ||
		!workspaceIDPattern.MatchString(left) || (right != "" && !workspaceIDPattern.MatchString(right)) || left == right || !artifactGitOID.MatchString(base) {
		return store.IntegrationCandidate{}, errors.New("integration preparation requires a stable request, one or two distinct workspace UUIDs and the full pinned target revision")
	}
	requested := store.IntegrationCandidate{ProjectID: grant.ProjectID, MissionID: grant.MissionID, RequestID: request,
		TargetRef: grant.IntegrationTarget, TargetRevision: base, LeftWorkspace: left, RightWorkspace: right}
	check := func() error {
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		return db.ValidateIntegrationPreparation(grant, requested)
	}
	return prepareIntegrationCandidate(db, committedArtifactGit{executable: grant.ArtifactGitExecutable, root: binding.Manifest.ProjectRoot}, requested,
		integrationPreparation{
			check: check,
			effect: func(fn func() error) error {
				return db.WithDispatchLock(func() error {
					if err := check(); err != nil {
						return err
					}
					return fn()
				})
			},
			reserve: func(c store.IntegrationCandidate) (store.IntegrationCandidate, error) {
				return db.ReserveCoordinatorIntegrationCandidate(grant, c)
			},
			confirm: func(c store.IntegrationCandidate) (store.IntegrationCandidate, error) {
				return db.ConfirmCoordinatorIntegrationCandidate(grant, c)
			},
		})
}

func checkCoordinatorEffectBinding(binding activation.CoordinatorBinding, grant store.CoordinatorGrant) error {
	current, err := activation.BindCoordinator(binding.Manifest.ProjectRoot)
	if err != nil || current.Database != binding.Database || current.Manifest.ProjectID != grant.ProjectID {
		return errors.New("coordinator database binding changed")
	}
	if err := current.CheckWorkspace(grant.Version); err != nil {
		return err
	}
	if session, err := current.ApprovedSession(); err != nil || session != grant.SessionID {
		return errors.New("coordinator enrollment binding changed")
	}
	return nil
}

func observeCoordinatorIntegrationInputs(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant) (map[string]any, error) {
	if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
		return nil, err
	}
	target := store.IntegrationCandidate{ProjectID: grant.ProjectID, MissionID: grant.MissionID, TargetRef: grant.IntegrationTarget}
	if err := db.ValidateIntegrationPreparation(grant, target); err != nil {
		return nil, err
	}
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: binding.Manifest.ProjectRoot}
	base, err := workspaceCandidateRef(g, grant.IntegrationTarget)
	if err != nil || base == "" {
		return nil, errors.New("delegated integration target has no confirmed direct local revision")
	}
	inputs, more, err := db.CoordinatorIntegrationInputs(grant, g.root, base, false)
	if err != nil {
		return nil, err
	}
	other, otherMore, err := db.CoordinatorIntegrationInputs(grant, g.root, base, true)
	if err != nil {
		return nil, err
	}
	target.TargetRevision = base
	if err := confirmIntegrationTarget(g, target); err != nil {
		return nil, err
	}
	if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
		return nil, err
	}
	if err := db.ValidateIntegrationPreparation(grant, target); err != nil {
		return nil, err
	}
	return map[string]any{"target_ref": grant.IntegrationTarget, "target_revision": base, "inputs": inputs, "truncated": more,
		"other_base_inputs": other, "other_base_inputs_truncated": otherMore, "other_base_ancestry_status": "UNVERIFIED",
		"input_ref_status": "RECORDED_PRESERVATION", "target_revision_status": "OBSERVED"}, nil
}

type integrationPreparation struct {
	check   func() error
	effect  func(func() error) error
	reserve func(store.IntegrationCandidate) (store.IntegrationCandidate, error)
	confirm func(store.IntegrationCandidate) (store.IntegrationCandidate, error)
}

func prepareIntegrationCandidate(db *store.Store, g committedArtifactGit, requested store.IntegrationCandidate, authority integrationPreparation) (store.IntegrationCandidate, error) {
	var result store.IntegrationCandidate
	err := db.WithIntegrationRequestLock(requested.ProjectID, requested.RequestID, func() error {
		if err := authority.check(); err != nil {
			return err
		}
		existing, found, err := db.IntegrationRequest(requested.ProjectID, requested.RequestID)
		if err != nil {
			return err
		}
		if found {
			if existing.MissionID != requested.MissionID || existing.TargetRef != requested.TargetRef || existing.TargetRevision != requested.TargetRevision ||
				existing.LeftWorkspace != requested.LeftWorkspace || existing.RightWorkspace != requested.RightWorkspace {
				return errors.New("integration request is already bound to different inputs")
			}
			if existing.State == "CONFLICT" {
				result = existing
				return nil
			}
			result, err = preserveIntegration(g, existing, authority)
			return err
		}
		if err := confirmIntegrationTarget(g, requested); err != nil {
			return err
		}
		left, err := preservedIntegrationInput(db, g, requested, requested.LeftWorkspace)
		if err != nil {
			return err
		}
		requested.LeftRevision = left.Revision
		if requested.RightWorkspace == "" && left.BaseRevision == requested.TargetRevision {
			requested.Revision, requested.State = requested.LeftRevision, "PENDING"
			var reserved store.IntegrationCandidate
			if err := authority.effect(func() error {
				reserved, err = authority.reserve(requested)
				return err
			}); err != nil {
				return err
			}
			result, err = preserveIntegration(g, reserved, authority)
			return err
		}
		first, second := requested.LeftRevision, requested.TargetRevision
		if requested.RightWorkspace != "" {
			right, err := preservedIntegrationInput(db, g, requested, requested.RightWorkspace)
			if err != nil {
				return err
			}
			requested.RightRevision = right.Revision
			second = right.Revision
		} else {
			first, second = requested.TargetRevision, requested.LeftRevision
		}
		var tree []byte
		err = authority.effect(func() error {
			return withIntegrationGitConfig(g, func() error {
				if err := checkIntegrationGitConfig(g); err != nil {
					return err
				}
				var mergeErr error
				tree, mergeErr = g.workspaceGit(64<<10, "merge-tree", "--write-tree", "--no-messages", "--merge-base="+left.BaseRevision, first, second)
				return mergeErr
			})
		})
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return err
			}
			if err := confirmIntegrationTarget(g, requested); err != nil {
				return err
			}
			requested.State = "CONFLICT"
			return authority.effect(func() error {
				result, err = authority.reserve(requested)
				return err
			})
		}
		oid := strings.TrimSpace(string(tree))
		if !artifactGitOID.MatchString(oid) || len(oid) != len(requested.TargetRevision) {
			return errors.New("Git did not return an exact combined tree")
		}
		var commit []byte
		err = authority.effect(func() error {
			var commitErr error
			commit, commitErr = g.workspaceGit(66, "-c", "user.name=Agent Harness", "-c", "user.email=agent-harness@localhost", "-c", "commit.gpgSign=false",
				"commit-tree", oid, "-p", first, "-p", second, "-m", "Prepare Agent Harness combined integration candidate")
			return commitErr
		})
		if err != nil {
			return err
		}
		requested.Revision, requested.State = strings.TrimSpace(string(commit)), "PENDING"
		if !artifactGitOID.MatchString(requested.Revision) || len(requested.Revision) != len(requested.TargetRevision) {
			return errors.New("Git did not return an exact integration commit")
		}
		if err := confirmIntegrationTarget(g, requested); err != nil {
			return err
		}
		var reserved store.IntegrationCandidate
		err = authority.effect(func() error {
			reserved, err = authority.reserve(requested)
			return err
		})
		if err != nil {
			return err
		}
		result, err = preserveIntegration(g, reserved, authority)
		return err
	})
	return result, err
}

type preservedIntegrationWorkspace struct {
	store.WorkspaceCandidate
	BaseRevision string
}

func preservedIntegrationInput(db *store.Store, g committedArtifactGit, request store.IntegrationCandidate, id string) (preservedIntegrationWorkspace, error) {
	w, err := db.Workspace(request.ProjectID, id)
	if err != nil || w.MissionID != request.MissionID || !sameArtifactPath(w.Repository, g.root) || !artifactGitOID.MatchString(w.BaseRevision) ||
		(request.RightWorkspace != "" && w.BaseRevision != request.TargetRevision) {
		return preservedIntegrationWorkspace{}, errors.New("integration input requires the same repository, mission and pinned target base")
	}
	if w.BaseRevision != request.TargetRevision {
		if _, err := g.workspaceGit(0, "merge-base", "--is-ancestor", w.BaseRevision, request.TargetRevision); err != nil {
			return preservedIntegrationWorkspace{}, errors.New("integration target does not descend from the workspace base")
		}
	}
	c, found, err := db.WorkspaceCandidate(w)
	if err != nil || !found || c.State != "PRESERVED" || c.Ref != "refs/agent-harness/candidates/"+id || c.Revision == request.TargetRevision || c.Revision == w.BaseRevision {
		return preservedIntegrationWorkspace{}, errors.New("integration input requires an exact preserved workspace candidate")
	}
	ref, err := workspaceCandidateRef(g, c.Ref)
	if err != nil || ref != c.Revision || !artifactGitOID.MatchString(ref) {
		return preservedIntegrationWorkspace{}, errors.New("workspace candidate reference could not be confirmed")
	}
	if _, err := g.workspaceGit(0, "merge-base", "--is-ancestor", w.BaseRevision, c.Revision); err != nil {
		return preservedIntegrationWorkspace{}, errors.New("integration input does not descend from the workspace base")
	}
	if w.BaseRevision != request.TargetRevision {
		if _, err := g.workspaceGit(0, "merge-base", "--is-ancestor", c.Revision, request.TargetRevision); err == nil {
			return preservedIntegrationWorkspace{}, errors.New("preserved integration input is already in the target history")
		} else {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return preservedIntegrationWorkspace{}, err
			}
		}
	}
	return preservedIntegrationWorkspace{WorkspaceCandidate: c, BaseRevision: w.BaseRevision}, nil
}

func checkIntegrationGitConfig(g committedArtifactGit) error {
	// Git may run a configured merge driver while constructing a tree.
	// The fixed local Git environment excludes system and user config.
	config, err := g.workspaceGit(64<<10, "config", "--local", "--no-includes", "--name-only", "--null", "--list")
	if err != nil {
		return err
	}
	for _, key := range strings.Split(strings.ToLower(string(config)), "\x00") {
		if strings.HasPrefix(key, "merge.") || key == "core.attributesfile" {
			return errors.New("integration requires Git configuration without custom merge behavior")
		}
	}
	return nil
}

func confirmIntegrationTarget(g committedArtifactGit, c store.IntegrationCandidate) error {
	obs, err := workspaceCandidateRef(g, c.TargetRef)
	if err != nil {
		return err
	}
	if obs != c.TargetRevision {
		return errIntegrationTargetMoved
	}
	return nil
}

var errIntegrationTargetMoved = errors.New("integration target differs from the pinned revision")

func preserveIntegration(g committedArtifactGit, c store.IntegrationCandidate, authority integrationPreparation) (store.IntegrationCandidate, error) {
	if !workspaceIDPattern.MatchString(c.ID) || !artifactGitOID.MatchString(c.Revision) ||
		!integrationTargetRef.MatchString(c.TargetRef) || !artifactGitOID.MatchString(c.TargetRevision) {
		return c, errors.New("recorded integration identity is invalid")
	}
	if c.RightWorkspace == "" && c.Revision == c.LeftRevision {
		if c.Revision == c.TargetRevision {
			return c, errors.New("single-workspace integration does not match its preserved input")
		}
		if _, err := g.workspaceGit(0, "merge-base", "--is-ancestor", c.TargetRevision, c.Revision); err != nil {
			return c, errors.New("single-workspace integration does not descend from its pinned target")
		}
	} else {
		first, second := c.LeftRevision, c.RightRevision
		if c.RightWorkspace == "" {
			first, second = c.TargetRevision, c.LeftRevision
		}
		parents, err := g.workspaceGit(200, "rev-list", "--parents", "-n", "1", c.Revision)
		if err != nil || strings.TrimSpace(string(parents)) != c.Revision+" "+first+" "+second {
			return c, errors.New("recorded integration commit does not match its exact inputs")
		}
	}
	ref, err := workspaceCandidateRef(g, c.Ref())
	if err != nil {
		return c, err
	}
	if ref == "" && c.State == "PENDING" {
		if err := authority.effect(func() error {
			if err := confirmIntegrationTarget(g, c); err != nil {
				return err
			}
			// Lock and verify the exact target in the same Git transaction that creates the candidate ref.
			commands := strings.NewReader("option no-deref\nverify " + c.TargetRef + " " + c.TargetRevision +
				"\noption no-deref\ncreate " + c.Ref() + " " + c.Revision + "\n")
			_, _ = g.scopedGit(g.root, "", "-", commands, 4096, "update-ref", "--stdin")
			// Observe the ref after the command, including an uncertain command result.
			return nil
		}); err != nil {
			return c, err
		}
		ref, err = workspaceCandidateRef(g, c.Ref())
	}
	if err != nil || ref != c.Revision {
		return c, errors.New("combined revision reference could not be confirmed")
	}
	if c.State == "PENDING" {
		var result store.IntegrationCandidate
		err := authority.effect(func() error {
			var confirmErr error
			result, confirmErr = authority.confirm(c)
			return confirmErr
		})
		return result, err
	}
	return c, nil
}

func verifyIntegration(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate, pass bool, evidence string) (store.IntegrationCandidate, error) {
	var result store.IntegrationCandidate
	err := db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
		current, found, err := db.IntegrationCandidate(c.ProjectID, c.ID)
		if err != nil || !found || current.Revision != c.Revision {
			return errors.New("integration candidate changed before verification")
		}
		if current.State != "READY" && current.State != "VERIFIED" && current.State != "REJECTED" && current.State != "STALE" {
			return errors.New("verification requires a published candidate from integration prepare")
		}
		current, err = preserveIntegration(g, current, localIntegrationPreparation(db))
		if err != nil {
			return err
		}
		if current.Evidence == evidence && ((!pass && current.State == "REJECTED") || (pass && current.State == "STALE")) {
			result = current
			return nil
		}
		next := "REJECTED"
		if pass {
			next = "VERIFIED"
			if err := confirmIntegrationTarget(g, current); err != nil {
				if !errors.Is(err, errIntegrationTargetMoved) {
					return err
				}
				next = "STALE"
			}
		}
		if current.State == "VERIFIED" && current.Evidence == evidence && next == "VERIFIED" {
			result = current
			return nil
		}
		result, err = db.TransitionIntegrationCandidate(current, next, evidence)
		return err
	})
	return result, err
}

func promoteIntegration(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate) (store.IntegrationCandidate, error) {
	return promoteIntegrationWithChecks(db, g, c, activation.CoordinatorBinding{}, nil)
}

func promoteIntegrationWithChecks(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate,
	binding activation.CoordinatorBinding, passedGitChecks []string,
) (store.IntegrationCandidate, error) {
	var result store.IntegrationCandidate
	err := db.WithIntegrationTargetLock(c.ProjectID, c.TargetRef, func() error {
		return db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
			current, found, err := db.IntegrationCandidate(c.ProjectID, c.ID)
			if err != nil || !found || current.Revision != c.Revision || current.TargetRef != c.TargetRef || current.TargetRevision != c.TargetRevision {
				return errors.New("integration candidate changed before promotion")
			}
			if current.State == "PROMOTED" || current.State == "STALE" {
				result = current
				return nil
			}
			if current.State != "VERIFIED" && current.State != "PROMOTING" {
				return errors.New("promotion requires independent verification of the exact combined revision")
			}
			if _, err := preserveIntegration(g, current, localIntegrationPreparation(db)); err != nil {
				return err
			}
			observed, err := workspaceCandidateRef(g, current.TargetRef)
			if err != nil {
				return err
			}
			if current.State == "PROMOTING" && observed == current.Revision {
				result, err = db.TransitionIntegrationCandidate(current, "PROMOTED", current.Evidence)
				return err
			}
			if current.State == "PROMOTING" && observed == current.TargetRevision {
				return errors.New("prior integration promotion remains unconfirmed at the original base; inspect its history before creating a new intent")
			}
			if observed != current.TargetRevision {
				result, err = db.TransitionIntegrationCandidate(current, "STALE", current.Evidence)
				return err
			}
			if err := checkIntegrationTargetUnattached(g, current.TargetRef); err != nil {
				return err
			}
			if current.State == "VERIFIED" {
				if len(passedGitChecks) == 0 {
					current, err = db.TransitionIntegrationCandidate(current, "PROMOTING", current.Evidence)
				} else {
					current, err = beginOpenEndedGitPromotion(db, g, current, binding, passedGitChecks)
				}
				if err != nil {
					return err
				}
			}
			if err := checkIntegrationTargetUnattached(g, current.TargetRef); err != nil {
				return err
			}
			var updateErr error
			if len(passedGitChecks) > 0 {
				updateErr = updateOpenEndedIntegrationTarget(g, current)
			} else {
				_, updateErr = g.workspaceGit(4096, "update-ref", "--no-deref", current.TargetRef, current.Revision, current.TargetRevision)
			}
			observed, err = workspaceCandidateRef(g, current.TargetRef)
			if err != nil {
				return err
			}
			switch observed {
			case current.Revision:
				result, err = db.TransitionIntegrationCandidate(current, "PROMOTED", current.Evidence)
			case current.TargetRevision:
				return errors.Join(errors.New("conditional integration update did not converge"), updateErr)
			default:
				result, err = db.TransitionIntegrationCandidate(current, "STALE", current.Evidence)
			}
			return err
		})
	})
	return result, err
}

func checkIntegrationTargetUnattached(g committedArtifactGit, ref string) error {
	list, err := g.workspaceGit(1<<20, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	for _, field := range strings.Split(string(list), "\x00") {
		if strings.EqualFold(field, "branch "+ref) {
			return errors.New("integration promotion requires an unchecked-out local target")
		}
	}
	return nil
}

func acceptCoordinatorIntegration(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant,
	id, revision string, continueAfter bool) (store.IntegrationAcceptance, error) {
	if !workspaceIDPattern.MatchString(id) || !artifactGitOID.MatchString(revision) {
		return store.IntegrationAcceptance{}, errors.New("integration acceptance requires an exact candidate UUID and full revision")
	}
	if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
		return store.IntegrationAcceptance{}, err
	}
	c, replay, err := db.CoordinatorIntegrationAcceptance(grant, id, revision)
	if err != nil || replay.CandidateID != "" {
		return replay, err
	}
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: binding.Manifest.ProjectRoot}
	confirm := func() error {
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		target, err := workspaceCandidateRef(g, c.TargetRef)
		if err != nil || target != c.Revision {
			return errors.New("integration target no longer points to the promoted revision")
		}
		ref, err := workspaceCandidateRef(g, c.Ref())
		if err != nil || ref != c.Revision {
			return errors.New("integration candidate ref no longer matches the promoted revision")
		}
		return nil
	}
	var result store.IntegrationAcceptance
	err = db.WithIntegrationTargetLock(c.ProjectID, c.TargetRef, func() error {
		return db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
			current, recorded, err := db.CoordinatorIntegrationAcceptance(grant, id, revision)
			if err != nil {
				return err
			}
			if recorded.CandidateID != "" {
				result = recorded
				return nil
			}
			if current != c {
				return errors.New("integration candidate changed before artifact acceptance")
			}
			if err := confirm(); err != nil {
				return err
			}
			inputs, err := db.CoordinatorIntegratedArtifactInputs(grant, c)
			if err != nil {
				return err
			}
			for _, capture := range inputs {
				if capture.ScopeJSON == "" {
					continue
				}
				scope, err := store.ParseOpenEndedGitScope(capture.ScopeJSON)
				if err != nil {
					return err
				}
				if err := g.verifyCapturedWorkspaceCandidate(scope.BaseRevision, capture); err != nil {
					return err
				}
			}
			return holdIntegrationRefs(g, c, func(stillHeld func() error) error {
				var observations [2]store.CommittedArtifactObservation
				for i, capture := range inputs {
					observations[i], err = g.observeIntegratedCapture(c.Revision, capture)
					if err != nil {
						return err
					}
				}
				result, err = db.AcceptCoordinatorIntegratedArtifacts(grant, c, observations, func() error {
					if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
						return err
					}
					return stillHeld()
				}, continueAfter)
				return err
			}, inputs...)
		})
	})
	if err == nil {
		err = checkCoordinatorEffectBinding(binding, grant)
	}
	return result, err
}

// Hold a verify-only Git transaction open during the bounded SQLite write.
// The input lock covers both exact refs and never requests a ref update.
func holdIntegrationRefs(g committedArtifactGit, c store.IntegrationCandidate, run func(func() error) error, inputs ...store.WorkspaceArtifactCapture) error {
	if !store.IsIntegrationPreparationRef(c.TargetRef) || !workspaceIDPattern.MatchString(c.ID) || !artifactGitOID.MatchString(c.Revision) {
		return errors.New("invalid integration ref verification identity")
	}
	refs := []gitRefExpectation{{ref: c.TargetRef, revision: c.Revision}, {ref: c.Ref(), revision: c.Revision}}
	for _, capture := range inputs {
		if capture.ScopeJSON == "" {
			continue
		}
		if !workspaceIDPattern.MatchString(capture.WorkspaceID) || capture.Ref != "refs/agent-harness/candidates/"+capture.WorkspaceID ||
			!artifactGitOID.MatchString(capture.Revision) {
			return errors.New("invalid open-ended integration source capture identity")
		}
		refs = append(refs, gitRefExpectation{ref: capture.Ref, revision: capture.Revision})
	}
	return holdGitRefExpectations(g, refs, run)
}

// Callers validate the exact ref names and revision before preparing the transaction.
func holdVerifiedGitRefs(g committedArtifactGit, refs []string, revision string, run func(func() error) error) error {
	expectations := make([]gitRefExpectation, 0, len(refs))
	for _, ref := range refs {
		expectations = append(expectations, gitRefExpectation{ref: ref, revision: revision})
	}
	return holdGitRefExpectations(g, expectations, run)
}

type gitRefExpectation struct {
	ref      string
	revision string
}

func holdGitRefExpectations(g committedArtifactGit, refs []gitRefExpectation, run func(func() error) error) error {
	return runGitRefTransaction(g, refs, "", run)
}

func runGitRefTransaction(g committedArtifactGit, refs []gitRefExpectation, update string, run func(func() error) error) error {
	args, err := g.scopedGitArgs(g.root, "", "-")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := g.artifactGitProcess(ctx, g.root, "", append(args, "update-ref", "--stdin")...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer out.Close()
	if err := cmd.Start(); err != nil {
		return err
	}
	finished := false
	defer func() {
		if !finished {
			_ = in.Close()
			_ = cmd.Wait()
		}
	}()
	readback := bufio.NewScanner(out)
	readback.Buffer(make([]byte, 256), 1024)
	commands := "start\n"
	for _, ref := range refs {
		commands += "option no-deref\nverify " + ref.ref + " " + ref.revision + "\n"
	}
	commands += update + "prepare\n"
	if _, err := io.WriteString(in, commands); err != nil || !readback.Scan() || readback.Text() != "start: ok" ||
		!readback.Scan() || readback.Text() != "prepare: ok" {
		return errors.New("could not lock the exact Git refs for verification")
	}
	prepared := time.Now()
	confirm := func() error {
		if ctx.Err() != nil || time.Since(prepared) >= 5*time.Second {
			return errors.New("Git ref verification exceeded its bounded window")
		}
		return nil
	}
	runErr := run(confirm)
	finish := "abort"
	if update != "" && runErr == nil {
		runErr = confirm()
		if runErr == nil {
			finish = "commit"
		}
	}
	_, writeErr := io.WriteString(in, finish+"\n")
	_ = in.Close()
	acknowledged := readback.Scan() && readback.Text() == finish+": ok"
	waitErr := cmd.Wait()
	finished = true
	if writeErr != nil || waitErr != nil || !acknowledged {
		return errors.Join(runErr, fmt.Errorf("Git ref transaction %s was unconfirmed; reconcile before retry", finish))
	}
	return runErr
}

func abandonIntegrationPromotion(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate, evidence string) (store.IntegrationCandidate, error) {
	var result store.IntegrationCandidate
	err := db.WithIntegrationTargetLock(c.ProjectID, c.TargetRef, func() error {
		return db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
			current, found, err := db.IntegrationCandidate(c.ProjectID, c.ID)
			if err != nil || !found || current.Revision != c.Revision || current.TargetRef != c.TargetRef || current.TargetRevision != c.TargetRevision {
				return errors.New("integration candidate changed before promotion reconciliation")
			}
			if current.State == "ABANDONED" && current.Evidence == evidence {
				result = current
				return nil
			}
			if current.State != "PROMOTING" {
				return errors.New("only an unresolved promotion can be abandoned")
			}
			if err := confirmIntegrationTarget(g, current); err != nil {
				return err
			}
			result, err = db.TransitionIntegrationCandidate(current, "ABANDONED", evidence)
			return err
		})
	})
	return result, err
}
