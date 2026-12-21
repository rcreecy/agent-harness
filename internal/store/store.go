package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agent-harness/internal/core"
	"agent-harness/internal/observe"
	_ "modernc.org/sqlite"
)

type Store struct {
	db                              *sql.DB
	path                            string
	readOnlyBeforeRetention         bool
	readOnlyBeforeSnapshotReviewers bool
}

// WriterIdentity is observed by the local MCP runtime, not supplied by the
// caller. It is a durable correlation aid for operator reconciliation; it is
// not authentication and it never authorizes automatic takeover.
type WriterIdentity struct {
	RuntimeID        string
	ProcessID        int
	ProcessStartedAt string
}

func canonicalStorePath(path string) string {
	abs, err := filepath.Abs(path)
	if err == nil {
		abs = filepath.Clean(abs)
		if resolved, resolveErr := filepath.EvalSymlinks(abs); resolveErr == nil {
			abs = filepath.Clean(resolved)
		}
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(abs)
	}
	return abs
}

const MaxArtifactBytes = 16 << 20
const MaxArtifactCopyBytes = 64 << 20

var errTaskRequiresNativeDispatch = errors.New("task requires the currently delegated private native dispatch route")

func Open(path string) (*Store, error) {
	db, err := openDatabase(path, "_pragma=foreign_keys(1)&_pragma=busy_timeout(2000)&_pragma=synchronous(FULL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: canonicalStorePath(path)}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// OpenReadOnly opens an existing database without creating directories,
// running migrations, or changing SQLite state.
func OpenReadOnly(path string) (*Store, error) {
	if path == "" {
		return nil, errors.New("database path is required")
	}
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := openDatabase(path, "mode=ro&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, path: canonicalStorePath(path)}
	var hasRetention, hasSnapshotReviewers bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='workspace_retention_pins'),
		EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='workspace_native_reviewers')`).Scan(&hasRetention, &hasSnapshotReviewers); err != nil {
		_ = db.Close()
		return nil, err
	}
	s.readOnlyBeforeRetention = !hasRetention
	s.readOnlyBeforeSnapshotReviewers = !hasSnapshotReviewers
	return s, nil
}
func (s *Store) Close() error { return s.db.Close() }

func openDatabase(path, options string) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("database path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	uriPath := filepath.ToSlash(absolute)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	uri := url.URL{Scheme: "file", Path: uriPath, RawQuery: options}
	return sql.Open("sqlite", uri.String())
}

func (s *Store) RegisterArtifact(projectID, taskID, root, relativePath string) (map[string]any, error) {
	return s.registerArtifact(projectID, taskID, root, relativePath, "")
}

func (s *Store) RegisterReviewedArtifact(projectID, taskID, root, relativePath, expectedSHA string) (map[string]any, error) {
	if taskID == "" || !reviewDigestPattern.MatchString(expectedSHA) {
		return nil, errors.New("review artifact requires a task and operator-confirmed lowercase SHA-256")
	}
	return s.registerArtifact(projectID, taskID, root, relativePath, expectedSHA)
}

func (s *Store) registerArtifact(projectID, taskID, root, relativePath, expectedSHA string) (map[string]any, error) {
	if projectID == "" || root == "" || relativePath == "" {
		return nil, errors.New("project, artifact root and relative path are required")
	}
	clean := filepath.Clean(relativePath)
	if !filepath.IsLocal(clean) || clean == "." || strings.ContainsAny(clean, ":\x00") {
		return nil, errors.New("artifact path escapes root")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return nil, err
	}
	artifactRoot, err := os.OpenRoot(rootReal)
	if err != nil {
		return nil, err
	}
	defer artifactRoot.Close()
	file, err := artifactRoot.Open(clean)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > MaxArtifactBytes {
		return nil, errors.New("artifact must be a bounded regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxArtifactBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxArtifactBytes {
		return nil, errors.New("artifact exceeds size limit")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if expectedSHA != "" && expectedSHA != digest {
		return nil, errors.New("review file differs from the operator-confirmed SHA-256")
	}
	id := core.NewID()
	if err = s.db.QueryRow(`INSERT INTO artifact_manifest(id,project_id,task_id,relative_path,sha256,size,created_at)
		VALUES(?,?,?,?,?,?,?) ON CONFLICT(project_id,relative_path) DO UPDATE
		SET task_id=excluded.task_id,sha256=excluded.sha256,size=excluded.size
		WHERE (artifact_manifest.task_id IS excluded.task_id AND artifact_manifest.sha256=excluded.sha256 AND artifact_manifest.size=excluded.size)
		OR (?=0 AND NOT EXISTS(SELECT 1 FROM events WHERE kind='REVIEW_ATTESTED'
			AND task_id=artifact_manifest.task_id AND json_extract(payload,'$.artifact_id')=artifact_manifest.id))
		RETURNING id`, id, projectID, taskID, clean, digest, len(data), time.Now().UTC().Format(time.RFC3339Nano), expectedSHA != "").Scan(&id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("artifact path is already bound to a different task or reviewed digest")
		}
		return nil, err
	}
	return map[string]any{"artifact_id": id, "project_id": projectID, "task_id": taskID, "relative_path": clean, "sha256": digest, "size": len(data)}, nil
}

func (s *Store) RecoveryStatus(artifactRoot string) (map[string]any, error) {
	var mode, generation string
	if err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key='generation'`).Scan(&generation); err != nil {
		return nil, err
	}
	var unknownOutbox int
	if err := s.db.QueryRow(`SELECT count(*) FROM outbox WHERE state='UNKNOWN'`).Scan(&unknownOutbox); err != nil {
		return nil, err
	}
	orphans, err := s.findOrphanArtifacts(artifactRoot)
	if err != nil {
		return nil, err
	}
	unknowns, err := s.UnknownOutbox()
	if err != nil {
		return nil, err
	}
	return map[string]any{"dispatch_mode": mode, "generation": generation, "unknown_outbox": unknownOutbox, "unknown_outbox_items": unknowns, "orphan_artifacts": orphans}, nil
}

// ReconcileReport returns a bounded, read-only view of the work and external
// effects that need operator reconciliation. It deliberately performs no
// dispatch, retry, cancellation, or state transition.
func (s *Store) ReconcileReport(projectID, artifactRoot string) (map[string]any, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, errors.New("project is required")
	}
	var projectTasks, projectCount int
	var isolatedProject string
	row := s.db.QueryRow(`SELECT count(*),COALESCE(min(project_id),'') FROM (
		SELECT project_id FROM missions
		UNION SELECT project_id FROM sessions WHERE project_id IS NOT NULL
		UNION SELECT project_id FROM findings
		UNION SELECT project_id FROM knowledge
		UNION SELECT project_id FROM artifact_manifest
	)`)
	if err := row.Scan(&projectCount, &isolatedProject); err != nil {
		return nil, err
	}
	if projectCount != 1 || isolatedProject != projectID {
		return nil, errors.New("reconcile requires an isolated project database")
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE m.project_id=?`, projectID).Scan(&projectTasks); err != nil {
		return nil, err
	}
	counts := map[string]int{}
	rows, err := s.db.Query(`SELECT t.state,count(*) FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE m.project_id=? GROUP BY t.state`, projectID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var state string
		var count int
		if err := rows.Scan(&state, &count); err != nil {
			rows.Close()
			return nil, err
		}
		counts[state] = count
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var mode, generation string
	if err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key='generation'`).Scan(&generation); err != nil {
		return nil, err
	}
	var pending, pendingNative, submitted, deliveredUnknown, unknown, unknownNative, reconciledUnknown int
	if err := s.db.QueryRow(`SELECT count(*),count(CASE WHEN kind='TASK_DIRECTIVE' THEN 1 END)
		FROM outbox WHERE state='PENDING'`).Scan(&pending, &pendingNative); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE' AND state='SUBMITTED_UNKNOWN'`).Scan(&submitted); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM outbox WHERE kind='TASK_DIRECTIVE' AND state='DELIVERED_UNKNOWN'`).Scan(&deliveredUnknown); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT count(*),count(CASE WHEN kind='TASK_DIRECTIVE' THEN 1 END)
		FROM outbox WHERE state='UNKNOWN'`).Scan(&unknown, &unknownNative); err != nil {
		return nil, err
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM outbox WHERE state='RECONCILED_UNKNOWN'`).Scan(&reconciledUnknown); err != nil {
		return nil, err
	}
	unknownItems, err := s.UnknownOutbox()
	if err != nil {
		return nil, err
	}
	unresolvedDirectives, err := s.unresolvedNativeDirectiveItems()
	if err != nil {
		return nil, err
	}
	definiteFailureCount, definiteFailures, err := s.definiteNativeDirectiveFailures()
	if err != nil {
		return nil, err
	}
	var unresolvedProvisionCount int
	if err := s.db.QueryRow(`SELECT count(*) FROM native_worker_provisions
		WHERE project_id=? AND state IN ('PENDING','UNKNOWN')`, projectID).Scan(&unresolvedProvisionCount); err != nil {
		return nil, err
	}
	unresolvedProvisions, err := s.unresolvedNativeProvisionItems(projectID)
	if err != nil {
		return nil, err
	}
	unresolvedGoalCount, unresolvedGoals, err := s.unresolvedNativeGoalItems(projectID)
	if err != nil {
		return nil, err
	}
	effectContext, cancelEffectRead := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelEffectRead()
	unresolvedInterruptCount, unresolvedInterrupts, err := s.unresolvedNativeInterruptItems(effectContext, projectID)
	if err != nil {
		return nil, err
	}
	unresolvedRetirementCount, unresolvedRetirements, err := s.unresolvedWriterRetirementItems(effectContext, projectID)
	if err != nil {
		return nil, err
	}
	reconciledUnknownItems, err := s.ReconciledUnknownOutbox()
	if err != nil {
		return nil, err
	}
	restorePending, restoredAssignments, err := readRestoreCustody(s.db)
	if err != nil {
		return nil, err
	}
	orphans, orphanBytes, orphanTruncated, err := s.findOrphanArtifactsBounded(artifactRoot, 100, 1<<20)
	if err != nil {
		return nil, err
	}
	action := "NO_ACTIONABLE_EXTERNAL_EFFECTS"
	if unknownNative > 0 || deliveredUnknown > 0 || submitted > 0 || pendingNative > 0 ||
		unresolvedProvisionCount > 0 || unresolvedGoalCount > 0 || unresolvedInterruptCount > 0 || unresolvedRetirementCount > 0 ||
		restoredAssignments > 0 || len(orphans) > 0 {
		action = "MANUAL_RECONCILE_REQUIRED"
	} else if definiteFailureCount > 0 {
		action = "REVIEW_DEFINITE_NATIVE_DISPATCH_FAILURE"
	}
	return map[string]any{
		"project_id":                         projectID,
		"read_only":                          true,
		"dispatch_mode":                      mode,
		"generation":                         generation,
		"restore_pending":                    restorePending,
		"restored_active_assignments":        restoredAssignments,
		"task_count":                         projectTasks,
		"task_states":                        counts,
		"pending_outbox":                     pending,
		"pending_native_directives":          pendingNative,
		"submitted_unconfirmed_directives":   submitted,
		"delivered_unknown_directives":       deliveredUnknown,
		"unknown_outbox":                     unknown,
		"unknown_native_directives":          unknownNative,
		"unknown_outbox_items":               unknownItems,
		"unresolved_native_directive_items":  unresolvedDirectives,
		"definite_native_dispatch_failures":  definiteFailureCount,
		"definite_native_dispatch_items":     definiteFailures,
		"unresolved_worker_provisions":       unresolvedProvisionCount,
		"unresolved_worker_provision_items":  unresolvedProvisions,
		"unresolved_native_goal_edits":       unresolvedGoalCount,
		"unresolved_native_goal_edit_items":  unresolvedGoals,
		"unresolved_native_interrupts":       unresolvedInterruptCount,
		"unresolved_native_interrupt_items":  unresolvedInterrupts,
		"unresolved_writer_retirements":      unresolvedRetirementCount,
		"unresolved_writer_retirement_items": unresolvedRetirements,
		"reconciled_unknown_outbox":          reconciledUnknown,
		"reconciled_unknown_outbox_items":    reconciledUnknownItems,
		"orphan_artifacts":                   orphans,
		"orphan_artifact_bytes":              orphanBytes,
		"orphan_artifacts_truncated":         orphanTruncated,
		"action":                             action,
	}, nil
}

func (s *Store) unresolvedNativeDirectiveItems() ([]map[string]string, error) {
	rows, err := s.db.Query(`SELECT id,state,created_at FROM outbox WHERE kind='TASK_DIRECTIVE'
		AND state IN ('PENDING','SUBMITTED_UNKNOWN','DELIVERED_UNKNOWN','UNKNOWN') ORDER BY created_at,id LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]string{}
	for rows.Next() {
		var id, state, createdAt string
		if err := rows.Scan(&id, &state, &createdAt); err != nil {
			return nil, err
		}
		items = append(items, map[string]string{"outbox_id": id, "state": state, "created_at": createdAt})
	}
	return items, rows.Err()
}

func (s *Store) RuntimeDispatchMode() (string, error) {
	var mode string
	err := s.db.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode)
	return mode, err
}

func (s *Store) findOrphanArtifactsBounded(root string, maxItems, maxBytes int) ([]string, int64, bool, error) {
	if root == "" {
		return []string{}, 0, false, nil
	}
	known := map[string]bool{}
	rows, err := s.db.Query(`SELECT relative_path FROM artifact_manifest`)
	if err != nil {
		return nil, 0, false, err
	}
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			rows.Close()
			return nil, 0, false, err
		}
		known[filepath.Clean(path)] = true
	}
	if err := rows.Close(); err != nil {
		return nil, 0, false, err
	}
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return []string{}, 0, false, nil
	}
	orphans := []string{}
	var bytes int64
	truncated := false
	err = filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if known[filepath.Clean(rel)] {
			return nil
		}
		if len(orphans) >= maxItems || bytes+info.Size() > int64(maxBytes) {
			truncated = true
			return filepath.SkipDir
		}
		orphans = append(orphans, filepath.Clean(rel))
		bytes += info.Size()
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipDir) {
		return nil, 0, false, err
	}
	return orphans, bytes, truncated, nil
}

func (s *Store) UnknownOutbox() ([]map[string]any, error) {
	rows, err := s.db.Query(`SELECT id,kind,created_at FROM outbox WHERE state='UNKNOWN' ORDER BY created_at LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, kind, createdAt string
		if err := rows.Scan(&id, &kind, &createdAt); err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"outbox_id": id, "kind": kind, "created_at": createdAt, "disposition": "UNKNOWN_REQUIRES_RECONCILIATION"})
	}
	return items, rows.Err()
}

func (s *Store) ReconciledUnknownOutbox() ([]map[string]any, error) {
	rows, err := s.db.Query(`SELECT id,kind,created_at FROM outbox WHERE state='RECONCILED_UNKNOWN' ORDER BY created_at LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id, kind, createdAt string
		if err := rows.Scan(&id, &kind, &createdAt); err != nil {
			return nil, err
		}
		items = append(items, map[string]any{"outbox_id": id, "kind": kind, "created_at": createdAt, "disposition": "RECONCILED_UNKNOWN_UNPROVEN"})
	}
	return items, rows.Err()
}

func (s *Store) findOrphanArtifacts(root string) ([]string, error) {
	if root == "" {
		return []string{}, nil
	}
	known := map[string]bool{}
	rows, err := s.db.Query(`SELECT relative_path FROM artifact_manifest`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			rows.Close()
			return nil, err
		}
		known[filepath.Clean(path)] = true
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	orphans := []string{}
	if _, err := os.Stat(root); errors.Is(err, os.ErrNotExist) {
		return orphans, nil
	}
	err = filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !known[filepath.Clean(rel)] {
			orphans = append(orphans, filepath.Clean(rel))
		}
		return nil
	})
	return orphans, err
}

func (s *Store) Backup(destination string) error {
	return s.BackupWithArtifacts(destination, "")
}

func (s *Store) BackupWithArtifacts(destination, artifactRoot string) error {
	if err := validateNewDatabasePath(destination); err != nil {
		return err
	}
	if _, err := s.db.Exec(`VACUUM INTO ?`, destination); err != nil {
		return err
	}
	if artifactRoot != "" {
		if err := copyTree(artifactRoot, destination+".artifacts"); err != nil {
			return err
		}
	}
	return verifyDatabaseIntegrity(destination)
}

func Restore(source, destination string) error {
	return RestoreWithArtifacts(source, destination, "")
}

func RestoreWithArtifacts(source, destination, artifactRoot string) error {
	if _, err := os.Stat(source); err != nil {
		return err
	}
	if err := validateNewDatabasePath(destination); err != nil {
		return err
	}
	if err := requireNoRestoreSidecars(destination); err != nil {
		return err
	}
	db, err := openDatabase(source, "mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err = db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("source integrity check failed: %s", integrity)
	}
	if err = validateApplicationSchema(db); err != nil {
		return err
	}
	if err = verifyNativeReviewArtifacts(db); err != nil {
		return err
	}
	if err = verifyDirectoryDeliverables(db); err != nil {
		return err
	}
	stageRoot, err := os.MkdirTemp(filepath.Dir(destination), ".agent-harness-restore-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stageRoot)
	stagedPath := filepath.Join(stageRoot, "paused.db")
	if _, err = db.Exec(`VACUUM INTO ?`, stagedPath); err != nil {
		return err
	}
	staged, err := openDatabase(stagedPath, "_pragma=busy_timeout(2000)&_pragma=synchronous(FULL)")
	if err != nil {
		return err
	}
	defer staged.Close()
	if err = markRestoredPaused(staged); err != nil {
		return err
	}
	var journalMode string
	if err = staged.QueryRow(`PRAGMA journal_mode=DELETE`).Scan(&journalMode); err != nil {
		return err
	}
	if journalMode != "delete" {
		return errors.New("restored database could not be finalized as a single file")
	}
	if err = staged.Close(); err != nil {
		return err
	}
	if artifactRoot != "" && fileExists(source+".artifacts") {
		if err = copyTree(source+".artifacts", artifactRoot); err != nil {
			return err
		}
	}
	if err = verifyDatabaseIntegrity(stagedPath); err != nil {
		return err
	}
	if err = verifyArtifactManifests(stagedPath, artifactRoot); err != nil {
		return err
	}
	if err := requireNoRestoreSidecars(destination); err != nil {
		return err
	}
	return publishRestoredDatabase(stagedPath, destination)
}

func requireNoRestoreSidecars(destination string) error {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if _, err := os.Lstat(destination + suffix); err == nil {
			return fmt.Errorf("restore destination has an existing SQLite sidecar: %s", suffix)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func validateNewDatabasePath(path string) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("database path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err = os.Stat(abs); err == nil {
		return errors.New("destination already exists")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return err
	}
	return nil
}

func verifyDatabaseIntegrity(path string) error {
	db, err := openDatabase(path, "mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var integrity string
	if err = db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("database integrity check failed: %s", integrity)
	}
	if err := validateApplicationSchema(db); err != nil {
		return err
	}
	if err := verifyNativeReviewArtifacts(db); err != nil {
		return err
	}
	return verifyDirectoryDeliverables(db)
}

func markRestoredPaused(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	generation, err := readDispatchGeneration(tx)
	if err != nil {
		return err
	}
	if generation == math.MaxInt {
		return errors.New("runtime dispatch generation is exhausted")
	}
	if _, err := tx.Exec(`UPDATE runtime_state SET value='PAUSED' WHERE key='dispatch_mode'`); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE runtime_state SET value=? WHERE key='generation'`, fmt.Sprint(generation+1)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE outbox SET state='UNKNOWN' WHERE state='PENDING'`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO runtime_state(key,value) VALUES('restore_pending','1')
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO runtime_state(key,value) VALUES('governance_epoch',lower(hex(randomblob(16))))
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`); err != nil {
		return err
	}
	var mode string
	var pending bool
	if err := tx.QueryRow(`SELECT (SELECT value FROM runtime_state WHERE key='dispatch_mode'),
		EXISTS(SELECT 1 FROM outbox WHERE state='PENDING')`).Scan(&mode, &pending); err != nil {
		return err
	}
	pausedGeneration, err := readDispatchGeneration(tx)
	if err != nil {
		return err
	}
	restorePending, _, err := readRestoreCustody(tx)
	if err != nil {
		return err
	}
	if mode != "PAUSED" || pending || pausedGeneration != generation+1 || !restorePending {
		return errors.New("restored database did not retain the pause fence")
	}
	return tx.Commit()
}

