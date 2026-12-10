package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
	"unicode"

	"agent-harness/internal/activation"
	"agent-harness/internal/store"
)

var integrationTargetRef = regexp.MustCompile(`^refs/heads/[A-Za-z0-9][A-Za-z0-9._/-]{0,119}$`)
var integrationPromotionRef = regexp.MustCompile(`^refs/heads/agent-harness/[A-Za-z0-9][A-Za-z0-9._-]{0,96}$`)

func runIntegration(operation string, args []string, output io.Writer) error {
	f := flag.NewFlagSet("integration "+operation, flag.ContinueOnError)
	root := f.String("project-root", "", "installed project root")
	git := f.String("git", "", "approved absolute local Git executable")
	request := f.String("request-id", "", "stable integration preparation request")
	mission := f.String("mission", "", "mission owning both workspaces")
	left := f.String("left", "", "first preserved workspace UUID")
	right := f.String("right", "", "second preserved workspace UUID")
	target := f.String("target", "", "exact local branch ref")
	base := f.String("base", "", "expected full target commit")
	id := f.String("id", "", "integration candidate UUID")
	revision := f.String("revision", "", "exact combined revision tested")
	evidence := f.String("evidence", "", "independent verification evidence reference")
	pass := f.Bool("pass", false, "record a passing combined check")
	fail := f.Bool("fail", false, "record a failing combined check")
	confirm := f.Bool("confirm", false, "authorize candidate creation or attest independent verification")
	custody := f.Bool("confirm-exclusive-git-custody", false, "confirm exclusive control of the repository and its linked worktrees during promotion")
	if err := f.Parse(args); err != nil {
		return err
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
	case "prepare":
		if !*confirm || *mission == "" || *request == "" || len(*request) > 256 || !workspaceIDPattern.MatchString(*left) ||
			strings.IndexFunc(*request, unicode.IsControl) >= 0 || !workspaceIDPattern.MatchString(*right) || *left == *right || !integrationTargetRef.MatchString(*target) || !artifactGitOID.MatchString(*base) {
			return errors.New("integration preparation requires confirmation, a request and mission, two exact workspaces and a local branch at a pinned commit")
		}
		record, err = prepareIntegration(db, g, store.IntegrationCandidate{ProjectID: project, MissionID: *mission, RequestID: *request,
			TargetRef: *target, TargetRevision: *base, LeftWorkspace: *left, RightWorkspace: *right})
	case "status", "verify", "promote", "abandon-promotion":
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
		if operation == "promote" {
			if !*confirm || !*custody || *target != record.TargetRef || *base != record.TargetRevision || *revision != record.Revision ||
				!integrationPromotionRef.MatchString(*target) || !artifactGitOID.MatchString(*base) || !artifactGitOID.MatchString(*revision) {
				return errors.New("promotion requires operator confirmation of exclusive Git custody, the dedicated Harness local branch and exact recorded base and revision")
			}
			record, err = promoteIntegration(db, g, record)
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
	if operation == "status" {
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
		_, err = fmt.Fprintln(output, store.Marshal(struct {
			store.IntegrationCandidate
			TargetFreshness string `json:"target_freshness"`
		}{record, freshness}))
		return err
	}
	_, err = fmt.Fprintln(output, store.Marshal(record))
	return err
}

func prepareIntegration(db *store.Store, g committedArtifactGit, requested store.IntegrationCandidate) (store.IntegrationCandidate, error) {
	var result store.IntegrationCandidate
	err := db.WithIntegrationRequestLock(requested.ProjectID, requested.RequestID, func() error {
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
			result, err = preserveIntegration(db, g, existing)
			return err
		}
		if err := confirmIntegrationTarget(g, requested); err != nil {
			return err
		}
		if err := checkIntegrationGitConfig(g); err != nil {
			return err
		}
		requested.LeftRevision, err = preservedIntegrationInput(db, g, requested, requested.LeftWorkspace)
		if err != nil {
			return err
		}
		requested.RightRevision, err = preservedIntegrationInput(db, g, requested, requested.RightWorkspace)
		if err != nil {
			return err
		}
		tree, err := g.workspaceGit(64<<10, "merge-tree", "--write-tree", "--no-messages", "--merge-base="+requested.TargetRevision, requested.LeftRevision, requested.RightRevision)
		if err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				return err
			}
			if err := confirmIntegrationTarget(g, requested); err != nil {
				return err
			}
			requested.State = "CONFLICT"
			result, err = db.ReserveIntegrationCandidate(requested)
			return err
		}
		oid := strings.TrimSpace(string(tree))
		if !artifactGitOID.MatchString(oid) || len(oid) != len(requested.TargetRevision) {
			return errors.New("Git did not return an exact combined tree")
		}
		commit, err := g.workspaceGit(66, "-c", "user.name=Agent Harness", "-c", "user.email=agent-harness@localhost", "-c", "commit.gpgSign=false",
			"commit-tree", oid, "-p", requested.LeftRevision, "-p", requested.RightRevision, "-m", "Prepare Agent Harness combined integration candidate")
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
		reserved, err := db.ReserveIntegrationCandidate(requested)
		if err != nil {
			return err
		}
		result, err = preserveIntegration(db, g, reserved)
		return err
	})
	return result, err
}

