package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agent-harness/internal/nativecontrol"
	"agent-harness/internal/store"
)

type repeatedStrings []string

func (values *repeatedStrings) String() string { return strings.Join(*values, " ") }
func (values *repeatedStrings) Set(value string) error {
	*values = append(*values, value)
	return nil
}

type integrationRecipe struct {
	Codex, Executable, ExecutableSHA256 string
	Args                                repeatedStrings
	Timeout                             time.Duration
	FailureExitCode                     int
}

func (recipe integrationRecipe) digest() (string, error) {
	if nativecontrol.ValidateExecutable(recipe.Codex) != nil || nativecontrol.ValidateExecutable(recipe.Executable) != nil ||
		len(recipe.ExecutableSHA256) != 64 || !artifactGitOID.MatchString(recipe.ExecutableSHA256) ||
		len(recipe.Args) > 32 || recipe.Timeout < time.Second || recipe.Timeout > time.Minute || recipe.Timeout%time.Millisecond != 0 ||
		recipe.FailureExitCode < 1 || recipe.FailureExitCode > 125 {
		return "", errors.New("invalid bounded verification recipe")
	}
	for _, arg := range recipe.Args {
		if len(arg) > 1024 || !utf8.ValidString(arg) || strings.IndexFunc(arg, unicode.IsControl) >= 0 {
			return "", errors.New("verification recipe argument exceeds its bounds")
		}
	}
	payload, err := json.Marshal(struct {
		Contract string
		Recipe   integrationRecipe
	}{"windows-mxc-read-only-v1", recipe})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(payload)), nil
}

func runIntegrationCheck(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate, recipe integrationRecipe, parent string) (store.IntegrationCandidate, error) {
	digest, err := recipe.digest()
	if err != nil {
		return c, err
	}
	for _, path := range []string{recipe.Executable, recipe.Codex} {
		if pathContains(g.root, path) || pathContains(parent, path) {
			return c, errors.New("approved verifier and Codex executables must be outside the project and snapshot parent")
		}
	}
	var result store.IntegrationCandidate
	err = db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
		current, found, err := db.IntegrationCandidate(c.ProjectID, c.ID)
		if err != nil || !found || current.Revision != c.Revision {
			return errors.New("integration candidate changed before execution")
		}
		check, found, err := db.IntegrationCheckEvidence(current)
		if err != nil {
			return err
		}
		if found {
			if check.RecipeSHA256 != digest || check.ID != current.Evidence {
				return errors.New("integration candidate already has a different observed verification disposition")
			}
			result = current
			return nil
		}
		if current.State != "READY" {
			return errors.New("verification execution requires a ready integration candidate")
		}
		if _, err := preserveIntegration(g, current, localIntegrationPreparation(db)); err != nil {
			return err
		}
		if err := confirmIntegrationTarget(g, current); err != nil {
			return err
		}
		check, err = executeIntegrationRecipe(g, current, recipe, digest, parent)
		if err != nil {
			return err
		}
		next := "REJECTED"
		if check.ExitCode == 0 {
			next = "VERIFIED"
			if err := confirmIntegrationTarget(g, current); err != nil {
				if !errors.Is(err, errIntegrationTargetMoved) {
					return err
				}
				next = "STALE"
			}
		}
		result, err = db.RecordIntegrationCheck(current, next, check)
		return err
	})
	return result, err
}

func executeIntegrationRecipe(g committedArtifactGit, c store.IntegrationCandidate, recipe integrationRecipe, digest, parent string) (check store.IntegrationCheckEvidence, runErr error) {
	root, err := os.OpenRoot(parent)
	if err != nil {
		return check, err
	}
	defer root.Close()
	owned, err := os.MkdirTemp(parent, "ah-check-")
	if err != nil {
		return check, err
	}
	name := filepath.Base(owned)
	created, err := root.Lstat(name)
	if err != nil || !created.IsDir() || !nativecontrol.IsDirectLocalDirectory(owned) {
		return check, fmt.Errorf("disposable verification root ownership could not be confirmed at %s", owned)
	}
	defer func() {
		if errors.Is(runErr, nativecontrol.ErrVerificationStillUncertain) {
			runErr = errors.Join(runErr, fmt.Errorf("retained verification directory at %s pending runtime disposition", owned))
			return
		}
		current, err := root.Lstat(name)
		if err != nil || !os.SameFile(current, created) || !nativecontrol.IsDirectLocalDirectory(owned) {
			runErr = errors.Join(runErr, fmt.Errorf("verification directory ownership changed at %s", owned))
			return
		}
		if err := root.RemoveAll(name); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("verification directory cleanup failed at %s: %w", owned, err))
			return
		}
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			runErr = errors.Join(runErr, fmt.Errorf("verification directory removal could not be confirmed at %s", owned))
		}
	}()
	snapshot := filepath.Join(owned, "snapshot")
	if err := os.Mkdir(snapshot, 0700); err != nil {
		return check, err
	}
	if err := materializeIntegrationSnapshot(g, snapshot, c.Revision); err != nil {
		return check, err
	}
	check.RecipeSHA256, check.ExecutableSHA256 = digest, recipe.ExecutableSHA256
	argv := append([]string{recipe.Executable}, recipe.Args...)
	runErr = withReadOnlyFileCustody([]string{recipe.Executable}, func() error {
		if err := verifyRecipeExecutable(recipe.Executable, recipe.ExecutableSHA256); err != nil {
			return err
		}
		start := time.Now()
		code, err := nativecontrol.VerifyReadOnly(context.Background(), recipe.Codex, owned, snapshot, argv, recipe.Timeout)
		check.ExitCode, check.DurationMs = code, time.Since(start).Milliseconds()
		return err
	})
	if runErr != nil {
		return check, runErr
	}
	if check.ExitCode != 0 && check.ExitCode != recipe.FailureExitCode {
		return check, fmt.Errorf("verification recipe exited with inconclusive code %d", check.ExitCode)
	}
	if err := confirmIntegrationSnapshot(g, snapshot, c.Revision); err != nil {
		return check, err
	}
	ref, err := workspaceCandidateRef(g, c.Ref())
	if err != nil || ref != c.Revision {
		return check, errors.New("candidate preservation changed while verification ran")
	}
	return check, nil
}

func verifyRecipeExecutable(path, expected string) error {
	const binaryLimit = 256 << 20
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(file, binaryLimit+1))
	if err != nil || n > binaryLimit || hex.EncodeToString(digest.Sum(nil)) != expected {
		return errors.New("verification executable does not match its approved SHA-256")
	}
	return nil
}