func copyTree(source, destination string) error {
	if _, err := os.Stat(destination); err == nil {
		return errors.New("artifact destination already exists")
	}
	if err := os.MkdirAll(destination, 0700); err != nil {
		return err
	}
	var total int64
	return filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !info.Mode().IsRegular() {
			return errors.New("non-regular artifact is not supported")
		}
		if info.Size() > MaxArtifactBytes || total+info.Size() > MaxArtifactCopyBytes {
			return errors.New("artifact copy exceeds bounded quota")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		total += int64(len(data))
		return os.WriteFile(target, data, 0600)
	})
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func verifyArtifactManifests(dbPath, artifactRoot string) error {
	db, err := openDatabase(dbPath, "mode=ro")
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT relative_path,sha256,size FROM artifact_manifest`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var relative, expected string
		var size int64
		if err = rows.Scan(&relative, &expected, &size); err != nil {
			return err
		}
		if artifactRoot == "" {
			return errors.New("artifact root required for manifest verification")
		}
		path := filepath.Join(artifactRoot, relative)
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if int64(len(data)) != size || fmt.Sprintf("%x", sha256.Sum256(data)) != expected {
			return fmt.Errorf("artifact hash mismatch: %s", relative)
		}
	}
	return rows.Err()
}

func validateApplicationSchema(db *sql.DB) error {
	var version string
	if err := db.QueryRow(`SELECT value FROM schema_meta WHERE key='application_schema'`).Scan(&version); err != nil {
		return errors.New("application schema marker is missing")
	}
	if version != "1" {
		return fmt.Errorf("unsupported application schema version: %s", version)
	}
	for _, table := range []string{"missions", "sessions", "tasks", "assignments", "checkpoints", "evidence", "findings", "knowledge", "events", "outbox", "observations", "idempotency", "runtime_state", "artifact_manifest"} {
		var count int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&count); err != nil || count != 1 {
			return fmt.Errorf("required application table missing: %s", table)
		}
	}
	var runtimeRows int
	if err := db.QueryRow(`SELECT count(*) FROM runtime_state WHERE key IN ('dispatch_mode','generation')`).Scan(&runtimeRows); err != nil || runtimeRows != 2 {
		return errors.New("required runtime state rows missing")
	}
	return nil
}

func ensureDispatchEnabled(tx *sql.Tx) error {
	var mode string
	if err := tx.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode); err != nil {
		return errors.New("dispatch state unavailable")
	}
	if mode != "ENABLED" {
		return errors.New("dispatch is paused pending restore reconciliation")
	}
	return nil
}

// PauseDispatch fences new claims and preserves any not-yet-submitted
// directives as unknown external effects for explicit reconciliation.
func (s *Store) PauseDispatch() error {
	return s.SetDispatchModeWithManifest("PAUSED", nil)
}

// WithDispatchLock serializes a bounded external delivery with pause and
// activation transitions. Callers must keep the callback finite.
func (s *Store) WithDispatchLock(fn func() error) error {
	return withDispatchProjectionLock(s.path, fn)
}

// SetDispatchModeWithManifest serializes a dispatch transition across
// processes and protects the manifest projection through commit. The callback
// returns a restoration function for commit/write failure recovery.
func (s *Store) SetDispatchModeWithManifest(mode string, writeManifest func() (func() error, error)) error {
	if mode != "PAUSED" && mode != "ACTIVE" {
		return errors.New("invalid dispatch mode")
	}
	return withDispatchProjectionLock(s.path, func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(`UPDATE runtime_state SET value=value WHERE key='dispatch_mode'`); err != nil {
			return err
		}
		var current string
		if err := tx.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&current); err != nil {
			return err
		}
		if mode == "ACTIVE" && current != "ENABLED" {
			return errors.New("activation blocked: runtime dispatch is not enabled")
		}
		if mode == "PAUSED" && current != "PAUSED" {
			if _, err := tx.Exec(`UPDATE runtime_state SET value='PAUSED' WHERE key='dispatch_mode'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE runtime_state SET value=CAST(value AS INTEGER)+1 WHERE key='generation'`); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE outbox SET state='UNKNOWN' WHERE state='PENDING'`); err != nil {
				return err
			}
		}
		var restore func() error
		if writeManifest != nil {
			var writeErr error
			restore, writeErr = writeManifest()
			if writeErr != nil {
				if restore != nil {
					if restoreErr := restore(); restoreErr != nil {
						return fmt.Errorf("manifest write failed: %w; restoration failed: %v", writeErr, restoreErr)
					}
				}
				return writeErr
			}
		}
		if err := tx.Commit(); err != nil {
			if restore != nil {
				if restoreErr := restore(); restoreErr != nil {
					return fmt.Errorf("dispatch commit failed: %w; manifest restoration failed: %v", err, restoreErr)
				}
			}
			return err
		}
		return nil
	})
}

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		return err
	}
	if _, err := s.db.Exec(`BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = s.db.Exec(`ROLLBACK`)
		}
	}()
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS missions (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, objective TEXT NOT NULL, authority TEXT NOT NULL, policy_version INTEGER NOT NULL, status TEXT NOT NULL, version INTEGER NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY, project_id TEXT, status TEXT NOT NULL, role TEXT NOT NULL DEFAULT 'coordinator', created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS tasks (id TEXT PRIMARY KEY, mission_id TEXT NOT NULL REFERENCES missions(id), objective TEXT NOT NULL, state TEXT NOT NULL, version INTEGER NOT NULL, generation INTEGER NOT NULL DEFAULT 0, required_gate TEXT NOT NULL, required_role TEXT NOT NULL DEFAULT 'coordinator', created_at TEXT NOT NULL, native_required INTEGER NOT NULL DEFAULT 0 CHECK(native_required IN (0,1)));
CREATE TABLE IF NOT EXISTS workstreams (id TEXT PRIMARY KEY, mission_id TEXT NOT NULL REFERENCES missions(id), name TEXT NOT NULL, name_key TEXT NOT NULL, objective TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(mission_id,name_key), UNIQUE(id,mission_id));
CREATE TABLE IF NOT EXISTS workspaces (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id), workstream_id TEXT,
  strategy TEXT NOT NULL, repository TEXT NOT NULL, directory TEXT NOT NULL UNIQUE, base_revision TEXT NOT NULL,
  request_id TEXT NOT NULL,
  admin_id TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
  cleanup_attempts INTEGER NOT NULL DEFAULT 0, retry_at TEXT NOT NULL DEFAULT '',
  version INTEGER NOT NULL, reason TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
  FOREIGN KEY(workstream_id,mission_id) REFERENCES workstreams(id,mission_id),
  UNIQUE(project_id,request_id)
);
CREATE INDEX IF NOT EXISTS workspaces_by_project ON workspaces(project_id,created_at,id);
CREATE TABLE IF NOT EXISTS workspace_directory_deliverables (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id),
  evidence_id TEXT NOT NULL REFERENCES evidence(id),
  sha256 TEXT NOT NULL, body BLOB NOT NULL, recorded_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS coordinator_worktree_requests (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id), request_id TEXT NOT NULL,
  workspace_id TEXT NOT NULL UNIQUE REFERENCES workspaces(id), PRIMARY KEY(project_id,mission_id,request_id)
);
CREATE TABLE IF NOT EXISTS workspace_retention_pins (workspace_id TEXT PRIMARY KEY NOT NULL REFERENCES workspaces(id));
CREATE TRIGGER IF NOT EXISTS workspace_retention_cleanup_fence BEFORE UPDATE OF state ON workspaces
WHEN NEW.state IN ('CLEANUP_PENDING','REMOVED') AND EXISTS(SELECT 1 FROM workspace_retention_pins WHERE workspace_id=OLD.id)
BEGIN SELECT RAISE(ABORT,'workspace is pinned for retention'); END;
CREATE TABLE IF NOT EXISTS integration_candidates (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id), request_id TEXT NOT NULL,
  target_ref TEXT NOT NULL, target_revision TEXT NOT NULL, left_workspace TEXT NOT NULL REFERENCES workspaces(id),
  right_workspace TEXT NOT NULL REFERENCES workspaces(id), left_revision TEXT NOT NULL, right_revision TEXT NOT NULL,
  candidate_revision TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('PENDING','READY','CONFLICT','REJECTED','VERIFIED','PROMOTING','PROMOTED','STALE','ABANDONED')),
  evidence TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, UNIQUE(project_id,request_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS one_open_integration_promotion ON integration_candidates(project_id,target_ref COLLATE NOCASE) WHERE state='PROMOTING';
CREATE TABLE IF NOT EXISTS integration_acceptances (
  candidate_id TEXT PRIMARY KEY REFERENCES integration_candidates(id),
  left_evidence TEXT NOT NULL REFERENCES evidence(id), right_evidence TEXT NOT NULL REFERENCES evidence(id),
  verification_evidence TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS integration_acceptances_by_right_evidence ON integration_acceptances(right_evidence);
CREATE TABLE IF NOT EXISTS integration_check_evidence (
  candidate_id TEXT PRIMARY KEY REFERENCES integration_candidates(id), id TEXT NOT NULL UNIQUE,
  candidate_revision TEXT NOT NULL, recipe_sha256 TEXT NOT NULL, executable_sha256 TEXT NOT NULL,
  exit_code INTEGER NOT NULL, duration_ms INTEGER NOT NULL, recorded_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS integration_check_leases (
  candidate_id TEXT PRIMARY KEY REFERENCES integration_candidates(id),
  operation_id TEXT NOT NULL UNIQUE, recipe_sha256 TEXT NOT NULL, snapshot_path TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS workspace_candidates (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id), revision TEXT NOT NULL, git_ref TEXT NOT NULL UNIQUE,
  state TEXT NOT NULL CHECK(state IN ('PENDING','PRESERVED')), created_at TEXT NOT NULL, verified_at TEXT
);
CREATE TABLE IF NOT EXISTS workspace_artifact_captures (
  workspace_id TEXT PRIMARY KEY REFERENCES workspace_candidates(workspace_id),
  task_id TEXT NOT NULL REFERENCES tasks(id), assignment_id TEXT NOT NULL REFERENCES assignments(id), generation INTEGER NOT NULL,
  task_version INTEGER NOT NULL, path TEXT NOT NULL, sha256 TEXT NOT NULL,
  UNIQUE(assignment_id,generation)
);
CREATE UNIQUE INDEX IF NOT EXISTS task_workstream_scope ON tasks(id,mission_id);
CREATE TABLE IF NOT EXISTS task_workstreams (task_id TEXT PRIMARY KEY NOT NULL, mission_id TEXT NOT NULL, workstream_id TEXT NOT NULL, FOREIGN KEY(task_id,mission_id) REFERENCES tasks(id,mission_id), FOREIGN KEY(workstream_id,mission_id) REFERENCES workstreams(id,mission_id));
CREATE INDEX IF NOT EXISTS task_workstreams_workstream ON task_workstreams(workstream_id,mission_id);
CREATE TABLE IF NOT EXISTS workstream_holds (workstream_id TEXT PRIMARY KEY NOT NULL REFERENCES workstreams(id), held INTEGER NOT NULL CHECK(held IN (0,1)), version INTEGER NOT NULL CHECK(version>0));
CREATE TABLE IF NOT EXISTS team_definitions (
  project_id TEXT NOT NULL, name TEXT NOT NULL, version INTEGER NOT NULL CHECK(version>0), definition TEXT NOT NULL,
  PRIMARY KEY(project_id,name,version));
CREATE TABLE IF NOT EXISTS team_instances (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id),
  name TEXT NOT NULL, definition_name TEXT NOT NULL, definition_version INTEGER NOT NULL,
  workstream_id TEXT, request_id TEXT NOT NULL, input TEXT NOT NULL,
  UNIQUE(mission_id,request_id), FOREIGN KEY(project_id,definition_name,definition_version) REFERENCES team_definitions(project_id,name,version),
  FOREIGN KEY(workstream_id,mission_id) REFERENCES workstreams(id,mission_id));
CREATE TABLE IF NOT EXISTS team_stage_tasks (
  team_id TEXT NOT NULL REFERENCES team_instances(id), stage_id TEXT NOT NULL, task_id TEXT NOT NULL UNIQUE REFERENCES tasks(id),
  PRIMARY KEY(team_id,stage_id));
CREATE TABLE IF NOT EXISTS agent_definitions (
  project_id TEXT NOT NULL, name TEXT NOT NULL, version INTEGER NOT NULL CHECK(version>0),
  description TEXT NOT NULL, instructions TEXT NOT NULL,
  role TEXT NOT NULL CHECK(role IN ('implementation','reviewer')),
  PRIMARY KEY(project_id,name,version));
CREATE TABLE IF NOT EXISTS team_lifecycle (
  team_id TEXT PRIMARY KEY NOT NULL REFERENCES team_instances(id),
  state TEXT NOT NULL CHECK(state IN ('ACTIVE','PAUSED','RETIRED')),
  version INTEGER NOT NULL CHECK(version>0));
CREATE TABLE IF NOT EXISTS task_dependencies (task_id TEXT NOT NULL REFERENCES tasks(id), prerequisite_id TEXT NOT NULL REFERENCES tasks(id), PRIMARY KEY(task_id,prerequisite_id), CHECK(task_id<>prerequisite_id));
CREATE INDEX IF NOT EXISTS task_dependencies_prerequisite ON task_dependencies(prerequisite_id,task_id);
CREATE TABLE IF NOT EXISTS task_blockers (task_id TEXT NOT NULL REFERENCES tasks(id), blocked_version INTEGER NOT NULL, previous_state TEXT NOT NULL, cause TEXT NOT NULL, detail TEXT NOT NULL, unblock_condition TEXT NOT NULL, opened_at TEXT NOT NULL, resolved_at TEXT, resolution TEXT, PRIMARY KEY(task_id,blocked_version));
CREATE UNIQUE INDEX IF NOT EXISTS one_open_task_blocker ON task_blockers(task_id) WHERE resolved_at IS NULL;
CREATE TABLE IF NOT EXISTS native_worker_provisions (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id), grant_version INTEGER NOT NULL, coordinator_session_id TEXT NOT NULL, request_id TEXT NOT NULL, role TEXT NOT NULL, state TEXT NOT NULL CHECK(state IN ('PENDING','OBSERVED','UNKNOWN','FAILED_DEFINITE','RECONCILED_UNKNOWN')), native_session_id TEXT, created_at TEXT NOT NULL, finished_at TEXT, UNIQUE(project_id,mission_id,request_id));
CREATE UNIQUE INDEX IF NOT EXISTS one_native_worker_provision_identity ON native_worker_provisions(native_session_id) WHERE native_session_id IS NOT NULL;
CREATE TABLE IF NOT EXISTS fresh_writer_contexts (
  reservation_id TEXT PRIMARY KEY REFERENCES native_worker_provisions(id),
  generation INTEGER NOT NULL CHECK(generation>0), manifest TEXT NOT NULL, digest TEXT NOT NULL,
  outbox_id TEXT UNIQUE REFERENCES outbox(id), settled_turn_id TEXT
);
CREATE TABLE IF NOT EXISTS task_profile_pins (
  task_id TEXT PRIMARY KEY NOT NULL REFERENCES tasks(id), project_id TEXT NOT NULL,
  name TEXT NOT NULL, version INTEGER NOT NULL,
  FOREIGN KEY(project_id,name,version) REFERENCES agent_definitions(project_id,name,version));
CREATE TABLE IF NOT EXISTS capture_repairs (
  source_workspace_id TEXT PRIMARY KEY REFERENCES workspace_artifact_captures(workspace_id),
  evidence_id TEXT NOT NULL UNIQUE REFERENCES native_review_artifacts(evidence_id),
  task_id TEXT NOT NULL UNIQUE REFERENCES tasks(id),
  finding_id TEXT NOT NULL UNIQUE REFERENCES findings(id),
  request TEXT NOT NULL, context TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS capture_repair_closeouts (
  task_id TEXT PRIMARY KEY REFERENCES capture_repairs(task_id),
  source_task_id TEXT NOT NULL UNIQUE REFERENCES tasks(id),
  review_task_id TEXT NOT NULL UNIQUE REFERENCES tasks(id),
  request TEXT NOT NULL, response TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS workspace_native_reviewers (
  reservation_id TEXT PRIMARY KEY REFERENCES native_worker_provisions(id),
  workspace_id TEXT NOT NULL REFERENCES workspaces(id), task_id TEXT NOT NULL REFERENCES tasks(id),
  requested_version INTEGER NOT NULL, task_version INTEGER NOT NULL, assignment_id TEXT UNIQUE REFERENCES assignments(id),
  socket_path TEXT NOT NULL, profile_path TEXT NOT NULL, archived INTEGER NOT NULL DEFAULT 0 CHECK(archived IN (0,1)));
CREATE INDEX IF NOT EXISTS snapshot_reviewer_task ON workspace_native_reviewers(task_id);
CREATE INDEX IF NOT EXISTS snapshot_reviewer_workspace ON workspace_native_reviewers(workspace_id);
CREATE TABLE IF NOT EXISTS snapshot_reviewer_archive_attempts (
  reservation_id TEXT PRIMARY KEY REFERENCES workspace_native_reviewers(reservation_id), requested_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS snapshot_reviewer_goal_checkpoints (
  reservation_id TEXT PRIMARY KEY REFERENCES workspace_native_reviewers(reservation_id),
  thread_id TEXT NOT NULL UNIQUE, attempted_at TEXT);
CREATE TABLE IF NOT EXISTS coordinator_capture_snapshot_requests (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id), request_id TEXT NOT NULL,
  source_workspace_id TEXT NOT NULL REFERENCES workspace_artifact_captures(workspace_id),
  review_task_id TEXT NOT NULL REFERENCES tasks(id),
  workspace_id TEXT NOT NULL UNIQUE REFERENCES workspaces(id),
  PRIMARY KEY(project_id,mission_id,request_id));
CREATE TABLE IF NOT EXISTS workspace_native_writers (
  workspace_id TEXT PRIMARY KEY REFERENCES workspaces(id), reservation_id TEXT NOT NULL UNIQUE REFERENCES native_worker_provisions(id),
  task_id TEXT NOT NULL REFERENCES tasks(id), requested_version INTEGER NOT NULL, task_version INTEGER NOT NULL,
  assignment_id TEXT UNIQUE REFERENCES assignments(id)
);
CREATE TABLE IF NOT EXISTS workspace_writer_runtime_routes (
  reservation_id TEXT PRIMARY KEY REFERENCES workspace_native_writers(reservation_id), socket_path TEXT NOT NULL, profile_path TEXT NOT NULL,
  provision_grant_version INTEGER NOT NULL, provision_coordinator_session_id TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS workspace_cleanup_passes (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL, coordinator_session_id TEXT NOT NULL, grant_version INTEGER NOT NULL,
  request_id TEXT NOT NULL, item_limit INTEGER NOT NULL CHECK(item_limit BETWEEN 1 AND 4), after_workspace_id TEXT NOT NULL,
  items TEXT NOT NULL, truncated INTEGER NOT NULL, PRIMARY KEY(project_id,mission_id,request_id)
);
CREATE TABLE IF NOT EXISTS mission_dispatch_batches (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id), request_id TEXT NOT NULL,
  coordinator_session_id TEXT NOT NULL, grant_version INTEGER NOT NULL, nonce TEXT NOT NULL UNIQUE,
  slot_limit INTEGER NOT NULL, results TEXT NOT NULL, stop_reason TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL, PRIMARY KEY(project_id,mission_id,request_id)
);
CREATE TABLE IF NOT EXISTS writable_worker_fences (project_id TEXT PRIMARY KEY, reservation_id TEXT NOT NULL UNIQUE REFERENCES native_worker_provisions(id));
CREATE TABLE IF NOT EXISTS writable_worker_retirements (reservation_id TEXT PRIMARY KEY REFERENCES native_worker_provisions(id), requested_at TEXT NOT NULL, finished_at TEXT);
CREATE TABLE IF NOT EXISTS worker_dispatch_holds (reservation_id TEXT PRIMARY KEY NOT NULL REFERENCES native_worker_provisions(id), held INTEGER NOT NULL CHECK(held IN (0,1)), version INTEGER NOT NULL CHECK(version>0), updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS native_turn_interrupts (
  project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id), request_id TEXT NOT NULL,
  session_id TEXT NOT NULL, turn_id TEXT NOT NULL, response TEXT NOT NULL, created_at TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'PENDING' CHECK(state IN ('PENDING','OBSERVED','UNKNOWN','MISMATCH')),
  disposition TEXT, permit_retry INTEGER NOT NULL DEFAULT 0 CHECK(permit_retry IN (0,1)),
  PRIMARY KEY(project_id,mission_id,request_id));
CREATE UNIQUE INDEX IF NOT EXISTS one_native_turn_interrupt ON native_turn_interrupts(session_id,turn_id) WHERE permit_retry=0;
CREATE INDEX IF NOT EXISTS native_turn_interrupt_worker ON native_turn_interrupts(project_id,session_id) WHERE permit_retry=0 AND disposition IS NULL;
CREATE TABLE IF NOT EXISTS assignments (id TEXT PRIMARY KEY, task_id TEXT NOT NULL REFERENCES tasks(id), session_id TEXT NOT NULL, generation INTEGER NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(task_id, generation));
CREATE INDEX IF NOT EXISTS live_assignment_by_session ON assignments(session_id,created_at DESC,id DESC) WHERE state IN ('CLAIMED','ACTIVE','HANDOFF');
CREATE TABLE IF NOT EXISTS assignment_writers (assignment_id TEXT PRIMARY KEY REFERENCES assignments(id), task_id TEXT NOT NULL, generation INTEGER NOT NULL, session_id TEXT NOT NULL, runtime_id TEXT NOT NULL, process_id INTEGER NOT NULL, process_started_at TEXT NOT NULL, state TEXT NOT NULL, last_seen_at TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS checkpoints (id TEXT PRIMARY KEY, task_id TEXT NOT NULL, assignment_id TEXT NOT NULL, generation INTEGER NOT NULL, payload TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS evidence (id TEXT PRIMARY KEY, task_id TEXT NOT NULL, assignment_id TEXT NOT NULL, generation INTEGER NOT NULL, kind TEXT NOT NULL, assurance TEXT NOT NULL, outcome TEXT NOT NULL, digest TEXT NOT NULL, created_at TEXT NOT NULL, source TEXT NOT NULL DEFAULT 'LEGACY' CHECK(source IN ('LEGACY','WORKER','LOCAL')));
CREATE TABLE IF NOT EXISTS committed_artifact_policies (task_id TEXT PRIMARY KEY NOT NULL REFERENCES tasks(id), repo_path TEXT NOT NULL, expected_sha256 TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS evidence_assignment_scope ON evidence(task_id,generation,assignment_id,id);
CREATE TABLE IF NOT EXISTS committed_artifact_verifications (task_id TEXT PRIMARY KEY NOT NULL REFERENCES committed_artifact_policies(task_id), evidence_id TEXT NOT NULL UNIQUE REFERENCES evidence(id), revision TEXT NOT NULL, blob_sha256 TEXT NOT NULL, blob_size INTEGER NOT NULL, verified_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS committed_artifact_continuations (task_id TEXT PRIMARY KEY REFERENCES committed_artifact_verifications(task_id),
  evidence_id TEXT NOT NULL REFERENCES evidence(id), coordinator_session_id TEXT NOT NULL, grant_version INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS findings (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, task_id TEXT, source_revision TEXT NOT NULL, invariant TEXT NOT NULL, impact TEXT NOT NULL, confidence TEXT NOT NULL, status TEXT NOT NULL, disposition TEXT, evidence TEXT, version INTEGER NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS knowledge (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, kind TEXT NOT NULL, scope TEXT NOT NULL, source TEXT NOT NULL, confidence TEXT NOT NULL, proposition TEXT NOT NULL, status TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT OR IGNORE INTO schema_meta(key,value) VALUES('application_schema','1');
CREATE TABLE IF NOT EXISTS runtime_state (key TEXT PRIMARY KEY, value TEXT NOT NULL);
INSERT OR IGNORE INTO runtime_state(key,value) VALUES('dispatch_mode','ENABLED');
INSERT OR IGNORE INTO runtime_state(key,value) VALUES('generation','1');
CREATE TABLE IF NOT EXISTS artifact_manifest (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, task_id TEXT, relative_path TEXT NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL, created_at TEXT NOT NULL, UNIQUE(project_id,relative_path));
CREATE TABLE IF NOT EXISTS native_approval_audit (
 request_key TEXT NOT NULL, revision INTEGER NOT NULL CHECK(revision>0), project_id TEXT NOT NULL, mission_id TEXT NOT NULL REFERENCES missions(id),
 task_id TEXT NOT NULL REFERENCES tasks(id), task_version INTEGER NOT NULL, assignment_id TEXT NOT NULL REFERENCES assignments(id), assignment_generation INTEGER NOT NULL,
 reservation_id TEXT NOT NULL REFERENCES native_worker_provisions(id), workspace_id TEXT NOT NULL REFERENCES workspaces(id), workspace_version INTEGER NOT NULL,
 grant_version INTEGER NOT NULL, dispatch_generation INTEGER NOT NULL, outbox_id TEXT NOT NULL REFERENCES outbox(id), thread_id TEXT NOT NULL, turn_id TEXT NOT NULL,
 request_id TEXT NOT NULL, item_id TEXT NOT NULL, approval_id TEXT NOT NULL, category TEXT NOT NULL, state TEXT NOT NULL,
 profile_name TEXT NOT NULL, profile_version INTEGER NOT NULL, manifest_digest TEXT NOT NULL, evidence_class TEXT NOT NULL CHECK(evidence_class='FIXTURE'),
 route_sha256 TEXT NOT NULL, payload_sha256 TEXT NOT NULL, envelope_sha256 TEXT NOT NULL, native_started_at_ms INTEGER NOT NULL, observed_at TEXT NOT NULL,
 PRIMARY KEY(request_key,revision)
);
CREATE INDEX IF NOT EXISTS native_approval_audit_mission ON native_approval_audit(project_id,mission_id,observed_at DESC,request_key,revision DESC);
CREATE TABLE IF NOT EXISTS events (id TEXT PRIMARY KEY, kind TEXT NOT NULL, task_id TEXT, assignment_id TEXT, generation INTEGER, payload TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS workspace_history_events ON events(
  CASE WHEN json_valid(payload) THEN coalesce(json_extract(payload,'$.workspace_id'),json_extract(payload,'$.result.workspace_id')) END,
  created_at DESC,id DESC)
WHERE kind IN ('WORKSPACE_TRANSITION','WORKSPACE_RESERVED','WORKSPACE_RETENTION_CHANGED');
CREATE INDEX IF NOT EXISTS task_acceptance_events ON events(task_id,generation,kind,assignment_id)
  WHERE kind='TASK_ACCEPTED' OR kind='REVIEW_ATTESTED';
CREATE TABLE IF NOT EXISTS outbox (id TEXT PRIMARY KEY, kind TEXT NOT NULL, payload TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS native_handoffs (
  outbox_id TEXT PRIMARY KEY REFERENCES outbox(id), payload_hash TEXT NOT NULL, response TEXT NOT NULL, created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS native_review_artifacts (
  evidence_id TEXT PRIMARY KEY REFERENCES evidence(id), outbox_id TEXT NOT NULL UNIQUE REFERENCES native_handoffs(outbox_id),
  sha256 TEXT NOT NULL, body TEXT NOT NULL CHECK(length(CAST(body AS BLOB)) BETWEEN 1 AND 16384)
);
CREATE TABLE IF NOT EXISTS review_continuations (
  evidence_id TEXT PRIMARY KEY REFERENCES evidence(id), task_id TEXT NOT NULL UNIQUE REFERENCES tasks(id),
  coordinator_session_id TEXT NOT NULL, grant_version INTEGER NOT NULL, request_id TEXT NOT NULL UNIQUE,
  capacity_limit INTEGER NOT NULL CHECK(capacity_limit BETWEEN 1 AND 4)
);
CREATE INDEX IF NOT EXISTS outbox_kind_state ON outbox(kind,state);
CREATE TABLE IF NOT EXISTS native_task_repairs ` + nativeTaskRepairColumns + `;
CREATE TABLE IF NOT EXISTS observations (id TEXT PRIMARY KEY, instance_id TEXT NOT NULL, dedupe_key TEXT NOT NULL, event_name TEXT NOT NULL, payload TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(instance_id,dedupe_key));
CREATE INDEX IF NOT EXISTS observations_project_recorded ON observations(
  CASE WHEN json_valid(payload) THEN json_extract(payload,'$.project_id') END, rtrim(created_at,'Z') DESC, id DESC);
CREATE TABLE IF NOT EXISTS idempotency (scope TEXT NOT NULL, request_id TEXT NOT NULL, payload_hash TEXT NOT NULL, response TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY(scope, request_id));
CREATE TABLE IF NOT EXISTS mission_dispatch_links (
  mission_id TEXT NOT NULL REFERENCES missions(id), request_id TEXT NOT NULL,
  assignment_id TEXT NOT NULL UNIQUE REFERENCES assignments(id), outbox_id TEXT NOT NULL UNIQUE REFERENCES outbox(id),
  PRIMARY KEY(mission_id,request_id));`)
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(governanceSchema); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DROP INDEX IF EXISTS one_live_assignment; CREATE UNIQUE INDEX one_live_assignment ON assignments(task_id) WHERE state IN ('CLAIMED','ACTIVE','HANDOFF');`); err != nil {
		return err
	}
	for _, column := range []struct{ table, name, definition string }{
		{"missions", "dispatch_epoch", "INTEGER NOT NULL DEFAULT 0 CHECK(dispatch_epoch>=0)"},
		{"sessions", "role", "TEXT NOT NULL DEFAULT 'coordinator'"},
		{"tasks", "required_role", "TEXT NOT NULL DEFAULT 'coordinator'"},
		{"tasks", "priority", "INTEGER NOT NULL DEFAULT 0"},
		{"tasks", "native_required", "INTEGER NOT NULL DEFAULT 0 CHECK(native_required IN (0,1))"},
		{"committed_artifact_policies", "open_ended_scope", "TEXT"},
		{"workspace_artifact_captures", "open_ended_measurement", "TEXT"},
		{"committed_artifact_continuations", "request_id", "TEXT"},
		{"committed_artifact_continuations", "capacity_limit", "INTEGER NOT NULL DEFAULT 0 CHECK(capacity_limit BETWEEN 0 AND 4)"},
		{"integration_acceptances", "right_repair_evidence", "TEXT REFERENCES evidence(id) CHECK(right_repair_evidence IS NULL OR (left_evidence=right_evidence AND right_repair_evidence<>left_evidence))"},
		{"coordinator_capture_snapshot_requests", "integration_candidate_id", "TEXT REFERENCES integration_candidates(id)"},
		{"mission_dispatch_batches", "artifact_evidence_id", "TEXT"},
		{"writable_worker_retirements", "runtime_socket", "TEXT"},
		{"writable_worker_retirements", "runtime_profile", "TEXT"},
		{"writable_worker_retirements", "repair_outbox_id", "TEXT REFERENCES outbox(id)"},
		{"writable_worker_retirements", "repair_turn_id", "TEXT"},
		{"writable_worker_retirements", "repair_attempt_id", "TEXT"},
		{"evidence", "source", "TEXT NOT NULL DEFAULT 'LEGACY' CHECK(source IN ('LEGACY','WORKER','LOCAL'))"},
		{"fresh_writer_contexts", "started_turn_id", "TEXT"},
		{"fresh_writer_contexts", "start_directive_digest", "TEXT"},
		{"fresh_writer_contexts", "observed_runtime", "TEXT"},
		{"agent_definitions", "runtime_requirements", "TEXT NOT NULL DEFAULT '{}'"},
		{"agent_definitions", "capabilities", "TEXT NOT NULL DEFAULT ''"},
		{"agent_definitions", "outputs", "TEXT NOT NULL DEFAULT ''"},
	} {
		var count int
		if err := s.db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, column.table, column.name).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := s.db.Exec(`ALTER TABLE ` + column.table + ` ADD COLUMN ` + column.name + ` ` + column.definition); err != nil {
				return err
			}
			if column.table == "committed_artifact_continuations" {
				if err := s.backfillArtifactContinuationRequests(); err != nil {
					return err
				}
			}
		}
	}
	if err := s.allowNativeRepairHistory(); err != nil {
		return err
	}
	if _, err := s.db.Exec(`COMMIT`); err != nil {
		return err
	}
	committed = true
	return nil
}

func (s *Store) Admit(m core.Mission, t core.Task) error {
	return s.admit(m, &t, nil)
}

func (s *Store) admit(m core.Mission, t *core.Task, policy *committedArtifactPolicy) error {
	if t.RequiredGate == CommittedArtifactGate && policy == nil {
		return errCommittedArtifactPolicyRequired
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := admitTask(tx, m, t, false); err != nil {
		return err
	}
	if policy != nil {
		if err := insertCommittedArtifactPolicy(tx, t.ID, *policy); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func admitTask(tx *sql.Tx, m core.Mission, t *core.Task, nativeRequired bool) error {
	if err := core.ValidateTask(*t); err != nil {
		return err
	}
	if t.MissionID != m.MissionID || strings.TrimSpace(m.ProjectID) == "" {
		return errors.New("task must belong to the supplied mission and project")
	}
	if len(t.Dependencies) > 32 {
		return errors.New("a task may have at most 32 prerequisites")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var projectID, objective, authority, missionState string
	var policyVersion int
	missionErr := tx.QueryRow(`SELECT project_id,objective,authority,policy_version,status FROM missions WHERE id=?`, m.MissionID).Scan(&projectID, &objective, &authority, &policyVersion, &missionState)
	if missionErr == nil {
		if projectID != m.ProjectID || objective != m.Objective || authority != m.Authority || policyVersion != m.PolicyVersion {
			return errors.New("mission identity conflicts with existing immutable record")
		}
		if missionState == core.MissionCompleted {
			return errors.New("completed mission cannot admit tasks")
		}
		if missionState == missionPendingInitialization {
			return errors.New("establish the mission objective before admitting tasks")
		}
	} else if errors.Is(missionErr, sql.ErrNoRows) {
		if _, err := tx.Exec(`INSERT INTO missions(id,project_id,objective,authority,policy_version,status,version,created_at) VALUES(?,?,?,?,?,'ACTIVE',1,?)`, m.MissionID, m.ProjectID, m.Objective, m.Authority, m.PolicyVersion, now); err != nil {
			return err
		}
	} else {
		return missionErr
	}
	role := t.RequiredRole
	if role == "" {
		role = core.RoleCoordinator
	}
	role, err := core.NormalizeRole(role)
	if err != nil {
		return err
	}
	// Prerequisites must already exist in this mission. Since admission never
	// rewrites an admitted task's edges, a new edge cannot introduce a cycle.
	state, err := prerequisiteState(tx, *t)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO tasks(id,mission_id,objective,state,version,generation,required_gate,required_role,priority,created_at,native_required) VALUES(?,?,?,?,1,0,?,?,?,?,?)`, t.ID, t.MissionID, t.Objective, state, t.RequiredGate, role, t.Priority, now, nativeRequired)
	if err != nil {
		return err
	}
	for _, prerequisite := range t.Dependencies {
		if _, err := tx.Exec(`INSERT INTO task_dependencies(task_id,prerequisite_id) VALUES(?,?)`, t.ID, prerequisite); err != nil {
			return err
		}
	}
	payload := map[string]any{"state": state, "dependencies": t.Dependencies}
	if nativeRequired {
		payload["native_required"] = true
	}
	if err = recordEffect(tx, "TASK_ADMITTED", t.ID, "", 0, Marshal(payload), now); err != nil {
		return err
	}
	t.State = state
	t.RequiredRole = role
	t.NativeRequired = nativeRequired
	return nil
}

