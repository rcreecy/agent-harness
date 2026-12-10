package main

import (
	"bytes"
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

	"agent-harness/internal/activation"
	"agent-harness/internal/core"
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
	CodexSHA256                         string `json:",omitempty"`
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

type delegatedIntegrationRecipe struct {
	Codex            string   `json:"codex"`
	CodexSHA256      string   `json:"codex_sha256"`
	Executable       string   `json:"executable"`
	ExecutableSHA256 string   `json:"executable_sha256"`
	Args             []string `json:"args"`
	TimeoutMs        int      `json:"timeout_ms"`
	FailureExitCode  int      `json:"failure_exit_code"`
	SnapshotRoot     string   `json:"snapshot_root"`
}

func loadDelegatedIntegrationRecipe(m activation.Manifest, path string) (integrationRecipe, string, string, error) {
	if filepath.Clean(path) != path || !filepath.IsAbs(path) || !nativecontrol.IsDirectLocalDirectory(filepath.Dir(path)) ||
		pathContains(m.ProjectRoot, path) || pathContains(m.StateRoot, path) || pathContains(m.ArtifactRoot, path) || !pathIsDirect(path) {
		return integrationRecipe{}, "", "", errors.New("delegated recipe requires a direct local file outside the project and Harness state")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() < 1 || info.Size() > 48<<10 {
		return integrationRecipe{}, "", "", errors.New("delegation requires a bounded regular recipe file")
	}
	f, err := os.Open(path)
	if err != nil {
		return integrationRecipe{}, "", "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return integrationRecipe{}, "", "", errors.New("delegated recipe file identity changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, 48<<10+1))
	if err != nil || int64(len(data)) != info.Size() || len(data) > 48<<10 || !utf8.Valid(data) {
		return integrationRecipe{}, "", "", errors.New("delegated recipe file could not be read within its bounds")
	}
	var config delegatedIntegrationRecipe
	if err := uniqueIntegrationRecipeKeys(data); err != nil {
		return integrationRecipe{}, "", "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&config) != nil || decoder.Decode(new(any)) != io.EOF || config.TimeoutMs < 1000 || config.TimeoutMs > 60000 ||
		len(config.CodexSHA256) != 64 || !artifactGitOID.MatchString(config.CodexSHA256) ||
		!safeWorkspaceParent(m, config.SnapshotRoot) {
		return integrationRecipe{}, "", "", errors.New("delegation requires one valid recipe with a direct disposable snapshot parent")
	}
	if pathContains(config.SnapshotRoot, path) {
		return integrationRecipe{}, "", "", errors.New("delegated recipe file must be separate from the disposable snapshot parent")
	}
	recipe := integrationRecipe{Codex: config.Codex, CodexSHA256: config.CodexSHA256, Executable: config.Executable, ExecutableSHA256: config.ExecutableSHA256,
		Args: config.Args, Timeout: time.Duration(config.TimeoutMs) * time.Millisecond, FailureExitCode: config.FailureExitCode}
	if _, err := recipe.digest(); err != nil {
		return integrationRecipe{}, "", "", err
	}
	if err := validateIntegrationRecipeLocations(m.ProjectRoot, config.SnapshotRoot, recipe); err != nil {
		return integrationRecipe{}, "", "", err
	}
	return recipe, config.SnapshotRoot, fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func uniqueIntegrationRecipeKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return errors.New("integration recipe must be one JSON object")
	}
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || key != strings.ToLower(key) || seen[key] || decoder.Decode(new(json.RawMessage)) != nil {
			return errors.New("integration recipe has invalid or duplicate field names")
		}
		seen[key] = true
	}
	return nil
}

func validateIntegrationRecipeLocations(project, snapshot string, recipe integrationRecipe) error {
	for _, path := range []string{recipe.Executable, recipe.Codex} {
		if pathContains(project, path) || pathContains(snapshot, path) {
			return errors.New("approved verifier and Codex executables must be outside the project and snapshot parent")
		}
	}
	return nil
}

func withIntegrationRecipeCustody(recipe integrationRecipe, run func() error) error {
	paths := []string{recipe.Executable}
	if recipe.CodexSHA256 != "" {
		paths = append(paths, recipe.Codex)
	}
	return withReadOnlyFileCustody(paths, func() error {
		if err := verifyRecipeExecutable(recipe.Executable, recipe.ExecutableSHA256, 256<<20); err != nil {
			return err
		}
		if recipe.CodexSHA256 != "" {
			if err := verifyRecipeExecutable(recipe.Codex, recipe.CodexSHA256, 1<<30); err != nil {
				return fmt.Errorf("approved Codex runtime check: %w", err)
			}
		}
		return run()
	})
}