func preservedIntegrationInput(db *store.Store, g committedArtifactGit, request store.IntegrationCandidate, id string) (string, error) {
	w, err := db.Workspace(request.ProjectID, id)
	if err != nil || w.MissionID != request.MissionID || !sameArtifactPath(w.Repository, g.root) || w.BaseRevision != request.TargetRevision {
		return "", errors.New("integration input requires the same repository, mission and pinned target base")
	}
	c, found, err := db.WorkspaceCandidate(w)
	if err != nil || !found || c.State != "PRESERVED" || c.Ref != "refs/agent-harness/candidates/"+id || c.Revision == request.TargetRevision {
		return "", errors.New("integration input requires an exact preserved workspace candidate")
	}
	ref, err := workspaceCandidateRef(g, c.Ref)
	if err != nil || ref != c.Revision || !artifactGitOID.MatchString(ref) {
		return "", errors.New("workspace candidate reference could not be confirmed")
	}
	if _, err := g.workspaceGit(0, "merge-base", "--is-ancestor", request.TargetRevision, c.Revision); err != nil {
		return "", errors.New("integration input does not descend from the target commit")
	}
	return c.Revision, nil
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

func preserveIntegration(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate) (store.IntegrationCandidate, error) {
	if !workspaceIDPattern.MatchString(c.ID) || !artifactGitOID.MatchString(c.Revision) {
		return c, errors.New("recorded integration identity is invalid")
	}
	parents, err := g.workspaceGit(200, "rev-list", "--parents", "-n", "1", c.Revision)
	if err != nil || strings.TrimSpace(string(parents)) != c.Revision+" "+c.LeftRevision+" "+c.RightRevision {
		return c, errors.New("recorded integration commit does not match its exact inputs")
	}
	ref, err := workspaceCandidateRef(g, c.Ref())
	if err != nil {
		return c, err
	}
	if ref == "" && c.State == "PENDING" {
		if err := confirmIntegrationTarget(g, c); err != nil {
			return c, err
		}
		_, _ = g.workspaceGit(4096, "update-ref", "--no-deref", c.Ref(), c.Revision, strings.Repeat("0", len(c.Revision)))
		ref, err = workspaceCandidateRef(g, c.Ref())
	}
	if err != nil || ref != c.Revision {
		return c, errors.New("combined revision reference could not be confirmed")
	}
	if c.State == "PENDING" {
		return db.TransitionIntegrationCandidate(c, "READY", "")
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
		current, err = preserveIntegration(db, g, current)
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
			if _, err := preserveIntegration(db, g, current); err != nil {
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
				current, err = db.TransitionIntegrationCandidate(current, "PROMOTING", current.Evidence)
				if err != nil {
					return err
				}
			}
			if err := checkIntegrationTargetUnattached(g, current.TargetRef); err != nil {
				return err
			}
			_, updateErr := g.workspaceGit(4096, "update-ref", "--no-deref", current.TargetRef, current.Revision, current.TargetRevision)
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