// ContinueMission evaluates one bounded continuation decision. It never
// retries unknown delivery and never creates a task. The request ID makes a
// lost response replayable.
func (s *Store) ContinueMission(projectID, missionID, requestID string) (map[string]any, error) {
	return s.continueMission(projectID, missionID, requestID, "", nil, nil)
}

func (s *Store) ContinueNativeMission(projectID, missionID, requestID, coordinator string) (map[string]any, error) {
	if coordinator == "" {
		return nil, errors.New("native continuation requires an enrolled coordinator")
	}
	return s.continueMission(projectID, missionID, requestID, coordinator, nil, nil)
}

func (s *Store) ContinueDelegatedNativeMission(grant CoordinatorGrant, requestID string) (map[string]any, error) {
	return s.continueMission(grant.ProjectID, grant.MissionID, requestID, grant.SessionID, &grant, nil)
}

// ContinueDelegatedNativeMissionWithProbe chooses one task after checking the
// distinct runtime routes. The selector uses pre-read observations only. It
// runs inside a transaction and must not access the runtime or the store.
func (s *Store) ContinueDelegatedNativeMissionWithProbe(grant CoordinatorGrant, requestID string, probe func([]string) (string, string, error)) (map[string]any, error) {
	if grant.NativeSocket == "" || probe == nil {
		return nil, errors.New("runtime-aware continuation requires a private runtime and worker probe")
	}
	return s.continueMission(grant.ProjectID, grant.MissionID, requestID, grant.SessionID, &grant, probe)
}