func runIntegrationCheck(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate, recipe integrationRecipe, parent string) (store.IntegrationCandidate, error) {
	digest, err := recipe.digest()
	if err != nil {
		return c, err
	}
	return verifyIntegrationCandidate(db, g, c, recipe, digest, parent, nil, nil)
}

func checkCoordinatorIntegration(db *store.Store, binding activation.CoordinatorBinding, grant store.CoordinatorGrant, id, revision string) (map[string]any, error) {
	if !workspaceIDPattern.MatchString(id) || !artifactGitOID.MatchString(revision) {
		return nil, errors.New("integration check requires an exact candidate UUID and full revision")
	}
	if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
		return nil, err
	}
	scope := store.IntegrationCandidate{ProjectID: grant.ProjectID, MissionID: grant.MissionID, TargetRef: grant.IntegrationTarget}
	if err := db.ValidateIntegrationPreparation(grant, scope); err != nil {
		return nil, err
	}
	if grant.IntegrationRecipePath == "" || grant.IntegrationRecipeSHA256 == "" {
		return nil, errors.New("integration check requires an approved recipe grant")
	}
	c, found, err := db.IntegrationCandidate(grant.ProjectID, id)
	if err != nil {
		return nil, err
	}
	if !found || c.MissionID != grant.MissionID || c.TargetRef != grant.IntegrationTarget || c.Revision != revision {
		return nil, errors.New("candidate and revision are outside the current integration check grant")
	}
	checkAuthority := func() error {
		if err := checkCoordinatorEffectBinding(binding, grant); err != nil {
			return err
		}
		return db.ValidateIntegrationPreparation(grant, c)
	}
	evidence, found, err := db.IntegrationCheckEvidence(c)
	if err != nil {
		return nil, err
	}
	if found {
		if evidence.RecipeSHA256 != grant.IntegrationRecipeSHA256 || evidence.ID != c.Evidence {
			return nil, errors.New("integration candidate already has a different observed verification disposition")
		}
		if err := checkAuthority(); err != nil {
			return nil, err
		}
		return map[string]any{"candidate": c, "observed_check": evidence}, nil
	}
	recipe, parent, digest, err := loadDelegatedIntegrationRecipe(binding.Manifest, grant.IntegrationRecipePath)
	if err != nil || digest != grant.IntegrationRecipeSHA256 {
		return nil, errors.New("approved integration recipe is unavailable or has changed")
	}
	g := committedArtifactGit{executable: grant.ArtifactGitExecutable, root: binding.Manifest.ProjectRoot}
	observed, err := verifyIntegrationCandidate(db, g, c, recipe, digest, parent, &grant, checkAuthority)
	if err != nil {
		return nil, err
	}
	evidence, found, err = db.IntegrationCheckEvidence(observed)
	if err != nil || !found {
		return nil, errors.New("integration check evidence could not be read back")
	}
	if err := checkAuthority(); err != nil {
		return nil, err
	}
	return map[string]any{"candidate": observed, "observed_check": evidence}, nil
}

func verifyIntegrationCandidate(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate, recipe integrationRecipe,
	digest, parent string, grant *store.CoordinatorGrant, checkAuthority func() error) (store.IntegrationCandidate, error) {
	if err := validateIntegrationRecipeLocations(g.root, parent, recipe); err != nil {
		return c, err
	}
	submit := func(run func() error) error { return run() }
	if grant != nil {
		submit = func(run func() error) error {
			return db.WithDispatchLock(func() error {
				if err := checkAuthority(); err != nil {
					return err
				}
				return run()
			})
		}
	}
	var result store.IntegrationCandidate
	err := db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
		if checkAuthority != nil {
			if err := checkAuthority(); err != nil {
				return err
			}
		}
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
		if pending, err := db.IntegrationCheckObligation(current); err != nil || pending != "" {
			if err != nil {
				return err
			}
			return fmt.Errorf("prior integration check requires runtime and snapshot reconciliation at %s", pending)
		}
		if _, err := preserveIntegration(g, current, localIntegrationPreparation(db)); err != nil {
			return err
		}
		if err := confirmIntegrationTarget(g, current); err != nil {
			return err
		}
		check, err = executeIntegrationRecipe(db, g, current, recipe, digest, parent, grant, submit)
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
		return submit(func() error {
			if grant != nil {
				result, err = db.RecordCoordinatorIntegrationCheck(*grant, current, next, check)
			} else {
				result, err = db.RecordIntegrationCheck(current, next, check)
			}
			return err
		})
	})
	return result, err
}

func executeIntegrationRecipe(db *store.Store, g committedArtifactGit, c store.IntegrationCandidate, recipe integrationRecipe, digest, parent string,
	grant *store.CoordinatorGrant, submit func(func() error) error) (check store.IntegrationCheckEvidence, runErr error) {
	root, err := os.OpenRoot(parent)
	if err != nil {
		return check, err
	}
	defer root.Close()
	originalParent, err := root.Stat(".")
	if err != nil {
		return check, err
	}
	sameParent := func() bool {
		current, err := os.Lstat(parent)
		return err == nil && os.SameFile(current, originalParent) && nativecontrol.IsDirectLocalDirectory(parent)
	}
	name := "ah-check-" + core.NewID()
	owned := filepath.Join(parent, name)
	var lease string
	if err := submit(func() error {
		var err error
		lease, err = db.ReserveIntegrationCheckExecution(c, digest, owned, grant)
		return err
	}); err != nil {
		return check, err
	}
	if err := root.Mkdir(name, 0700); err != nil {
		if !errors.Is(err, os.ErrExist) && sameParent() {
			if _, absent := root.Lstat(name); errors.Is(absent, os.ErrNotExist) {
				return check, errors.Join(err, db.ReleaseIntegrationCheckExecution(c, lease))
			}
		}
		return check, fmt.Errorf("verification directory creation could not be confirmed at %s: %w", owned, err)
	}
	created, err := root.Lstat(name)
	if err != nil || !created.IsDir() || !sameParent() || !nativecontrol.IsDirectLocalDirectory(owned) {
		return check, fmt.Errorf("disposable verification root ownership could not be confirmed at %s", owned)
	}
	sameDirectory := func() bool {
		current, err := os.Lstat(owned)
		return err == nil && os.SameFile(current, created) && sameParent() && nativecontrol.IsDirectLocalDirectory(owned)
	}
	defer func() {
		if errors.Is(runErr, nativecontrol.ErrVerificationStillUncertain) {
			runErr = errors.Join(runErr, fmt.Errorf("retained verification directory at %s pending runtime disposition", owned))
			return
		}
		if !sameDirectory() {
			runErr = errors.Join(runErr, fmt.Errorf("verification directory ownership changed at %s", owned))
			return
		}
		if err := root.RemoveAll(name); err != nil {
			runErr = errors.Join(runErr, fmt.Errorf("verification directory cleanup failed at %s: %w", owned, err))
			return
		}
		if _, err := os.Lstat(owned); !errors.Is(err, os.ErrNotExist) || !sameParent() {
			runErr = errors.Join(runErr, fmt.Errorf("verification directory removal could not be confirmed at %s", owned))
			return
		}
		runErr = errors.Join(runErr, db.ReleaseIntegrationCheckExecution(c, lease))
	}()
	snapshot := filepath.Join(owned, "snapshot")
	if err := root.Mkdir(filepath.Join(name, "snapshot"), 0700); err != nil {
		return check, err
	}
	if !sameDirectory() {
		return check, fmt.Errorf("verification directory identity changed before materialization at %s", owned)
	}
	if err := materializeIntegrationSnapshot(g, snapshot, c.Revision); err != nil {
		return check, err
	}
	check.RecipeSHA256, check.ExecutableSHA256 = digest, recipe.ExecutableSHA256
	argv := append([]string{recipe.Executable}, recipe.Args...)
	runErr = withIntegrationRecipeCustody(recipe, func() error {
		if !sameDirectory() {
			return fmt.Errorf("verification directory identity changed before runtime execution at %s", owned)
		}
		start := time.Now()
		code, err := nativecontrol.VerifyReadOnlyAuthorized(context.Background(), recipe.Codex, owned, snapshot, argv, recipe.Timeout, submit)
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

func reconcileIntegrationCheck(db *store.Store, c store.IntegrationCandidate) error {
	return db.WithIntegrationRequestLock(c.ProjectID, c.RequestID, func() error {
		path, err := db.IntegrationCheckObligation(c)
		if err != nil || path == "" {
			return err
		}
		if !nativecontrol.IsDirectLocalDirectory(filepath.Dir(path)) {
			return errors.New("verification snapshot parent identity could not be confirmed")
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("verification snapshot still exists or absence could not be confirmed at %s", path)
		}
		return db.ReconcileIntegrationCheckExecution(c, path)
	})
}

func verifyRecipeExecutable(path, expected string, binaryLimit int64) error {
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