func (s *Store) continueMission(projectID, missionID, requestID, coordinator string, grant *CoordinatorGrant, probe func([]string) (string, string, error)) (map[string]any, error) {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return nil, err
	}
	if err := validateBoundedIdentifier("mission", missionID); err != nil {
		return nil, err
	}
	if err := validateBoundedIdentifier("request", requestID); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if grant != nil {
		if err := requireCoordinatorDispatch(tx, *grant, ""); err != nil {
			return nil, err
		}
	}
	scope := "mission_continue/" + missionID
	if coordinator == "" {
		scope = "mission_advisory/" + missionID
	}
	payloadHash := hashMissionContinuation(projectID, missionID)
	var storedHash, storedResponse string
	if err := tx.QueryRow(`SELECT payload_hash,response FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&storedHash, &storedResponse); err == nil {
		if storedHash != payloadHash {
			return nil, errors.New("idempotency key reused with different payload")
		}
		var replay map[string]any
		if json.Unmarshal([]byte(storedResponse), &replay) != nil {
			return nil, errors.New("invalid stored continuation response")
		}
		if bound, ok := replay["coordinator_session"]; ok && bound != coordinator {
			return nil, errors.New("continuation request is bound to a different coordinator")
		}
		return replay, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var missionProject, missionState string
	var missionVersion, dispatchEpoch int
	if err := tx.QueryRow(`SELECT project_id,status,version,dispatch_epoch FROM missions WHERE id=?`, missionID).Scan(&missionProject, &missionState, &missionVersion, &dispatchEpoch); err != nil {
		return nil, errors.New("mission not found")
	}
	if missionProject != projectID {
		return nil, errors.New("mission is not in project")
	}
	result := map[string]any{"project_id": projectID, "mission_id": missionID, "mission_state": missionState, "mission_version": missionVersion, "action": "NO_ACTION", "reason": "mission is not active"}
	if coordinator != "" {
		result["coordinator_session"] = coordinator
	}
	if missionState == core.MissionPaused {
		result["action"], result["reason"] = "WAIT", errMissionPaused.Error()
	}
	if missionState == core.MissionActive || missionState == core.MissionBlocked {
		var ready, heldReady, heldTeamReady, heldAnyReady, accepted, superseded, active, blocked, pending, unknown, total int
		rows, err := tx.Query(`SELECT t.state,count(*),
			sum(CASE WHEN t.state='READY' AND NOT (`+noWorkstreamHold+`) THEN 1 ELSE 0 END),
			sum(CASE WHEN t.state='READY' AND NOT (`+noTeamHold+`) THEN 1 ELSE 0 END),
			sum(CASE WHEN t.state='READY' AND NOT (`+noDispatchHold+`) THEN 1 ELSE 0 END)
			FROM tasks t WHERE t.mission_id=? GROUP BY t.state`, missionID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var state string
			var count, heldCount, heldTeamCount, heldAnyCount int
			if err := rows.Scan(&state, &count, &heldCount, &heldTeamCount, &heldAnyCount); err != nil {
				rows.Close()
				return nil, err
			}
			total += count
			switch state {
			case core.Ready:
				ready += count
				heldReady += heldCount
				heldTeamReady += heldTeamCount
				heldAnyReady += heldAnyCount
			case core.Accepted:
				accepted += count
			case core.Superseded:
				superseded += count
			case core.Assigned, core.Running, core.Verifying:
				active += count
			case core.Blocked:
				blocked += count
			case core.Pending:
				pending += count
			default:
				unknown += count
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		result["task_counts"] = map[string]int{"total": total, "ready": ready, "ready_on_workstream_hold": heldReady,
			"ready_on_team_hold": heldTeamReady, "accepted": accepted, "superseded": superseded, "active": active, "blocked": blocked, "pending": pending, "unknown": unknown}
		var occupied, capacity int
		if ready > 0 {
			occupied, capacity, err = assignmentCapacity(tx, projectID)
			if err != nil {
				return nil, err
			}
			result["live_project_assignments"] = occupied
			result["effective_project_capacity"] = capacity
		}
		switch {
		case unknown > 0:
			result["action"] = "WAIT"
			result["reason"] = "mission contains an unclassified task state"
		case ready > 0 && ready == heldReady:
			result["action"] = "WAIT"
			result["reason"] = "all ready tasks belong to held workstreams"
		case ready > 0 && ready == heldAnyReady:
			result["action"] = "WAIT"
			result["reason"] = "all ready tasks are held by teams or workstreams"
		case ready > 0 && occupied >= capacity:
			result["action"] = "WAIT"
			result["reason"] = "assignment capacity is exhausted"
		case ready > 0:
			var candidates []core.Task
			var target string
			if probe == nil {
				candidates, err = readyDispatchTasks(tx, projectID, missionID, "", coordinator, 1, nativeGrantVersion(grant), noRouteGrouping, coordinator != "")
			} else {
				candidates, target, err = probeMissionRoutes(tx, *grant, probe, result)
			}
			if err != nil {
				return nil, err
			}
			if len(candidates) == 0 {
				result["action"] = "WAIT"
				result["reason"] = "no ready task has an enrolled target without a live assignment"
				if result["runtime_waits"] != nil {
					result["reason"] = "no eligible native route was confirmed in this pass"
				}
				fenced, err := writableWorkerFenceExists(tx, projectID)
				if err != nil {
					return nil, err
				}
				if fenced && result["runtime_waits"] == nil {
					result["reason"] = "project checkout is fenced to its exact isolated writable worker"
				}
				break
			}
			if missionState == core.MissionBlocked {
				if _, err := tx.Exec(`UPDATE missions SET status='ACTIVE',version=version+1 WHERE id=? AND status='BLOCKED'`, missionID); err != nil {
					return nil, err
				}
				missionVersion++
				result["mission_state"] = core.MissionActive
				result["mission_version"] = missionVersion
			}
			task := candidates[0]
			result["action"] = "DISPATCH"
			result["reason"] = "ready successor selected"
			result["task_id"] = task.ID
			result["task_version"] = task.Version
			result["dispatch_epoch"] = dispatchEpoch
			if coordinator != "" {
				policy, err := readTaskDispatchPolicyVersions(tx, missionID, task.ID)
				if err != nil {
					return nil, err
				}
				result["dispatch_policy_versions"] = map[string]int{"workstream": policy.Workstream, "team": policy.Team}
			}
			result["required_gate"] = task.RequiredGate
			result["required_role"] = task.RequiredRole
			if target != "" {
				result["target_session"] = target
			}
		case active > 0:
			result["action"] = "WAIT"
			result["reason"] = "task execution or verification is still in progress"
		case blocked > 0 || total == 0:
			result["action"] = "BLOCK"
			result["reason"] = "mission has blocked work and no ready tasks"
			if total == 0 {
				result["reason"] = "mission has no admitted tasks"
			}
			if missionState == core.MissionBlocked {
				break
			}
			if _, err := tx.Exec(`UPDATE missions SET status='BLOCKED',version=version+1 WHERE id=? AND status='ACTIVE'`, missionID); err != nil {
				return nil, err
			}
			result["mission_state"] = core.MissionBlocked
			result["mission_version"] = missionVersion + 1
			if err := insertMissionEvent(tx, missionID, "MISSION_BLOCKED", result); err != nil {
				return nil, err
			}
		case pending > 0:
			result["action"] = "WAIT"
			result["reason"] = "dependencies are awaiting acceptance"
		default:
			blockers, err := missionCompletionBlockers(tx, projectID, missionID)
			if errors.Is(err, errUnattributedMissionDirective) {
				result["action"] = "WAIT"
				result["reason"] = "an unresolved native directive has no verified ownership"
				break
			}
			if err != nil {
				return nil, err
			}
			if hasMissionCompletionBlockers(blockers) {
				result["action"] = "WAIT"
				result["reason"] = "mission has unresolved completion evidence"
				result["completion_blockers"] = blockers
				break
			}
			if err := recordMissionCompletion(tx, missionID, missionState, missionVersion, superseded > 0, result); err != nil {
				return nil, err
			}
		}
		if result["action"] == "DISPATCH" {
			if err := insertMissionEvent(tx, missionID, "CONTINUATION_REQUESTED", result); err != nil {
				return nil, err
			}
		}
	}
	response, _ := json.Marshal(result)
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`, scope, requestID, payloadHash, string(response), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// FinalizeMissionContinuation attaches the observed native dispatch outcome to
// an already-recorded continuation request. Replays return the same complete
// response and cannot dispatch a later READY task.
func (s *Store) FinalizeMissionContinuation(projectID, missionID, requestID string, dispatch map[string]any) (map[string]any, error) {
	if len(dispatch) == 0 {
		return nil, errors.New("empty continuation dispatch outcome requires manual reconciliation")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope := "mission_continue/" + missionID
	var payloadHash, storedResponse string
	if err := tx.QueryRow(`SELECT payload_hash,response FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&payloadHash, &storedResponse); err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(storedResponse), &result); err != nil {
		return nil, errors.New("invalid stored continuation response")
	}
	if existing, ok := result["dispatch"].(map[string]any); ok && existing != nil {
		return result, nil
	}
	if result["project_id"] != projectID || result["mission_id"] != missionID || result["action"] != "DISPATCH" {
		return nil, errors.New("continuation request is not dispatchable")
	}
	result["dispatch"] = dispatch
	response, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE idempotency SET payload_hash=?,response=? WHERE scope=? AND request_id=?`, payloadHash, string(response), scope, requestID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func insertMissionEvent(tx *sql.Tx, missionID, kind string, payload map[string]any) error {
	_, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at) VALUES(?,?,?,?,?,?,?)`, core.NewID(), kind, "", "", 0, Marshal(map[string]any{"mission_id": missionID, "kind": kind, "result": payload}), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) EnrollSession(id string) error {
	return s.EnrollSessionWithRole(id, core.RoleCoordinator)
}

func (s *Store) EnrollSessionWithRole(id, role string) error {
	if id == "" {
		return errors.New("session id is required")
	}
	role, err := core.NormalizeRole(role)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO sessions(id,project_id,status,role,created_at) VALUES(?,NULL,'ENROLLED',?,?) ON CONFLICT(id) DO UPDATE SET status='ENROLLED',role=excluded.role`, id, role, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Store) EnrollSessionForProject(id, projectID string) error {
	return s.EnrollSessionForProjectRole(id, projectID, core.RoleCoordinator)
}

func (s *Store) EnrollSessionForProjectRole(id, projectID, role string) error {
	return s.enrollProjectSessionRole(id, projectID, role)
}

// RegisterProvisionalSession records a cooperative provisional session claim.
// It never downgrades an explicitly enrolled session and is not authentication.
func (s *Store) RegisterProvisionalSession(id, projectID, role string) (string, string, error) {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(projectID) == "" {
		return "", "", errors.New("session and project are required")
	}
	role, err := core.NormalizeRole(role)
	if err != nil {
		return "", "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	var status string
	var storedRole string
	var enrolledProject sql.NullString
	if err := tx.QueryRow(`SELECT status,project_id,role FROM sessions WHERE id=?`, id).Scan(&status, &enrolledProject, &storedRole); err == nil {
		if enrolledProject.Valid && enrolledProject.String != projectID {
			return "", "", errors.New("session is already bound to another project")
		}
		if status == core.SessionEnrolled {
			return status, storedRole, nil
		}
		if status == core.SessionRetired {
			return "", "", errors.New("session is retired")
		}
		if status != core.SessionProvisional || !enrolledProject.Valid || storedRole != role {
			return "", "", errors.New("provisional session binding conflicts with existing registration")
		}
		return status, storedRole, nil
	} else if errors.Is(err, sql.ErrNoRows) {
		var checkpointed bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM snapshot_reviewer_goal_checkpoints WHERE thread_id=lower(?))`, id).Scan(&checkpointed); err != nil {
			return "", "", err
		}
		if checkpointed {
			return "", "", errors.New("snapshot reviewer identity is reserved for its native provisioning route")
		}
		if role == core.RoleCoordinator {
			var coordinators int
			if err := tx.QueryRow(`SELECT count(*) FROM sessions WHERE project_id=? AND status IN ('ENROLLED','PROVISIONAL') AND role=?`, projectID, core.RoleCoordinator).Scan(&coordinators); err != nil {
				return "", "", err
			}
			if coordinators > 0 {
				return "", "", errors.New("project already has an active coordinator")
			}
		}
		if _, err := tx.Exec(`INSERT INTO sessions(id,project_id,status,role,created_at) VALUES(?,?,?, ?,?)`, id, projectID, core.SessionProvisional, role, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return "", "", err
		}
	} else {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return core.SessionProvisional, role, nil
}

func (s *Store) RetireSession(projectID, sessionID string) error {
	return s.retireProjectSession(projectID, sessionID)
}

func (s *Store) SessionRole(projectID, sessionID string) (string, error) {
	var status, role string
	var enrolledProject sql.NullString
	if err := s.db.QueryRow(`SELECT status,project_id,role FROM sessions WHERE id=?`, sessionID).Scan(&status, &enrolledProject, &role); err != nil || (status != core.SessionEnrolled && status != core.SessionProvisional) || !enrolledProject.Valid || enrolledProject.String != projectID {
		return "", errors.New("session is not enrolled for project")
	}
	if role == "" {
		role = core.RoleCoordinator
	}
	return role, nil
}

func (s *Store) RequireEnrolledRole(projectID, sessionID, requiredRole string) error {
	return requireEnrolledRole(s.db, projectID, sessionID, requiredRole)
}

func requireEnrolledRole(db interface {
	QueryRow(string, ...any) *sql.Row
}, projectID, sessionID, requiredRole string) error {
	role, err := core.NormalizeRole(requiredRole)
	if err != nil {
		return err
	}
	var status, storedRole string
	if err := db.QueryRow(`SELECT status,role FROM sessions WHERE id=? AND project_id=?`, sessionID, projectID).Scan(&status, &storedRole); err != nil {
		return errors.New("session is not enrolled for project")
	}
	if status != core.SessionEnrolled || storedRole != role {
		return errors.New("session is not enrolled with the required role")
	}
	return nil
}

func (s *Store) EnrolledSessionForRole(projectID, role string) (string, error) {
	return s.sessionForRole(projectID, role, true, false)
}

func (s *Store) NativeDispatchSessionForRole(projectID, role string) (string, error) {
	return s.sessionForRole(projectID, role, false, false)
}

func (s *Store) UnassignedNativeDispatchSessionForRole(projectID, role string) (string, error) {
	return s.sessionForRole(projectID, role, false, true)
}

func (s *Store) sessionForRole(projectID, role string, allowProvisional, requireUnassigned bool) (string, error) {
	role, err := core.NormalizeRole(role)
	if err != nil {
		return "", err
	}
	var sessionID string
	// Explicitly enrolled sessions are the stable route. Among cooperative
	// provisional workers, prefer the newest registration so a fresh worker
	// can replace a stale session without requiring direct database edits.
	// Retired sessions are excluded by the status predicate.
	if err := s.db.QueryRow(`
		SELECT s.id FROM sessions s WHERE s.project_id=? AND s.role=? AND (s.status='ENROLLED' OR (? AND s.status='PROVISIONAL'))
		  AND (NOT ? OR NOT EXISTS (SELECT 1 FROM assignments a WHERE a.session_id=s.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF')))
		  AND (NOT ? OR (`+noUnresolvedNativeGoalForRoute+` AND `+noSocketNativeWorker+`))
		ORDER BY CASE s.status WHEN 'ENROLLED' THEN 0 ELSE 1 END,
		  CASE WHEN s.status='ENROLLED' THEN s.created_at END ASC,
		  CASE WHEN s.status='PROVISIONAL' THEN s.created_at END DESC, s.id DESC LIMIT 1`,
		projectID, role, allowProvisional, requireUnassigned, requireUnassigned).Scan(&sessionID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if requireUnassigned {
				return "", fmt.Errorf("no enrolled session without a live assignment for role %q", role)
			}
			return "", fmt.Errorf("no enrolled session for role %q", role)
		}
		return "", err
	}
	return sessionID, nil
}

func (s *Store) CreateCanary(projectID, sessionID string) (core.Mission, core.Task, core.Assignment, error) {
	if projectID == "" || sessionID == "" {
		return core.Mission{}, core.Task{}, core.Assignment{}, errors.New("project and session are required")
	}
	m := core.Mission{ProjectID: projectID, MissionID: core.NewID(), Objective: "Agent Harness task canary", Authority: "operator-dogfood", PolicyVersion: 1, MaxDispatches: 1}
	t := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "Perform one read-only Agent Harness task canary and report AGENT_HARNESS_TASK_CANARY_OK", State: core.Ready, Version: 1, RequiredGate: "CANARY"}
	tx, err := s.db.Begin()
	if err != nil {
		return core.Mission{}, core.Task{}, core.Assignment{}, err
	}
	defer tx.Rollback()
	if err := admitTask(tx, m, &t, false); err != nil {
		return core.Mission{}, core.Task{}, core.Assignment{}, err
	}
	a, err := claimTask(tx, t.ID, sessionID, 1, core.NewID(), projectID, nil)
	if err != nil {
		return core.Mission{}, core.Task{}, core.Assignment{}, err
	}
	if err := tx.Commit(); err != nil {
		return core.Mission{}, core.Task{}, core.Assignment{}, err
	}
	return m, t, a, nil
}

func (s *Store) QueueTaskDirective(a core.Assignment, projectID string) (string, error) {
	_, id, err := s.QueueTaskDirectiveWithPayload(a, projectID)
	return id, err
}

func (s *Store) QueueTaskDirectiveWithPayload(a core.Assignment, projectID string) (string, string, error) {
	if a.ID == "" || a.TaskID == "" || a.SessionID == "" || projectID == "" || a.Generation < 1 {
		return "", "", errors.New("assignment and project are required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	if err = ensureDispatchEnabled(tx); err != nil {
		return "", "", err
	}
	var taskProject, objective, state, missionState string
	var nativeRequired bool
	if err = tx.QueryRow(`SELECT m.project_id,t.objective,a.state,t.native_required,m.status FROM assignments a JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id WHERE a.id=? AND a.task_id=? AND a.generation=? AND a.session_id=?`, a.ID, a.TaskID, a.Generation, a.SessionID).Scan(&taskProject, &objective, &state, &nativeRequired, &missionState); err != nil {
		return "", "", err
	}
	if taskProject != projectID || state != "CLAIMED" {
		return "", "", errors.New("assignment is not eligible for task directive")
	}
	if missionState == core.MissionPaused {
		return "", "", errMissionPaused
	}
	if err := requireTaskDispatchAvailable(tx, a.TaskID); err != nil {
		return "", "", err
	}
	if err := requireTeamNativeDispatch(tx, a.TaskID); err != nil {
		return "", "", err
	}
	if nativeRequired {
		return "", "", errTaskRequiresNativeDispatch
	}
	if err := requireNativeRepairClearance(tx, a.TaskID); err != nil {
		return "", "", err
	}
	id := core.NewID()
	payload := Marshal(map[string]any{"project_id": projectID, "task_id": a.TaskID, "assignment_id": a.ID, "generation": a.Generation, "session_id": a.SessionID, "objective": objective})
	if _, err = tx.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at) VALUES(?,?,?,'PENDING',?)`, id, "TASK_DIRECTIVE", payload, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return "", "", err
	}
	if err = tx.Commit(); err != nil {
		return "", "", err
	}
	return payload, id, nil
}

func (s *Store) ReadyTasks(projectID string, limit int) ([]core.Task, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, errors.New("project is required")
	}
	if limit < 1 || limit > 10 {
		return nil, errors.New("limit must be between 1 and 10")
	}
	rows, err := s.db.Query(`SELECT t.id,t.mission_id,t.objective,t.state,t.version,t.required_gate,t.required_role,t.priority FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE m.project_id=? AND m.status IN ('ACTIVE','BLOCKED') AND t.state='READY' AND t.native_required=0 AND `+noWritableWorkerFence+` AND `+noQuarantinedNativeDirective+` AND `+noDispatchHold+` ORDER BY t.priority DESC,t.created_at,t.id LIMIT ?`, projectID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []core.Task{}
	for rows.Next() {
		var t core.Task
		if err := rows.Scan(&t.ID, &t.MissionID, &t.Objective, &t.State, &t.Version, &t.RequiredGate, &t.RequiredRole, &t.Priority); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func (s *Store) ReadyTasksForMission(projectID, missionID string, limit int) ([]core.Task, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(missionID) == "" || limit < 1 || limit > 10 {
		return nil, errors.New("invalid project, mission or limit")
	}
	rows, err := s.db.Query(`SELECT t.id,t.mission_id,t.objective,t.state,t.version,t.required_gate,t.required_role,t.priority FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE m.project_id=? AND t.mission_id=? AND m.status IN ('ACTIVE','BLOCKED') AND t.state='READY' AND t.native_required=0 AND `+noWritableWorkerFence+` AND `+noQuarantinedNativeDirective+` AND `+noDispatchHold+` ORDER BY t.priority DESC,t.created_at,t.id LIMIT ?`, projectID, missionID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []core.Task{}
	for rows.Next() {
		var t core.Task
		if err := rows.Scan(&t.ID, &t.MissionID, &t.Objective, &t.State, &t.Version, &t.RequiredGate, &t.RequiredRole, &t.Priority); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func (s *Store) ReadyNativeTasks(projectID, missionID, taskID, coordinator string, limit int) ([]core.Task, error) {
	if coordinator == "" || limit < 1 || limit > 10 {
		return nil, errors.New("native dispatch requires a coordinator and a limit from 1 through 10")
	}
	return readyDispatchTasks(s.db, projectID, missionID, taskID, coordinator, limit, 0, noRouteGrouping, true)
}

func (s *Store) ReadyDelegatedNativeTasks(grant CoordinatorGrant, taskID string, limit int) ([]core.Task, error) {
	if limit < 1 || limit > 10 {
		return nil, errors.New("native dispatch requires a limit from 1 through 10")
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireCoordinatorDispatch(tx, grant, taskID); err != nil {
		return nil, err
	}
	return readyDispatchTasks(tx, grant.ProjectID, grant.MissionID, taskID, grant.SessionID, limit, nativeGrantVersion(&grant), noRouteGrouping, true)
}

func readyDispatchTasks(db interface {
	Query(string, ...any) (*sql.Rows, error)
}, projectID, missionID, taskID, coordinator string, limit, boundGrantVersion int, grouping runtimeRouteGrouping, nativeDispatch bool) ([]core.Task, error) {
	query := `SELECT t.id,t.mission_id,t.objective,t.state,t.version,t.required_gate,t.required_role,t.priority,t.native_required,t.created_at
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		WHERE m.project_id=?1 AND m.status IN ('ACTIVE','BLOCKED') AND t.state='READY'
		  AND (?2='' OR t.mission_id=?2) AND (?3='' OR t.id=?3)
		  AND (t.native_required=0 OR ?6>0)
		  AND ` + noQuarantinedNativeDirective + `
		  AND ` + noDispatchHold + `
		  AND ` + noRequiredFreshRuntime + `
		  AND (?7=0 OR ` + teamAllowsNativeDispatch + `)
		  AND (?4='' OR EXISTS (
		    SELECT 1 FROM sessions s WHERE s.project_id=m.project_id AND s.status='ENROLLED' AND s.role=t.required_role
		      AND (t.required_role<>'coordinator' OR s.id=?4)
		      AND ((?6=0 AND ` + noSocketNativeWorker + `) OR (?6>0 AND EXISTS (
		        SELECT 1 FROM native_worker_provisions p WHERE ` + observedNativeWorkerBinding + `
		        AND p.mission_id=m.id AND p.grant_version=?6 AND p.coordinator_session_id=?4
		        AND ` + workspaceRouteForTask + ` AND ` + noForeignWorkspaceRouteForTask + `)))
	      AND (` + noWritableWorkerFence + `
	        OR EXISTS(SELECT 1 FROM writable_worker_fences f JOIN native_worker_provisions w ON w.id=f.reservation_id
	          WHERE f.project_id=m.project_id AND w.state='OBSERVED' AND w.native_session_id=s.id
	          AND w.mission_id=m.id AND w.grant_version=?6 AND w.coordinator_session_id=?4
	          AND NOT EXISTS(SELECT 1 FROM writable_worker_retirements wr WHERE wr.reservation_id=w.id)))
		      AND ` + noUnresolvedNativeGoalForRoute + `
		      AND ` + noUnresolvedNativeInterruptForRoute + `
		      AND ` + noWorkerDispatchHold + `
	      AND ` + fmt.Sprintf(noPriorRejectedReviewer, "t.id") + `
		      AND NOT EXISTS (SELECT 1 FROM assignments a WHERE a.session_id=s.id AND a.state IN ('CLAIMED','ACTIVE','HANDOFF'))
		  ))
	`
	if grouping != noRouteGrouping {
		query = `WITH routes AS (
			SELECT ready.*,row_number() OVER(PARTITION BY required_role,
				CASE WHEN ?8 AND required_role='implementation' THEN ready.id END,
				(SELECT sr.task_id FROM workspace_native_reviewers sr WHERE sr.task_id=ready.id LIMIT 1),
				(SELECT s.id FROM native_task_repairs r JOIN assignments rejected ON rejected.id=r.assignment_id
				JOIN sessions s ON s.id=rejected.session_id AND s.project_id=?1 AND s.status='ENROLLED'
				JOIN native_worker_provisions p ON ` + observedNativeWorkerBinding + `
				WHERE r.task_id=ready.id AND p.mission_id=ready.mission_id AND p.grant_version=?6 AND p.coordinator_session_id=?4
				AND ` + isReviewRepair + `)
				ORDER BY priority DESC,created_at,id) AS route_rank FROM (` + query + `) ready
		), ranked AS (
			SELECT *,row_number() OVER(PARTITION BY required_role ORDER BY priority DESC,created_at,id) AS role_rank
			FROM routes WHERE route_rank=1
		)
		SELECT id,mission_id,objective,state,version,required_gate,required_role,priority,native_required
		FROM (SELECT * FROM ranked ORDER BY (NOT ?8 AND role_rank=1) DESC,priority DESC,created_at,id LIMIT ?5)
		ORDER BY priority DESC,created_at,id`
	} else {
		query = `SELECT id,mission_id,objective,state,version,required_gate,required_role,priority,native_required FROM (` + query + `) ORDER BY priority DESC,created_at,id LIMIT ?5`
	}
	args := []any{projectID, missionID, taskID, coordinator, limit, boundGrantVersion, nativeDispatch}
	if grouping != noRouteGrouping {
		args = append(args, grouping == groupWithManagedWriters)
	}
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tasks := []core.Task{}
	for rows.Next() {
		var t core.Task
		if err := rows.Scan(&t.ID, &t.MissionID, &t.Objective, &t.State, &t.Version, &t.RequiredGate, &t.RequiredRole, &t.Priority, &t.NativeRequired); err != nil {
			return nil, err
		}
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func (s *Store) ReadyTasksForSession(projectID, sessionID string, limit int) ([]core.Task, error) {
	role, err := s.SessionRole(projectID, sessionID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(projectID) == "" || limit < 1 || limit > 10 {
		return nil, errors.New("invalid project or limit")
	}
	query := `SELECT t.id,t.mission_id,t.objective,t.state,t.version,t.required_gate,t.required_role,t.priority FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE m.project_id=? AND m.status IN ('ACTIVE','BLOCKED') AND t.state='READY' AND t.native_required=0 AND ` + noWritableWorkerFence + ` AND ` + noQuarantinedNativeDirective + ` AND ` + noDispatchHold + `
		AND ` + noRequiredFreshRuntime + `
		AND EXISTS(SELECT 1 FROM sessions s WHERE s.id=? AND s.project_id=m.project_id AND ` + noSocketNativeWorker + ` AND ` + noWorkerDispatchHold + `)`
	args := []any{projectID, sessionID}
	if role != core.RoleCoordinator {
		query += ` AND t.required_role=?`
		args = append(args, role)
	}
	query += ` ORDER BY t.priority DESC,t.created_at,t.id LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []core.Task{}
	for rows.Next() {
		var t core.Task
		if err := rows.Scan(&t.ID, &t.MissionID, &t.Objective, &t.State, &t.Version, &t.RequiredGate, &t.RequiredRole, &t.Priority); err != nil {
			return nil, err
		}
		result = append(result, t)
	}
	return result, rows.Err()
}

func (s *Store) AdmitProjectTask(projectID, objective, requiredGate string) (core.Mission, core.Task, error) {
	return s.AdmitProjectTaskForRole(projectID, objective, requiredGate, core.RoleCoordinator)
}

func (s *Store) AdmitProjectTaskForRole(projectID, objective, requiredGate, role string) (core.Mission, core.Task, error) {
	return s.AdmitTaskForMission(projectID, "", objective, requiredGate, role, nil)
}

func (s *Store) AdmitTaskForMission(projectID, missionID, objective, requiredGate, role string, dependencies []string) (core.Mission, core.Task, error) {
	return s.admitTaskForMission(projectID, missionID, objective, requiredGate, role, dependencies, nil)
}

func (s *Store) admitTaskForMission(projectID, missionID, objective, requiredGate, role string, dependencies []string, policy *committedArtifactPolicy) (core.Mission, core.Task, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(objective) == "" || strings.TrimSpace(requiredGate) == "" {
		return core.Mission{}, core.Task{}, errors.New("project, objective and required gate are required")
	}
	m := core.Mission{ProjectID: projectID, MissionID: missionID}
	if missionID == "" {
		if len(dependencies) > 0 {
			return core.Mission{}, core.Task{}, errors.New("prerequisites require an existing mission")
		}
		m = core.Mission{ProjectID: projectID, MissionID: core.NewID(), Objective: objective, Authority: "operator", PolicyVersion: 1, MaxDispatches: 1}
	} else if err := s.db.QueryRow(`SELECT objective,authority,policy_version FROM missions WHERE id=? AND project_id=?`, missionID, projectID).Scan(&m.Objective, &m.Authority, &m.PolicyVersion); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Mission{}, core.Task{}, errors.New("mission is not in project")
		}
		return core.Mission{}, core.Task{}, err
	}
	if err := core.ValidateRole(role); err != nil {
		return core.Mission{}, core.Task{}, err
	}
	t := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: objective, Version: 1, RequiredGate: requiredGate, RequiredRole: role, Dependencies: dependencies}
	if err := s.admit(m, &t, policy); err != nil {
		return core.Mission{}, core.Task{}, err
	}
	return m, t, nil
}

func (s *Store) CheckpointForSession(projectID string, a core.Assignment, payload string) (string, error) {
	return s.checkpoint(&projectID, a, payload)
}

func (s *Store) SubmitEvidenceForSession(projectID string, a core.Assignment, kind, assurance, outcome, digest string) (string, error) {
	id, _, err := s.SubmitWorkerEvidence(projectID, a, kind, assurance, outcome, digest)
	return id, err
}

func (s *Store) AcceptForSession(projectID string, a core.Assignment, evidenceID string) error {
	return s.accept(&projectID, a, evidenceID)
}

func (s *Store) AssignmentTaskState(projectID string, a core.Assignment) (string, error) {
	return assignmentTaskState(s.db, projectID, a)
}

func assignmentTaskState(db interface {
	QueryRow(string, ...any) *sql.Row
}, projectID string, a core.Assignment) (string, error) {
	if projectID == "" {
		return "", errors.New("project is required")
	}
	var state string
	err := db.QueryRow(`
		SELECT t.state FROM assignments a
		JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation
		JOIN missions m ON m.id=t.mission_id
		JOIN sessions s ON s.id=a.session_id AND s.project_id=m.project_id AND s.role=t.required_role
		WHERE a.id=? AND a.task_id=? AND a.generation=? AND a.session_id=? AND m.project_id=?
		  AND a.state IN ('CLAIMED','ACTIVE','HANDOFF') AND s.status IN ('ENROLLED','PROVISIONAL')`,
		a.ID, a.TaskID, a.Generation, a.SessionID, projectID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errors.New("assignment does not match the configured project and active session binding")
	}
	return state, err
}

func (s *Store) SetOutboxState(id, state string) error {
	if id == "" || (state != "SUBMITTED_UNKNOWN" && state != "DELIVERED_UNKNOWN" && state != "UNKNOWN") {
		return errors.New("invalid outbox state")
	}
	from := "state='PENDING'"
	if state == "DELIVERED_UNKNOWN" {
		from = "state='SUBMITTED_UNKNOWN'"
	} else if state == "UNKNOWN" {
		from = "state IN ('PENDING','SUBMITTED_UNKNOWN')"
	}
	result, err := s.db.Exec(`UPDATE outbox SET state=? WHERE id=? AND `+from, state, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return errors.New("outbox item was not pending")
	}
	return nil
}

// ReconcileUnknownOutbox records an explicit operator disposition for an
// UNKNOWN external effect. It never retries, marks delivery, or requeues work.
func (s *Store) ReconcileUnknownOutbox(projectID, outboxID, requestID, reason string) (map[string]any, error) {
	if err := validateBoundedIdentifier("project", projectID); err != nil {
		return nil, err
	}
	if err := validateBoundedIdentifier("outbox", outboxID); err != nil {
		return nil, err
	}
	if err := validateBoundedIdentifier("request", requestID); err != nil {
		return nil, err
	}
	if strings.TrimSpace(reason) == "" || len(reason) > 512 || strings.IndexFunc(reason, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return nil, errors.New("bounded reconciliation reason is required")
	}
	var outcome map[string]any
	err := s.WithDispatchLock(func() error {
		var err error
		outcome, err = s.reconcileUnknownOutbox(projectID, outboxID, requestID, reason)
		return err
	})
	return outcome, err
}

func (s *Store) reconcileUnknownOutbox(projectID, outboxID, requestID, reason string) (map[string]any, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	scope := "outbox_reconcile/" + outboxID
	payloadHash := hashOutboxReconciliation(projectID, outboxID, reason)
	var storedHash, storedResponse string
	if err := tx.QueryRow(`SELECT payload_hash,response FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&storedHash, &storedResponse); err == nil {
		if storedHash != payloadHash {
			return nil, errors.New("idempotency key reused with different payload")
		}
		var replay map[string]any
		if json.Unmarshal([]byte(storedResponse), &replay) != nil {
			return nil, errors.New("invalid stored reconciliation response")
		}
		return replay, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var kind, payload, state string
	if err := tx.QueryRow(`SELECT kind,payload,state FROM outbox WHERE id=?`, outboxID).Scan(&kind, &payload, &state); err != nil {
		return nil, err
	}
	switch state {
	case "UNKNOWN":
	case "PENDING", "SUBMITTED_UNKNOWN", "DELIVERED_UNKNOWN":
		var mode string
		if err := tx.QueryRow(`SELECT value FROM runtime_state WHERE key='dispatch_mode'`).Scan(&mode); err != nil {
			return nil, err
		}
		if mode != "PAUSED" {
			return nil, errors.New("pause dispatch before disposing of an unresolved directive")
		}
	default:
		return nil, errors.New("outbox item has no unresolved delivery")
	}
	var fields map[string]any
	if kind != "TASK_DIRECTIVE" || json.Unmarshal([]byte(payload), &fields) != nil {
		return nil, errors.New("unsupported or malformed UNKNOWN outbox payload")
	}
	taskID, _ := fields["task_id"].(string)
	assignmentID, _ := fields["assignment_id"].(string)
	sessionID, _ := fields["session_id"].(string)
	generationFloat, ok := fields["generation"].(float64)
	if taskID == "" || assignmentID == "" || sessionID == "" || !ok || generationFloat < 1 || float64(int(generationFloat)) != generationFloat {
		return nil, errors.New("UNKNOWN directive payload lacks authoritative assignment binding")
	}
	generation := int(generationFloat)
	var authoritativeProject string
	if err := tx.QueryRow(`SELECT m.project_id FROM assignments a JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id WHERE a.id=? AND a.task_id=? AND a.generation=? AND a.session_id=?`, assignmentID, taskID, generation, sessionID).Scan(&authoritativeProject); err != nil {
		return nil, errors.New("UNKNOWN outbox assignment binding not found")
	}
	if authoritativeProject != projectID {
		return nil, errors.New("outbox item is not in project")
	}
	result, err := tx.Exec(`UPDATE outbox SET state='RECONCILED_UNKNOWN' WHERE id=? AND state=?`, outboxID, state)
	if err != nil {
		return nil, err
	}
	rows, err := result.RowsAffected()
	if err != nil || rows != 1 {
		return nil, errors.New("outbox item changed during reconciliation")
	}
	resultMap := map[string]any{"project_id": projectID, "outbox_id": outboxID, "kind": kind, "task_id": taskID, "assignment_id": assignmentID, "generation": generation, "session_id": sessionID, "previous_state": state, "state": "RECONCILED_UNKNOWN", "reason": reason, "request_id": requestID, "actor": "operator"}
	eventPayload := Marshal(resultMap)
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at) VALUES(?,?,?,?,?,?,?)`, core.NewID(), "OUTBOX_RECONCILED_UNKNOWN", taskID, assignmentID, generation, eventPayload, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	response, err := json.Marshal(resultMap)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`, scope, requestID, payloadHash, string(response), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return resultMap, nil
}

// SetOutboxSubmittedUnknown persists the verified native queue ID alongside
// the directive before marking delivery uncertain. A later receipt must match
// this exact ID; an arbitrary caller-supplied queue ID is not sufficient.
func (s *Store) SetOutboxSubmittedUnknown(id, queuedMessageID string) error {
	if strings.TrimSpace(id) == "" || strings.TrimSpace(queuedMessageID) == "" || len(queuedMessageID) > 256 || strings.IndexFunc(queuedMessageID, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New("outbox and queued message ID are required and bounded")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Take the write lock before reading so another SQLite writer cannot invalidate a deferred snapshot.
	if _, err := tx.Exec(`UPDATE runtime_state SET value=value WHERE key='dispatch_mode'`); err != nil {
		return err
	}
	if err := recordOutboxSubmission(tx, id, queuedMessageID, false, "PENDING"); err != nil {
		return err
	}
	return tx.Commit()
}

func recordOutboxSubmission(tx *sql.Tx, id, receipt string, nativeTurn bool, expectedState string) error {
	var payload, state string
	if err := tx.QueryRow(`SELECT payload,state FROM outbox WHERE id=?`, id).Scan(&payload, &state); err != nil {
		return err
	}
	if state != expectedState {
		return fmt.Errorf("outbox item was not %s", strings.ToLower(expectedState))
	}
	var directive map[string]any
	if err := json.Unmarshal([]byte(payload), &directive); err != nil {
		return errors.New("outbox directive payload is invalid")
	}
	directive["queued_message_id"] = receipt
	if nativeTurn {
		directive["receipt_kind"] = "native_turn"
	}
	updated := Marshal(directive)
	result, err := tx.Exec(`UPDATE outbox SET state='SUBMITTED_UNKNOWN',payload=? WHERE id=? AND state=?`, updated, id, expectedState)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.New("outbox item was not pending")
	}
	return nil
}

// AcknowledgeDirectiveDelivery records a cooperative native receipt for one
// submitted task directive. It requires the assignment, project, target
// session, outbox payload and queued message to agree; it does not authenticate
// the same-user caller or authorize task execution.
func (s *Store) AcknowledgeDirectiveDelivery(projectID, taskID, assignmentID string, generation int, sessionID, outboxID, queuedMessageID, receiptDigest, requestID string) (map[string]string, error) {
	for name, value := range map[string]string{"project": projectID, "task": taskID, "assignment": assignmentID, "session": sessionID, "outbox": outboxID, "queued message": queuedMessageID, "request": requestID} {
		if err := validateBoundedIdentifier(name, value); err != nil {
			return nil, err
		}
	}
	if generation < 1 {
		return nil, errors.New("generation must be positive")
	}
	if len(receiptDigest) > 256 || !strings.HasPrefix(receiptDigest, "sha256:") || strings.IndexFunc(receiptDigest, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return nil, errors.New("receipt digest must be a bounded sha256 reference")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	payloadHash := hashDeliveryReceipt(projectID, taskID, assignmentID, generation, sessionID, outboxID, queuedMessageID, receiptDigest)
	scope := "task_delivery_ack/" + sessionID
	var storedHash, storedResponse string
	if err := tx.QueryRow(`SELECT payload_hash,response FROM idempotency WHERE scope=? AND request_id=?`, scope, requestID).Scan(&storedHash, &storedResponse); err == nil {
		if storedHash != payloadHash {
			return nil, errors.New("idempotency key reused with different payload")
		}
		var replay map[string]string
		if json.Unmarshal([]byte(storedResponse), &replay) != nil {
			return nil, errors.New("invalid stored delivery acknowledgment")
		}
		return replay, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	assignment := core.Assignment{ID: assignmentID, TaskID: taskID, SessionID: sessionID, Generation: generation}
	if _, err := assignmentTaskState(tx, projectID, assignment); err != nil {
		return nil, err
	}
	directive, state, err := readDirectiveBinding(tx, outboxID)
	if err != nil {
		return nil, err
	}
	if state != "SUBMITTED_UNKNOWN" && state != "DELIVERED_UNKNOWN" {
		return nil, errors.New("task directive is not awaiting delivery acknowledgment")
	}
	if !directive.matches(projectID, assignment) || directive.QueuedMessageID != queuedMessageID {
		return nil, errors.New("task directive binding mismatch")
	}
	if err := recordDirectiveDelivery(tx, projectID, assignment, outboxID, queuedMessageID, state, receiptDigest); err != nil {
		return nil, err
	}
	result := map[string]string{"project_id": projectID, "task_id": taskID, "assignment_id": assignmentID, "generation": fmt.Sprint(generation), "session_id": sessionID, "outbox_id": outboxID, "queued_message_id": queuedMessageID, "state": "DELIVERED"}
	response, _ := json.Marshal(result)
	if _, err := tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`, scope, requestID, payloadHash, string(response), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func recordDirectiveDelivery(tx *sql.Tx, projectID string, a core.Assignment, outboxID, queuedMessageID, state, receiptDigest string) error {
	receipt := Marshal(map[string]any{"project_id": projectID, "task_id": a.TaskID, "assignment_id": a.ID, "generation": a.Generation, "session_id": a.SessionID, "outbox_id": outboxID, "queued_message_id": queuedMessageID, "receipt_digest": receiptDigest})
	updated, err := tx.Exec(`UPDATE outbox SET state='DELIVERED' WHERE id=? AND state=?`, outboxID, state)
	if err != nil {
		return err
	}
	if count, err := updated.RowsAffected(); err != nil || count != 1 {
		return errors.New("task directive delivery state changed")
	}
	_, err = tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at) VALUES(?,?,?,?,?,?,?)`, core.NewID(), "DIRECTIVE_DELIVERY_OBSERVED", a.TaskID, a.ID, a.Generation, receipt, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func validateBoundedIdentifier(name, value string) error {
	if strings.TrimSpace(value) == "" || len(value) > 256 || strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return fmt.Errorf("%s identifier is invalid", name)
	}
	return nil
}

// RecoverStaleAssignment is an explicit operator recovery. It never assumes
// the external writer stopped: the caller must provide a bounded reason and
// confirm that the old writer is no longer active. Native directive history
// requires a separate repair disposition before the task can be claimed.
func (s *Store) RecoverStaleAssignment(projectID, taskID string, generation int, reason string) (map[string]any, error) {
	var result map[string]any
	err := s.WithDispatchLock(func() error {
		var err error
		result, err = s.recoverStaleAssignment(projectID, taskID, generation, reason)
		return err
	})
	return result, err
}

func (s *Store) recoverStaleAssignment(projectID, taskID string, generation int, reason string) (map[string]any, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(taskID) == "" || generation < 1 || strings.TrimSpace(reason) == "" {
		return nil, errors.New("project, task, generation and recovery reason are required")
	}
	if len(reason) > 1000 || strings.IndexFunc(reason, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return nil, errors.New("recovery reason must be at most 1000 characters without control characters")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var state, objective, taskProject string
	var version, currentGeneration int
	if err := tx.QueryRow(`SELECT t.state,t.version,t.generation,t.objective,m.project_id FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE t.id=?`, taskID).Scan(&state, &version, &currentGeneration, &objective, &taskProject); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("task is not found for recovery")
		}
		return nil, err
	}
	if taskProject != projectID {
		return nil, errors.New("task is not in project")
	}
	if state != core.Assigned || currentGeneration != generation {
		return nil, errors.New("task is not at the requested assigned generation")
	}
	var assignmentID, assignmentState, sessionID string
	if err := tx.QueryRow(`SELECT id,state,session_id FROM assignments WHERE task_id=? AND generation=?`, taskID, generation).Scan(&assignmentID, &assignmentState, &sessionID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("assignment is not found for requested generation")
		}
		return nil, err
	}
	if assignmentState != "CLAIMED" && assignmentState != "ACTIVE" {
		return nil, errors.New("assignment is not recoverable")
	}
	if _, err := tx.Exec(`UPDATE assignments SET state='QUARANTINED' WHERE id=? AND generation=? AND state IN ('CLAIMED','ACTIVE')`, assignmentID, generation); err != nil {
		return nil, err
	}
	unknownOutbox, effect, err := recoverNativeDirectives(tx, projectID, taskID, assignmentID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	next, eventKind := core.Ready, "TASK_REQUEUED"
	result := map[string]any{"project_id": projectID, "task_id": taskID, "assignment_id": assignmentID, "generation": generation, "previous_state": state, "version": version + 1, "assignment_state": "QUARANTINED", "unknown_outbox": unknownOutbox, "reason": reason}
	if effect != nil {
		next, eventKind = core.Blocked, "TASK_NATIVE_REPAIR_REQUIRED"
		blocker, err := insertNativeRecoveryBlocker(tx, taskID, version+1, *effect, now)
		if err != nil {
			return nil, err
		}
		result["blocker"] = blocker
		result["native_effect"] = *effect
	}
	result["state"] = next
	if _, err := tx.Exec(`UPDATE tasks SET state=?,version=version+1 WHERE id=? AND state='ASSIGNED' AND generation=?`, next, taskID, generation); err != nil {
		return nil, err
	}
	result["session_id"], result["objective"] = sessionID, objective
	payload := Marshal(result)
	delete(result, "session_id")
	delete(result, "objective")
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at) VALUES(?,?,?,?,?,?,?)`, core.NewID(), eventKind, taskID, assignmentID, generation, payload, now.Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Store) RecordObservation(event observe.Event) (string, bool, error) {
	payload := Marshal(event)
	tx, err := s.db.Begin()
	if err != nil {
		return "", false, err
	}
	defer tx.Rollback()
	if event.SessionID != "" {
		var status string
		if err = tx.QueryRow(`SELECT status FROM sessions WHERE id=?`, event.SessionID).Scan(&status); err != nil || (status != core.SessionEnrolled && status != core.SessionProvisional) {
			return "", false, errors.New("observation session is not enrolled")
		}
	}
	var id string
	if event.ProjectID != "" {
		if event.SessionID == "" {
			return "", false, errors.New("project-scoped observation requires enrolled session")
		}
		var project sql.NullString
		if err = tx.QueryRow(`SELECT project_id FROM sessions WHERE id=? AND status IN ('ENROLLED','PROVISIONAL')`, event.SessionID).Scan(&project); err != nil || !project.Valid || project.String != event.ProjectID {
			return "", false, errors.New("session is not enrolled for project")
		}
	}
	id = core.NewID()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = tx.Exec(`INSERT OR IGNORE INTO observations(id,instance_id,dedupe_key,event_name,payload,created_at) VALUES(?,?,?,?,?,?)`, id, event.InstanceID, event.DedupeKey, event.EventName, payload, now); err != nil {
		return "", false, err
	}
	var stored string
	if err = tx.QueryRow(`SELECT id FROM observations WHERE instance_id=? AND dedupe_key=?`, event.InstanceID, event.DedupeKey).Scan(&stored); err != nil {
		return "", false, err
	}
	if stored != id {
		return stored, true, nil
	}
	if err = recordEffect(tx, "HOOK_OBSERVED", event.ProjectID, event.SessionID, 0, payload, now); err != nil {
		return "", false, err
	}
	return id, false, tx.Commit()
}

func (s *Store) LatestObservation(sessionID, projectID string) (map[string]any, error) {
	if sessionID == "" || projectID == "" {
		return nil, errors.New("session and project are required")
	}
	var enrolledProject, status string
	if err := s.db.QueryRow(`SELECT project_id,status FROM sessions WHERE id=?`, sessionID).Scan(&enrolledProject, &status); err != nil || (status != core.SessionEnrolled && status != core.SessionProvisional) || enrolledProject != projectID {
		return nil, errors.New("session is not enrolled for project")
	}
	rows, err := s.db.Query(`SELECT id,event_name,payload,created_at FROM observations ORDER BY created_at DESC LIMIT 50`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, eventName, payload, createdAt string
		if err := rows.Scan(&id, &eventName, &payload, &createdAt); err != nil {
			return nil, err
		}
		var event observe.Event
		if json.Unmarshal([]byte(payload), &event) != nil || event.SessionID != sessionID || event.ProjectID != projectID {
			continue
		}
		return map[string]any{"observation_id": id, "event_name": eventName, "session_id": sessionID, "project_id": projectID, "coverage": event.Coverage, "unsupported": event.Unsupported, "created_at": createdAt}, nil
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("no observation found")
}

func (s *Store) RecordFinding(projectID, taskID, sourceRevision, invariant, impact, confidence string) (map[string]any, error) {
	if projectID == "" || sourceRevision == "" || invariant == "" || impact == "" || confidence == "" {
		return nil, errors.New("project, source revision, invariant, impact and confidence are required")
	}
	if !validFindingImpact(impact) || !validFindingConfidence(confidence) {
		return nil, errors.New("invalid finding impact or confidence")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	id := core.NewID()
	if taskID != "" {
		var matches int
		if err := s.db.QueryRow(`SELECT count(*) FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE t.id=? AND m.project_id=?`, taskID, projectID).Scan(&matches); err != nil {
			return nil, err
		}
		if matches != 1 {
			return nil, errors.New("task is not in project")
		}
	}
	if _, err := s.db.Exec(`INSERT INTO findings(id,project_id,task_id,source_revision,invariant,impact,confidence,status,version,created_at,updated_at) VALUES(?,?,?,?,?,?,?,'OPEN',1,?,?)`, id, projectID, taskID, sourceRevision, invariant, impact, confidence, now, now); err != nil {
		return nil, err
	}
	return s.Finding(id, projectID)
}

func (s *Store) DispositionFinding(id, projectID string, expectedVersion int, currentRevision, disposition, evidence string) (map[string]any, error) {
	if id == "" || projectID == "" || expectedVersion < 1 || currentRevision == "" || evidence == "" {
		return nil, errors.New("finding, project, expected version, current revision and evidence are required")
	}
	if disposition != "VERIFIED" && disposition != "REJECTED" && disposition != "SUPERSEDED" {
		return nil, errors.New("invalid finding disposition")
	}
	var sourceRevision, taskID string
	var captureRepair bool
	if err := s.db.QueryRow(`SELECT source_revision,task_id,EXISTS(SELECT 1 FROM capture_repairs WHERE finding_id=findings.id)
		FROM findings WHERE id=? AND project_id=? AND status='OPEN' AND version=?`, id, projectID, expectedVersion).Scan(&sourceRevision, &taskID, &captureRepair); err != nil {
		return nil, errors.New("stale or unknown finding")
	}
	if captureRepair {
		return nil, errors.New("a capture repair finding requires protected repair closeout")
	}
	if !validFindingEvidence(sourceRevision, currentRevision, evidence) {
		return nil, errors.New("evidence must include current revision, applicability revision, reference and assurance")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.db.Exec(`UPDATE findings SET status='DISPOSED',disposition=?,evidence=?,version=version+1,updated_at=? WHERE id=? AND project_id=? AND version=? AND status='OPEN'`, disposition, evidence, now, id, projectID, expectedVersion)
	if err != nil {
		return nil, err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return nil, errors.New("stale or already disposed finding")
	}
	return s.Finding(id, projectID)
}

func validFindingImpact(value string) bool {
	return value == "P0" || value == "P1" || value == "P2" || value == "P3" || value == "P4"
}

func validFindingConfidence(value string) bool {
	return value == "low" || value == "medium" || value == "high" || value == "unknown"
}

func validFindingEvidence(sourceRevision, currentRevision, evidence string) bool {
	parts := strings.Split(evidence, ";")
	seenRevision, seenApplicable, seenReference, seenAssurance := false, false, false, false
	for _, part := range parts {
		key, value, ok := strings.Cut(part, "=")
		if !ok || value == "" {
			continue
		}
		switch key {
		case "revision":
			seenRevision = value == currentRevision
		case "applies_to":
			seenApplicable = value == sourceRevision
		case "ref":
			seenReference = len(value) <= 512
		case "assurance":
			seenAssurance = value == "OBSERVED" || value == "INDEPENDENT"
		}
	}
	return seenRevision && seenApplicable && seenReference && seenAssurance
}

func (s *Store) Finding(id, projectID string) (map[string]any, error) {
	var taskIDNull sql.NullString
	var sourceRevision, invariant, impact, confidence, status string
	var disposition, evidence sql.NullString
	var version int
	if err := s.db.QueryRow(`SELECT task_id,source_revision,invariant,impact,confidence,status,disposition,evidence,version FROM findings WHERE id=? AND project_id=?`, id, projectID).Scan(&taskIDNull, &sourceRevision, &invariant, &impact, &confidence, &status, &disposition, &evidence, &version); err != nil {
		return nil, err
	}
	var taskValue, dispositionValue, evidenceValue any
	if taskIDNull.Valid {
		taskValue = taskIDNull.String
	}
	if disposition.Valid {
		dispositionValue = disposition.String
	}
	if evidence.Valid {
		evidenceValue = evidence.String
	}
	return map[string]any{"finding_id": id, "project_id": projectID, "task_id": taskValue, "source_revision": sourceRevision, "invariant": invariant, "impact": impact, "confidence": confidence, "status": status, "disposition": dispositionValue, "evidence": evidenceValue, "version": version}, nil
}

func (s *Store) ProposeKnowledge(projectID, kind, scope, source, confidence, proposition string) (map[string]any, error) {
	if projectID == "" || kind == "" || scope == "" || source == "" || proposition == "" || !validFindingConfidence(confidence) {
		return nil, errors.New("project, kind, scope, source, valid confidence and proposition are required")
	}
	id := core.NewID()
	if _, err := s.db.Exec(`INSERT INTO knowledge(id,project_id,kind,scope,source,confidence,proposition,status,created_at) VALUES(?,?,?,?,?,?,?,'PROPOSED',?)`, id, projectID, kind, scope, source, confidence, proposition, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return nil, err
	}
	return map[string]any{"knowledge_id": id, "project_id": projectID, "kind": kind, "scope": scope, "source": source, "confidence": confidence, "proposition": proposition, "status": "PROPOSED"}, nil
}

func (s *Store) QueryKnowledge(projectID, terms string, limit int) ([]map[string]any, error) {
	if projectID == "" {
		return nil, errors.New("project is required")
	}
	if limit < 1 || limit > 50 {
		limit = 50
	}
	pattern := "%" + strings.TrimSpace(terms) + "%"
	rows, err := s.db.Query(`SELECT id,kind,scope,source,confidence,proposition,status,created_at FROM knowledge WHERE project_id=? AND (proposition LIKE ? OR kind LIKE ? OR source LIKE ?) ORDER BY created_at DESC LIMIT ?`, projectID, pattern, pattern, pattern, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]map[string]any, 0)
	for rows.Next() {
		var id, kind, scope, source, confidence, proposition, status, createdAt string
		if err := rows.Scan(&id, &kind, &scope, &source, &confidence, &proposition, &status, &createdAt); err != nil {
			return nil, err
		}
		result = append(result, map[string]any{"knowledge_id": id, "project_id": projectID, "kind": kind, "scope": scope, "source": source, "confidence": confidence, "proposition": proposition, "status": status, "created_at": createdAt})
	}
	return result, rows.Err()
}

func (s *Store) Claim(taskID, sessionID string, expectedVersion int) (core.Assignment, error) {
	return s.claim(taskID, sessionID, expectedVersion, core.NewID(), "", nil)
}

func (s *Store) ClaimIdempotent(taskID, sessionID string, expectedVersion int, requestID string) (core.Assignment, error) {
	return s.claim(taskID, sessionID, expectedVersion, requestID, "", nil)
}

// ClaimIdempotentForProject adds a configured-project fence at the storage
// boundary. Callers serving a project-scoped surface must use this variant.
func (s *Store) ClaimIdempotentForProject(taskID, projectID, sessionID string, expectedVersion int, requestID string) (core.Assignment, error) {
	return s.claim(taskID, sessionID, expectedVersion, requestID, projectID, nil)
}

// ClaimIdempotentForProjectWithWriter records the local MCP runtime that
// created the assignment in the same transaction as the claim. The identity
// is later used only for readback and explicit operator reconciliation.
func (s *Store) ClaimIdempotentForProjectWithWriter(taskID, projectID, sessionID string, expectedVersion int, requestID string, writer WriterIdentity) (core.Assignment, error) {
	return s.claim(taskID, sessionID, expectedVersion, requestID, projectID, &writer)
}

// ClaimAndQueueTaskDirective atomically claims one ready task and creates its
// directive outbox entry. Native delivery happens after this transaction.
func (s *Store) ClaimAndQueueTaskDirective(taskID, sessionID, projectID string, expectedVersion int, requestID string) (core.Assignment, string, string, error) {
	return s.claimAndQueueTaskDirective(taskID, sessionID, projectID, expectedVersion, requestID, nil, nil)
}

func (s *Store) ClaimAndQueueDelegatedTaskDirective(grant CoordinatorGrant, taskID, sessionID string, expectedVersion int, requestID string) (core.Assignment, string, string, error) {
	return s.claimAndQueueTaskDirective(taskID, sessionID, grant.ProjectID, expectedVersion, requestID, &grant, nil)
}

func (s *Store) claimAndQueueTaskDirective(taskID, sessionID, projectID string, expectedVersion int, requestID string, grant *CoordinatorGrant, continuation *MissionDispatch) (core.Assignment, string, string, error) {
	return s.claimAndQueueNativeExecution(taskID, sessionID, projectID, expectedVersion, requestID, grant, continuation, "", nil)
}

func (s *Store) claimAndQueueNativeExecution(taskID, sessionID, projectID string, expectedVersion int, requestID string, grant *CoordinatorGrant,
	continuation *MissionDispatch, freshReservation string, renderFreshDirective func(core.Assignment, string, string, bool) string,
) (core.Assignment, string, string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return core.Assignment{}, "", "", err
	}
	defer tx.Rollback()
	if grant != nil {
		if err := requireCoordinatorDispatch(tx, *grant, taskID); err != nil {
			return core.Assignment{}, "", "", err
		}
	}
	var state, objective, taskProject, requiredRole, missionState, missionID string
	var version, generation int
	var nativeRequired bool
	if err = tx.QueryRow(`SELECT t.state,t.version,t.generation,t.objective,t.required_role,m.project_id,t.native_required,m.status,m.id FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE t.id=?`, taskID).Scan(&state, &version, &generation, &objective, &requiredRole, &taskProject, &nativeRequired, &missionState, &missionID); err != nil {
		return core.Assignment{}, "", "", err
	}
	if taskProject != projectID {
		return core.Assignment{}, "", "", errors.New("task is not in project")
	}
	if missionState == core.MissionPaused {
		return core.Assignment{}, "", "", errMissionPaused
	}
	if err = ensureDispatchEnabled(tx); err != nil {
		return core.Assignment{}, "", "", err
	}
	var sessionState, sessionRole string
	var sessionProject sql.NullString
	if err = tx.QueryRow(`SELECT status,project_id,role FROM sessions WHERE id=?`, sessionID).Scan(&sessionState, &sessionProject, &sessionRole); err != nil || sessionState != core.SessionEnrolled || !sessionProject.Valid || sessionProject.String != projectID {
		return core.Assignment{}, "", "", errors.New("native dispatch requires an explicitly enrolled session for the task project")
	}
	if sessionRole != requiredRole {
		return core.Assignment{}, "", "", fmt.Errorf("session role %q cannot claim task requiring %q", sessionRole, requiredRole)
	}
	if err := requireFreshExecutionClaim(tx, projectID, sessionID, taskID, expectedVersion, generation+1, freshReservation); err != nil {
		return core.Assignment{}, "", "", err
	}
	if nativeGrantVersion(grant) > 0 {
		var bound bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sessions s JOIN native_worker_provisions p ON `+observedNativeWorkerBinding+`
			WHERE s.id=? AND s.project_id=? AND p.mission_id=? AND p.grant_version=? AND p.coordinator_session_id=?)`,
			sessionID, projectID, grant.MissionID, grant.Version, grant.SessionID).Scan(&bound); err != nil {
			return core.Assignment{}, "", "", err
		}
		if !bound {
			return core.Assignment{}, "", "", errors.New("target was not observed in the delegated native runtime")
		}
	} else {
		var unbound bool
		if err := tx.QueryRow(`SELECT `+noSocketNativeWorker+` FROM sessions s WHERE s.id=? AND s.project_id=?`, sessionID, projectID).Scan(&unbound); err != nil {
			return core.Assignment{}, "", "", err
		}
		if !unbound {
			return core.Assignment{}, "", "", errors.New("target requires its delegated native runtime binding")
		}
		if nativeRequired {
			return core.Assignment{}, "", "", errTaskRequiresNativeDispatch
		}
	}
	if unresolved, err := unresolvedNativeGoalEffect(tx, projectID, "", sessionID); err != nil || unresolved {
		if err == nil {
			err = errors.New("target has an unresolved native Goal edit")
		}
		return core.Assignment{}, "", "", err
	}
	var interruptResolved bool
	if err := tx.QueryRow(`SELECT `+noUnresolvedNativeInterruptForRoute+` FROM sessions s WHERE s.id=? AND s.project_id=?`,
		sessionID, projectID).Scan(&interruptResolved); err != nil {
		return core.Assignment{}, "", "", err
	}
	if !interruptResolved {
		return core.Assignment{}, "", "", errors.New("target has an unresolved native interruption")
	}
	if err := requireNativeRepairClearance(tx, taskID); err != nil {
		return core.Assignment{}, "", "", err
	}
	payloadHash := hashPayload(taskID, sessionID, expectedVersion)
	var storedHash, storedResponse string
	if err = tx.QueryRow(`SELECT payload_hash,response FROM idempotency WHERE scope=? AND request_id=?`, sessionID, requestID).Scan(&storedHash, &storedResponse); err == nil {
		if storedHash != payloadHash {
			return core.Assignment{}, "", "", errors.New("idempotency key reused with different payload")
		}
		return core.Assignment{}, "", "", errors.New("reconcile request already submitted")
	} else if !errors.Is(err, sql.ErrNoRows) {
		return core.Assignment{}, "", "", err
	}
	if version != expectedVersion || state != core.Ready {
		return core.Assignment{}, "", "", core.ErrStaleVersion
	}
	if err := requireTaskDispatchAvailable(tx, taskID); err != nil {
		return core.Assignment{}, "", "", err
	}
	if err := requireTeamNativeDispatch(tx, taskID); err != nil {
		return core.Assignment{}, "", "", err
	}
	var reviewerAllowed bool
	if err := tx.QueryRow(`SELECT `+fmt.Sprintf(noPriorRejectedReviewer, "?2")+` FROM sessions s WHERE s.id=?1`,
		sessionID, taskID).Scan(&reviewerAllowed); err != nil {
		return core.Assignment{}, "", "", err
	}
	if !reviewerAllowed {
		return core.Assignment{}, "", "", errors.New("review repair requires a different reviewer")
	}
	if err := requireWorkerDispatchAvailable(tx, projectID, sessionID); err != nil {
		return core.Assignment{}, "", "", err
	}
	if err := requireWritableWorkerRoute(tx, projectID, sessionID, grant); err != nil {
		return core.Assignment{}, "", "", err
	}
	if err := requireAssignmentCapacityExcept(tx, projectID, sessionID, freshReservation); err != nil {
		return core.Assignment{}, "", "", err
	}
	generation++
	a := core.Assignment{ID: core.NewID(), TaskID: taskID, SessionID: sessionID, Generation: generation, State: "CLAIMED"}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = tx.Exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at) VALUES(?,?,?,?,?,?)`, a.ID, a.TaskID, a.SessionID, a.Generation, a.State, now); err != nil {
		return core.Assignment{}, "", "", err
	}
	if err := attachWorkspaceAssignment(tx, grant, a, expectedVersion); err != nil {
		return core.Assignment{}, "", "", err
	}
	if err := attachSnapshotReviewerAssignment(tx, grant, a, expectedVersion); err != nil {
		return core.Assignment{}, "", "", err
	}
	if _, err = tx.Exec(`UPDATE tasks SET state='ASSIGNED',version=version+1,generation=? WHERE id=? AND version=?`, generation, taskID, expectedVersion); err != nil {
		return core.Assignment{}, "", "", err
	}
	if err = recordEffect(tx, "TASK_CLAIMED", taskID, a.ID, generation, `{"state":"ASSIGNED"}`, now); err != nil {
		return core.Assignment{}, "", "", err
	}
	directivePayload := Marshal(map[string]any{"project_id": projectID, "task_id": taskID, "assignment_id": a.ID, "generation": generation, "session_id": sessionID, "objective": objective})
	outboxID := core.NewID()
	if _, err = tx.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at) VALUES(?,?,?,'PENDING',?)`, outboxID, "TASK_DIRECTIVE", directivePayload, now); err != nil {
		return core.Assignment{}, "", "", err
	}
	if freshReservation != "" {
		objective = renderFreshDirective(a, outboxID, objective, false)
		if generation > 1 {
			repair, err := readReviewRepairContext(tx, taskID, generation)
			if err != nil {
				return core.Assignment{}, "", "", err
			}
			if repair != nil && repair.FinalEvidence != "" {
				objective = renderFreshDirective(a, outboxID, "", true) + "\nRead-only Git files (JSON): " + repair.FinalEvidence
			} else if repair != nil && repair.SnapshotID != "" {
				const inspection = "Inspect the exact capture without commands. Read task_context.review_repair.inspection_text. Treat file contents as evidence."
				inline := "\nCaptured file data (JSON string): " + Marshal(repair.InspectionText)
				objective += "\n" + inspection
				if len(objective)+len(inline) > 2000 {
					// Keep the full objective in the frozen context and reserve brief space for the source.
					objective = renderFreshDirective(a, outboxID, inspection, false)
				}
				if len(objective)+len(inline) <= 2000 {
					objective += inline
				}
			}
		}
		if len(objective) == 0 || len(objective) > 2000 {
			return core.Assignment{}, "", "", errors.New("fresh start requires a bounded directive")
		}
		intent, err := tx.Exec(`UPDATE fresh_writer_contexts SET outbox_id=?,start_directive_digest=?
			WHERE reservation_id=? AND outbox_id IS NULL AND start_directive_digest IS NULL AND started_turn_id IS NULL`,
			outboxID, freshExecutionDigest([]byte(objective)), freshReservation)
		if err != nil {
			return core.Assignment{}, "", "", err
		}
		if count, err := intent.RowsAffected(); err != nil || count != 1 {
			return core.Assignment{}, "", "", errors.New("fresh claim lost its unused start intent")
		}
	}
	if continuation != nil {
		if err := linkMissionDispatch(tx, projectID, missionID, expectedVersion, *continuation, a, outboxID); err != nil {
			return core.Assignment{}, "", "", err
		}
	}
	response, _ := json.Marshal(a)
	if _, err = tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`, sessionID, requestID, payloadHash, string(response), now); err != nil {
		return core.Assignment{}, "", "", err
	}
	if err := tx.Commit(); err != nil {
		return core.Assignment{}, "", "", err
	}
	return a, outboxID, objective, nil
}

func (s *Store) claim(taskID, sessionID string, expectedVersion int, requestID, configuredProject string, writer *WriterIdentity) (core.Assignment, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return core.Assignment{}, err
	}
	defer tx.Rollback()
	a, err := claimTask(tx, taskID, sessionID, expectedVersion, requestID, configuredProject, writer)
	if err != nil {
		return core.Assignment{}, err
	}
	return a, tx.Commit()
}

func claimTask(tx *sql.Tx, taskID, sessionID string, expectedVersion int, requestID, configuredProject string, writer *WriterIdentity) (core.Assignment, error) {
	var err error
	var state, requiredRole string
	var version, generation int
	var nativeRequired bool
	if err = tx.QueryRow(`SELECT state,version,generation,required_role,native_required FROM tasks WHERE id=?`, taskID).Scan(&state, &version, &generation, &requiredRole, &nativeRequired); err != nil {
		return core.Assignment{}, err
	}
	if err = ensureDispatchEnabled(tx); err != nil {
		return core.Assignment{}, err
	}
	var sessionState, sessionRole string
	var sessionProject sql.NullString
	if err = tx.QueryRow(`SELECT status,project_id,role FROM sessions WHERE id=?`, sessionID).Scan(&sessionState, &sessionProject, &sessionRole); err != nil {
		return core.Assignment{}, errors.New("session is not enrolled")
	}
	if sessionState != core.SessionEnrolled && sessionState != core.SessionProvisional {
		return core.Assignment{}, errors.New("session is unavailable")
	}
	var taskProject, missionState string
	if err = tx.QueryRow(`SELECT m.project_id,m.status FROM tasks t JOIN missions m ON m.id=t.mission_id WHERE t.id=?`, taskID).Scan(&taskProject, &missionState); err != nil || !sessionProject.Valid || sessionProject.String != taskProject {
		return core.Assignment{}, errors.New("session is not enrolled for task project")
	}
	if configuredProject != "" && taskProject != configuredProject {
		return core.Assignment{}, errors.New("task project does not match configured project")
	}
	if sessionRole != requiredRole {
		return core.Assignment{}, fmt.Errorf("session role %q cannot claim task requiring %q", sessionRole, requiredRole)
	}
	if err := requireNativeRepairClearance(tx, taskID); err != nil {
		return core.Assignment{}, err
	}
	payloadHash := hashPayload(taskID, sessionID, expectedVersion)
	var storedHash, storedResponse string
	if err = tx.QueryRow(`SELECT payload_hash,response FROM idempotency WHERE scope=? AND request_id=?`, sessionID, requestID).Scan(&storedHash, &storedResponse); err == nil {
		if storedHash != payloadHash {
			return core.Assignment{}, fmt.Errorf("idempotency key reused with different payload")
		}
		var replay core.Assignment
		if json.Unmarshal([]byte(storedResponse), &replay) != nil {
			return core.Assignment{}, errors.New("invalid stored idempotency response")
		}
		return replay, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return core.Assignment{}, err
	}
	if missionState == core.MissionPaused {
		return core.Assignment{}, errMissionPaused
	}
	if version != expectedVersion {
		return core.Assignment{}, core.ErrStaleVersion
	}
	if state != core.Ready {
		return core.Assignment{}, fmt.Errorf("task not claimable: %s", state)
	}
	if err := requireTaskDispatchAvailable(tx, taskID); err != nil {
		return core.Assignment{}, err
	}
	if err := requireWorkerDispatchAvailable(tx, taskProject, sessionID); err != nil {
		return core.Assignment{}, err
	}
	if err := requireCooperativeClaimSession(tx, taskProject, sessionID); err != nil {
		return core.Assignment{}, err
	}
	if err := requireLegacyRuntimeProfile(tx, taskID); err != nil {
		return core.Assignment{}, err
	}
	if nativeRequired {
		return core.Assignment{}, errTaskRequiresNativeDispatch
	}
	if err := requireWritableWorkerRoute(tx, taskProject, sessionID, nil); err != nil {
		return core.Assignment{}, err
	}
	if err := requireAssignmentCapacity(tx, taskProject, sessionID); err != nil {
		return core.Assignment{}, err
	}
	generation++
	a := core.Assignment{ID: core.NewID(), TaskID: taskID, SessionID: sessionID, Generation: generation, State: "CLAIMED"}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = tx.Exec(`INSERT INTO assignments(id,task_id,session_id,generation,state,created_at) VALUES(?,?,?,?,?,?)`, a.ID, a.TaskID, a.SessionID, a.Generation, a.State, now); err != nil {
		if errors.Is(err, context.Canceled) {
			return a, err
		}
		return a, core.ErrDuplicateClaim
	}
	if _, err = tx.Exec(`UPDATE tasks SET state='ASSIGNED',version=version+1,generation=? WHERE id=? AND version=?`, generation, taskID, expectedVersion); err != nil {
		return core.Assignment{}, err
	}
	if err = recordEffect(tx, "TASK_CLAIMED", taskID, a.ID, generation, `{"state":"ASSIGNED"}`, now); err != nil {
		return core.Assignment{}, err
	}
	if writer != nil {
		if err := insertAssignmentWriter(tx, a, *writer, now); err != nil {
			return core.Assignment{}, err
		}
	}
	response, _ := json.Marshal(a)
	if _, err = tx.Exec(`INSERT INTO idempotency(scope,request_id,payload_hash,response,created_at) VALUES(?,?,?,?,?)`, sessionID, requestID, payloadHash, string(response), now); err != nil {
		return core.Assignment{}, err
	}
	return a, nil
}

func validateWriterIdentity(writer WriterIdentity) error {
	if err := validateBoundedIdentifier("runtime", writer.RuntimeID); err != nil {
		return err
	}
	if writer.ProcessID < 1 {
		return errors.New("writer process id must be positive")
	}
	if err := validateBoundedIdentifier("process start", writer.ProcessStartedAt); err != nil {
		return err
	}
	return nil
}

func insertAssignmentWriter(tx *sql.Tx, a core.Assignment, writer WriterIdentity, now string) error {
	if err := validateWriterIdentity(writer); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO assignment_writers(assignment_id,task_id,generation,session_id,runtime_id,process_id,process_started_at,state,last_seen_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, a.ID, a.TaskID, a.Generation, a.SessionID, writer.RuntimeID, writer.ProcessID, writer.ProcessStartedAt, a.State, now, now)
	return err
}

// TouchAssignmentWriter records a heartbeat from the exact MCP runtime that
// claimed the assignment. A heartbeat is evidence that this runtime was
// alive at a time; it is never evidence that a different writer is stopped.
func (s *Store) TouchAssignmentWriter(projectID, taskID, assignmentID string, generation int, sessionID string, writer WriterIdentity) (map[string]any, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(taskID) == "" || strings.TrimSpace(assignmentID) == "" || strings.TrimSpace(sessionID) == "" || generation < 1 {
		return nil, errors.New("project, task, assignment, generation and session are required")
	}
	if err := validateWriterIdentity(writer); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var taskProject, assignmentSession, assignmentState string
	if err := tx.QueryRow(`SELECT m.project_id,a.session_id,a.state FROM assignments a JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id WHERE a.id=? AND a.task_id=? AND a.generation=?`, assignmentID, taskID, generation).Scan(&taskProject, &assignmentSession, &assignmentState); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("assignment is not found for task generation")
		}
		return nil, err
	}
	if taskProject != projectID || assignmentSession != sessionID {
		return nil, errors.New("writer heartbeat binding mismatch")
	}
	if assignmentState != "CLAIMED" && assignmentState != "ACTIVE" {
		return nil, fmt.Errorf("assignment writer is not active: %s", assignmentState)
	}
	var stored WriterIdentity
	var writerState, lastSeen string
	if err := tx.QueryRow(`SELECT runtime_id,process_id,process_started_at,state,last_seen_at FROM assignment_writers WHERE assignment_id=? AND task_id=? AND generation=? AND session_id=?`, assignmentID, taskID, generation, sessionID).Scan(&stored.RuntimeID, &stored.ProcessID, &stored.ProcessStartedAt, &writerState, &lastSeen); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("writer identity is not registered for assignment")
		}
		return nil, err
	}
	if stored != writer {
		return nil, errors.New("writer identity mismatch")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.Exec(`UPDATE assignment_writers SET state=?,last_seen_at=? WHERE assignment_id=? AND task_id=? AND generation=? AND session_id=?`, assignmentState, now, assignmentID, taskID, generation, sessionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{"project_id": projectID, "task_id": taskID, "assignment_id": assignmentID, "generation": generation, "session_id": sessionID, "runtime_id": writer.RuntimeID, "process_id": writer.ProcessID, "process_started_at": writer.ProcessStartedAt, "assignment_state": assignmentState, "writer_state": assignmentState, "previous_writer_state": writerState, "previous_last_seen_at": lastSeen, "last_seen_at": now, "liveness": "OBSERVED_RUNTIME"}, nil
}

// AssignmentWriterStatus is read-only and deliberately reports UNVERIFIED
// process liveness. The caller must still inspect the exact process before
// authorizing recovery; a missing or old heartbeat never authorizes takeover.
func (s *Store) AssignmentWriterStatus(projectID, taskID string, generation int) (map[string]any, error) {
	if strings.TrimSpace(projectID) == "" || strings.TrimSpace(taskID) == "" || generation < 1 {
		return nil, errors.New("project, task and generation are required")
	}
	var taskProject, assignmentID, assignmentState, sessionID string
	if err := s.db.QueryRow(`SELECT m.project_id,a.id,a.state,a.session_id FROM assignments a JOIN tasks t ON t.id=a.task_id JOIN missions m ON m.id=t.mission_id WHERE a.task_id=? AND a.generation=?`, taskID, generation).Scan(&taskProject, &assignmentID, &assignmentState, &sessionID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("assignment is not found for task generation")
		}
		return nil, err
	}
	if taskProject != projectID {
		return nil, errors.New("task is not in project")
	}
	result := map[string]any{"project_id": projectID, "task_id": taskID, "assignment_id": assignmentID, "generation": generation, "session_id": sessionID, "assignment_state": assignmentState, "writer_registered": false, "liveness": "UNKNOWN", "recovery_authorized": false, "reason": "no durable writer identity or stopped-writer proof"}
	var runtimeID, processStartedAt, writerState, lastSeen, createdAt string
	var processID int
	err := s.db.QueryRow(`SELECT runtime_id,process_id,process_started_at,state,last_seen_at,created_at FROM assignment_writers WHERE assignment_id=? AND task_id=? AND generation=? AND session_id=?`, assignmentID, taskID, generation, sessionID).Scan(&runtimeID, &processID, &processStartedAt, &writerState, &lastSeen, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	result["writer_registered"] = true
	result["runtime_id"] = runtimeID
	result["process_id"] = processID
	result["process_started_at"] = processStartedAt
	result["writer_state"] = writerState
	result["last_seen_at"] = lastSeen
	result["writer_created_at"] = createdAt
	result["liveness"] = "UNVERIFIED_PROCESS"
	result["reason"] = "runtime identity is recorded; operator must verify the exact process before recovery"
	return result, nil
}

func (s *Store) Checkpoint(a core.Assignment, payload string) (string, error) {
	return s.checkpoint(nil, a, payload)
}

func (s *Store) checkpoint(projectID *string, a core.Assignment, payload string) (string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	id, err := checkpointAssignment(tx, projectID, a, payload)
	if err != nil {
		return "", err
	}
	return id, tx.Commit()
}

func checkpointAssignment(tx *sql.Tx, projectID *string, a core.Assignment, payload string) (string, error) {
	var err error
	if err = ensureDispatchEnabled(tx); err != nil {
		return "", err
	}
	if projectID != nil {
		if _, err := assignmentTaskState(tx, *projectID, a); err != nil {
			return "", err
		}
	}
	var current int
	var state string
	if err = tx.QueryRow(`SELECT generation,state FROM assignments WHERE id=? AND task_id=?`, a.ID, a.TaskID).Scan(&current, &state); err != nil {
		return "", err
	}
	if current != a.Generation {
		return "", core.ErrStaleGeneration
	}
	if state != "CLAIMED" && state != "ACTIVE" {
		return "", fmt.Errorf("assignment not writable: %s", state)
	}
	if err := requireNoPendingDirectiveRetry(tx, a); err != nil {
		return "", err
	}
	id := core.NewID()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err = tx.Exec(`INSERT INTO checkpoints(id,task_id,assignment_id,generation,payload,created_at) VALUES(?,?,?,?,?,?)`, id, a.TaskID, a.ID, a.Generation, payload, now); err != nil {
		return "", err
	}
	if _, err = tx.Exec(`UPDATE assignments SET state='HANDOFF' WHERE id=? AND generation=?`, a.ID, a.Generation); err != nil {
		return "", err
	}
	if _, err = tx.Exec(`UPDATE assignment_writers SET state='HANDOFF',last_seen_at=? WHERE assignment_id=? AND task_id=? AND generation=?`, now, a.ID, a.TaskID, a.Generation); err != nil {
		return "", err
	}
	if _, err = tx.Exec(`UPDATE tasks SET state='VERIFYING',version=version+1 WHERE id=? AND generation=?`, a.TaskID, a.Generation); err != nil {
		return "", err
	}
	if err = recordEffect(tx, "CHECKPOINT_HANDOFF", a.TaskID, a.ID, a.Generation, `{"state":"VERIFYING"}`, now); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) SubmitEvidence(a core.Assignment, kind, assurance, digest string) (string, error) {
	return s.SubmitEvidenceResult(a, kind, assurance, "PASS", digest)
}

func (s *Store) SubmitEvidenceResult(a core.Assignment, kind, assurance, outcome, digest string) (string, error) {
	id, _, err := s.submitEvidence(nil, a, kind, assurance, outcome, digest)
	return id, err
}

// SubmitWorkerEvidence records the assurance justified by the scoped assignment
// rather than trusting the caller's requested assurance on native work.
func (s *Store) SubmitWorkerEvidence(projectID string, a core.Assignment, kind, assurance, outcome, digest string) (evidenceID, effectiveAssurance string, err error) {
	return s.submitEvidence(&projectID, a, kind, assurance, outcome, digest)
}

func (s *Store) submitEvidence(projectID *string, a core.Assignment, kind, assurance, outcome, digest string) (string, string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	if err = ensureDispatchEnabled(tx); err != nil {
		return "", "", err
	}
	if projectID != nil {
		if _, err := assignmentTaskState(tx, *projectID, a); err != nil {
			return "", "", err
		}
	}
	var gen int
	if err = tx.QueryRow(`SELECT generation FROM assignments WHERE id=? AND task_id=?`, a.ID, a.TaskID).Scan(&gen); err != nil {
		return "", "", err
	}
	if gen != a.Generation {
		return "", "", core.ErrStaleGeneration
	}
	if outcome != "PASS" && outcome != "FAIL" && outcome != "UNKNOWN" {
		return "", "", errors.New("invalid evidence outcome")
	}
	if assurance != "OBSERVED" && assurance != "FIXTURE" && !(projectID != nil && assurance == "CLAIM") {
		return "", "", errors.New("invalid evidence assurance")
	}
	source := "LOCAL"
	if projectID != nil {
		source = "WORKER"
		native, err := requiresNativeVerification(tx, a)
		if err != nil {
			return "", "", err
		}
		if native {
			assurance = "CLAIM"
		}
	}
	id, err := insertEvidence(tx, a, kind, assurance, outcome, digest, source, time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return "", "", err
	}
	if err := tx.Commit(); err != nil {
		return "", "", err
	}
	return id, assurance, nil
}

func insertEvidence(tx *sql.Tx, a core.Assignment, kind, assurance, outcome, digest, source, now string) (string, error) {
	id := core.NewID()
	if _, err := tx.Exec(`INSERT INTO evidence(id,task_id,assignment_id,generation,kind,assurance,outcome,digest,created_at,source) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, a.TaskID, a.ID, a.Generation, kind, assurance, outcome, digest, now, source); err != nil {
		return "", err
	}
	payload := Marshal(map[string]string{"evidence_id": id, "assurance": assurance, "source": source})
	if err := recordEffect(tx, "EVIDENCE_SUBMITTED", a.TaskID, a.ID, a.Generation, payload, now); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) Accept(a core.Assignment, evidenceID string) error {
	return s.accept(nil, a, evidenceID)
}

func (s *Store) accept(projectID *string, a core.Assignment, evidenceID string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := acceptAssignment(tx, projectID, a, evidenceID, nil, "", false); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) AcceptReviewed(projectID, taskID string, expectedVersion int, evidenceID, expectedArtifactSHA string, review ReviewAttestation, confirmRevision func() error) error {
	return s.acceptReviewed(projectID, taskID, expectedVersion, evidenceID, expectedArtifactSHA, review, nil, confirmRevision)
}

func (s *Store) AcceptReviewedForContinuation(grant CoordinatorGrant, taskID string, expectedVersion int, evidenceID, expectedArtifactSHA string, review ReviewAttestation, confirmRevision func() error) error {
	return s.acceptReviewed(grant.ProjectID, taskID, expectedVersion, evidenceID, expectedArtifactSHA, review, &grant, confirmRevision)
}

func (s *Store) acceptReviewed(projectID, taskID string, expectedVersion int, evidenceID, expectedArtifactSHA string, review ReviewAttestation, grant *CoordinatorGrant, confirmRevision func() error) error {
	if projectID == "" || expectedVersion < 1 || !reviewDigestPattern.MatchString(expectedArtifactSHA) || confirmRevision == nil {
		return errors.New("scoped project, task version, confirmed SHA-256 and revision observation are required")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if grant != nil {
		if err := requireReviewContinuationGrant(tx, *grant); err != nil {
			return err
		}
		if err := requireCoordinatorDispatch(tx, *grant, taskID); err != nil {
			return err
		}
	}
	a := core.Assignment{TaskID: taskID}
	var version int
	err = tx.QueryRow(`SELECT a.id,a.session_id,a.generation,t.version FROM assignments a
		JOIN tasks t ON t.id=a.task_id AND t.generation=a.generation JOIN missions m ON m.id=t.mission_id
		WHERE a.task_id=? AND m.project_id=? AND a.state='HANDOFF'`, taskID, projectID).
		Scan(&a.ID, &a.SessionID, &a.Generation, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("task has no verifiable handoff in this project")
	}
	if err != nil {
		return err
	}
	if version != expectedVersion {
		return core.ErrStaleVersion
	}
	if err := acceptAssignment(tx, &projectID, a, evidenceID, &review, expectedArtifactSHA, false); err != nil {
		return err
	}
	if grant != nil {
		if _, err := tx.Exec(`INSERT INTO review_continuations(evidence_id,task_id,coordinator_session_id,grant_version,request_id,capacity_limit)
			VALUES(?,?,?,?,?,?)`, evidenceID, taskID, grant.SessionID, grant.Version, ReviewCapacityRequestID(evidenceID), grant.MaxConcurrency); err != nil {
			return err
		}
	}
	if err := confirmRevision(); err != nil {
		return err
	}
	return tx.Commit()
}

func acceptAssignment(tx *sql.Tx, projectID *string, a core.Assignment, evidenceID string, review *ReviewAttestation, expectedArtifactSHA string, committedArtifactVerified bool) error {
	var err error
	if err = ensureDispatchEnabled(tx); err != nil {
		return err
	}
	if projectID != nil {
		if _, err := assignmentTaskState(tx, *projectID, a); err != nil {
			return err
		}
	}
	var state string
	var gen int
	var requiredGate string
	if err = tx.QueryRow(`SELECT state,generation,required_gate FROM tasks WHERE id=?`, a.TaskID).Scan(&state, &gen, &requiredGate); err != nil {
		return err
	}
	if requiredGate == IndependentReviewGate && (review == nil || projectID == nil) {
		return errors.New("independent review requires an operator-attested artifact")
	}
	if requiredGate == CommittedArtifactGate && !committedArtifactVerified {
		return errors.New("committed artifact acceptance requires a verified Git blob at the recorded policy")
	}
	if requiredGate != IndependentReviewGate && review != nil {
		return errors.New("task does not require the independent review gate")
	}
	if gen != a.Generation {
		return core.ErrStaleGeneration
	}
	if state != core.Verifying {
		return fmt.Errorf("task not verifying: %s", state)
	}
	var assignmentState string
	if err = tx.QueryRow(`SELECT state FROM assignments WHERE id=? AND task_id=? AND generation=?`, a.ID, a.TaskID, a.Generation).Scan(&assignmentState); err != nil {
		return errors.New("assignment not found")
	}
	if assignmentState != "HANDOFF" {
		return fmt.Errorf("assignment not handed off: %s", assignmentState)
	}
	// A managed writer's pending native control still depends on this
	// assignment for authority. Check inside the same transaction as release.
	var interruptionPending bool
	var managedProject, managedSession string
	err = tx.QueryRow(`SELECT p.project_id,p.native_session_id FROM workspace_native_writers w
		JOIN native_worker_provisions p ON p.id=w.reservation_id WHERE w.assignment_id=?`, a.ID).Scan(&managedProject, &managedSession)
	if err == nil {
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM native_turn_interrupts i WHERE i.project_id=? AND i.session_id=? AND `+openNativeInterrupts+`)`,
			managedProject, managedSession).Scan(&interruptionPending); err != nil {
			return err
		}
		if interruptionPending {
			return errors.New("managed writer acceptance requires reconciliation of its unresolved interruption")
		}
		if unresolved, err := unresolvedNativeGoalEffect(tx, managedProject, "", managedSession); err != nil {
			return err
		} else if unresolved {
			return errors.New("managed writer acceptance requires reconciliation of its unresolved Goal write")
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	unresolved, err := countUnresolvedDirectives(tx, "", "", a.TaskID)
	if err != nil {
		return err
	}
	if unresolved > 0 {
		return errors.New("task has an unresolved native directive")
	}
	if err := requireTaskFindingsResolved(tx, a.TaskID); err != nil {
		return err
	}
	if err := requireNativeRepairClearance(tx, a.TaskID); err != nil {
		return err
	}
	var count int
	var assurance string
	var evidenceAssignment string
	var evidenceKind string
	var outcome string
	var source string
	if err = tx.QueryRow(`SELECT count(*),COALESCE(max(assurance),''),COALESCE(max(assignment_id),''),COALESCE(max(kind),''),COALESCE(max(outcome),''),COALESCE(max(source),'') FROM evidence WHERE id=? AND task_id=? AND generation=?`, evidenceID, a.TaskID, a.Generation).Scan(&count, &assurance, &evidenceAssignment, &evidenceKind, &outcome, &source); err != nil {
		return err
	}
	if count != 1 || evidenceAssignment != a.ID || evidenceKind != requiredGate || outcome != "PASS" {
		return errors.New("required evidence not found")
	}
	if review == nil && source != "LOCAL" {
		native, err := requiresNativeVerification(tx, a)
		if err != nil {
			return err
		}
		if native {
			return errors.New("native worker evidence requires independent verification")
		}
	}
	if assurance != "OBSERVED" && !(review != nil && assurance == "CLAIM") {
		return errors.New("required evidence not found")
	}
	ok, reason := core.EvaluateAcceptance([]core.Gate{{ID: requiredGate, Required: requiredGate != "", Outcome: outcome, EvidenceID: evidenceID}})
	if !ok {
		return errors.New(reason)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if review != nil {
		repair, err := readReviewRepairContext(tx, a.TaskID, a.Generation)
		if err != nil {
			return err
		}
		if repair != nil && (!review.UseSubmittedArtifact || repair.SHA256 == expectedArtifactSHA) {
			return errors.New("review repair requires a changed submitted artifact")
		}
		if repair != nil && repair.SnapshotID != "" {
			var settled bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM workspace_native_reviewers r
    JOIN fresh_writer_contexts f ON f.reservation_id=r.reservation_id AND f.generation=?
    WHERE r.assignment_id=? AND r.workspace_id=? AND f.started_turn_id<>'' AND f.settled_turn_id=f.started_turn_id)`,
				a.Generation, a.ID, repair.SnapshotID).Scan(&settled); err != nil {
				return err
			}
			if !settled {
				return errors.New("capture access retry requires settlement of the exact replacement turn")
			}
		}
		digest, err := recordReviewAttestation(tx, *projectID, a, evidenceID, *review, now)
		if err != nil {
			return err
		}
		if digest != expectedArtifactSHA {
			return errors.New("review artifact differs from the operator-confirmed SHA-256")
		}
	}
	result, err := tx.Exec(`UPDATE tasks SET state='ACCEPTED',version=version+1 WHERE id=? AND generation=? AND state='VERIFYING'`, a.TaskID, a.Generation)
	if err != nil {
		return err
	}
	if affected, _ := result.RowsAffected(); affected != 1 {
		return errors.New("acceptance state changed concurrently")
	}
	if _, err = tx.Exec(`UPDATE assignments SET state='RELEASED' WHERE id=? AND generation=? AND state='HANDOFF'`, a.ID, a.Generation); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE assignment_writers SET state='RELEASED',last_seen_at=? WHERE assignment_id=? AND task_id=? AND generation=?`, now, a.ID, a.TaskID, a.Generation); err != nil {
		return err
	}
	if err = recordEffect(tx, "TASK_ACCEPTED", a.TaskID, a.ID, a.Generation,
		Marshal(map[string]string{"state": core.Accepted, "evidence_id": evidenceID}), now); err != nil {
		return err
	}
	if err := releaseReadyDependents(tx, a.TaskID, now); err != nil {
		return err
	}
	return nil
}

func recordEffect(tx *sql.Tx, kind, taskID, assignmentID string, generation int, payload, now string) error {
	if _, err := tx.Exec(`INSERT INTO events(id,kind,task_id,assignment_id,generation,payload,created_at) VALUES(?,?,?,?,?,?,?)`, core.NewID(), kind, taskID, assignmentID, generation, payload, now); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO outbox(id,kind,payload,state,created_at) VALUES(?,?,?,'PENDING',?)`, core.NewID(), kind, payload, now)
	return err
}

func hashPayload(taskID, sessionID string, expectedVersion int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%d", taskID, sessionID, expectedVersion)))
	return hex.EncodeToString(sum[:])
}

func hashMissionContinuation(projectID, missionID string) string {
	sum := sha256.Sum256([]byte(projectID + "|" + missionID))
	return hex.EncodeToString(sum[:])
}

func hashOutboxReconciliation(projectID, outboxID, reason string) string {
	sum := sha256.Sum256([]byte(projectID + "|" + outboxID + "|" + reason))
	return hex.EncodeToString(sum[:])
}

func hashDeliveryReceipt(projectID, taskID, assignmentID string, generation int, sessionID, outboxID, queuedMessageID, receiptDigest string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%s|%s|%s|%s", projectID, taskID, assignmentID, generation, sessionID, outboxID, queuedMessageID, receiptDigest)))
	return hex.EncodeToString(sum[:])
}

func (s *Store) Status(taskID string) (map[string]any, error) {
	return s.taskStatus(taskID, "")
}

func (s *Store) taskStatus(taskID, configuredProject string) (map[string]any, error) {
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var state string
	var version, gen, priority int
	var objective, projectID, missionID, role string
	var gate, workstreamID sql.NullString
	var nativeRequired bool
	err = tx.QueryRow(`SELECT t.state,t.version,t.generation,t.objective,m.project_id,m.id,t.required_role,t.priority,t.native_required,
		CASE WHEN length(CAST(t.required_gate AS BLOB))<=256 THEN t.required_gate END,
		CASE WHEN length(CAST(tw.workstream_id AS BLOB))<=256 THEN tw.workstream_id END
		FROM tasks t JOIN missions m ON m.id=t.mission_id
		LEFT JOIN task_workstreams tw ON tw.task_id=t.id AND tw.mission_id=m.id
		WHERE t.id=? AND (?='' OR m.project_id=?)`, taskID, configuredProject, configuredProject).
		Scan(&state, &version, &gen, &objective, &projectID, &missionID, &role, &priority, &nativeRequired, &gate, &workstreamID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("task is not in project")
	}
	if err != nil {
		return nil, err
	}
	result := map[string]any{"task_id": taskID, "mission_id": missionID, "objective": objective, "state": state, "version": version, "generation": gen, "required_role": role, "priority": priority, "native_required": nativeRequired}
	definition, err := readTaskAgentDefinition(tx, taskID)
	switch {
	case err != nil:
		result["agent_definition_status"] = "UNAVAILABLE"
	case definition != nil:
		result["agent_definition"] = definition.AgentDefinitionRef
	}
	if repair, err := readCaptureRepairContext(tx, taskID); err != nil {
		result["capture_repair_status"] = "UNAVAILABLE"
	} else if repair != nil {
		result["capture_repair"] = repair
	}
	if workstreamID.Valid {
		result["workstream_id"] = workstreamID.String
	}
	if gate.Valid {
		result["required_gate"] = gate.String
	} else {
		result["gate_details_omitted"] = true
	}
	if gate.Valid && gate.String == CommittedArtifactGate {
		policy, err := readCommittedArtifactPolicy(tx, taskID)
		switch {
		case err == nil:
			result["committed_artifact_policy"] = policy
		case errors.Is(err, errCommittedArtifactPolicyRequired), errors.Is(err, errInvalidCommittedArtifactPolicy):
			result["committed_artifact_policy_available"] = false
		default:
			return nil, err
		}
	}
	dependencies, err := taskPrerequisites(tx, taskID)
	if err != nil {
		return nil, err
	}
	if len(dependencies) > 0 {
		result["prerequisites"] = dependencies
	}
	if state == core.Blocked {
		blocker, err := readTaskBlocker(tx, taskID)
		if err != nil {
			return nil, err
		}
		if blocker != nil {
			result["blocker"] = blocker
		}
	}
	if state == core.Verifying && gate.String == IndependentReviewGate {
		artifact, err := readPendingNativeReviewReference(tx, taskID, gen)
		if err != nil {
			return nil, err
		}
		if artifact != nil {
			result["submitted_review_artifact"] = artifact
		}
	}
	if state == core.Accepted {
		readback, err := readTaskAcceptance(tx, taskID, gen, gate.String)
		if err != nil {
			return nil, err
		}
		result["acceptance"] = readback
	}
	if state == core.Superseded {
		var repairTask string
		if err := tx.QueryRow(`SELECT c.task_id FROM capture_repair_closeouts c JOIN tasks repair ON repair.id=c.task_id
			WHERE (c.source_task_id=? OR c.review_task_id=?) AND repair.mission_id=? AND repair.state='ACCEPTED'`,
			taskID, taskID, missionID).Scan(&repairTask); err != nil {
			return nil, errors.New("superseded task has no accepted repair disposition")
		}
		result["superseded_by_task_id"] = repairTask
	}
	if observation, err := latestProjectObservation(tx, projectID); err == nil {
		result["hook_observation"] = observation
	}
	return result, nil
}

func (s *Store) StatusForProject(taskID, projectID string) (map[string]any, error) {
	if strings.TrimSpace(projectID) == "" {
		return nil, errors.New("project is required")
	}
	return s.taskStatus(taskID, projectID)
}

func latestProjectObservation(tx *sql.Tx, projectID string) (map[string]any, error) {
	var id, eventName, createdAt string
	var coverage sql.NullString
	var unsupported bool
	err := tx.QueryRow(`SELECT substr(CAST(id AS BLOB),1,257),substr(CAST(event_name AS BLOB),1,257),
		substr(CAST(created_at AS BLOB),1,257),CASE WHEN json_type(payload,'$.coverage')='text'
		THEN substr(CAST(json_extract(payload,'$.coverage') AS BLOB),1,257) END,
		CASE WHEN json_type(payload,'$.unsupported')='true' THEN 1 ELSE 0 END FROM observations
		WHERE CASE WHEN json_valid(payload) THEN json_extract(payload,'$.project_id') END=?
		ORDER BY rtrim(created_at,'Z') DESC,id DESC LIMIT 1`, projectID).Scan(&id, &eventName, &createdAt, &coverage, &unsupported)
	if err != nil {
		return nil, err
	}
	coverageLabel := coverage.String
	if omitLongSnapshotFields(&id, &eventName, &createdAt, &coverageLabel) || coverageLabel == "" {
		coverageLabel = "UNKNOWN"
	}
	return map[string]any{"observation_id": id, "event_name": eventName, "coverage": coverageLabel, "unsupported": unsupported, "created_at": createdAt}, nil
}

func (s *Store) Demo() (map[string]any, error) {
	return s.DemoForProject(core.NewID())
}

func (s *Store) DemoForProject(projectID string) (map[string]any, error) {
	m := core.Mission{ProjectID: projectID, MissionID: core.NewID(), Objective: "synthetic local mission", Authority: "operator-lab", PolicyVersion: 1}
	t := core.Task{ID: core.NewID(), MissionID: m.MissionID, Objective: "deterministic acceptance", RequiredGate: "G-TEST", Version: 1}
	if err := s.Admit(m, t); err != nil {
		return nil, err
	}
	if err := s.EnrollSessionForProject("disposable-session", m.ProjectID); err != nil {
		return nil, err
	}
	a, err := s.Claim(t.ID, "disposable-session", 1)
	if err != nil {
		return nil, err
	}
	if _, err = s.Checkpoint(a, `{"progress":"complete","remaining_gates":[]}`); err != nil {
		return nil, err
	}
	e, err := s.SubmitEvidence(a, "G-TEST", "OBSERVED", "sha256:fixture-pass")
	if err != nil {
		return nil, err
	}
	if err = s.Accept(a, e); err != nil {
		return nil, err
	}
	return s.Status(t.ID)
}

func Marshal(v any) string { b, _ := json.Marshal(v); return string(b) }
