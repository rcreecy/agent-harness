package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"agent-harness/internal/core"
)

const maxSharedReviewBytes = 16 << 10

type SharedReviewArtifact struct {
	TaskID     string `json:"prerequisite_task_id"`
	ArtifactID string `json:"artifact_id"`
	SHA256     string `json:"sha256"`
	Text       string `json:"text"`
}

// ReadSharedReviewArtifact releases bounded text from an explicitly shared
// accepted prerequisite to its current, exact dependent assignment.
func (s *Store) ReadSharedReviewArtifact(project string, a core.Assignment, outbox, artifactID, root string) (SharedReviewArtifact, error) {
	if err := validateBoundedIdentifier("prerequisite artifact", artifactID); err != nil {
		return SharedReviewArtifact{}, err
	}
	var task DirectiveTaskContext
	if _, err := s.directiveStatus(project, a, outbox, true, &task); err != nil {
		return SharedReviewArtifact{}, err
	}
	for _, input := range task.Prerequisites {
		if input.Review == nil || input.Review.ID != artifactID || !input.Review.Shared {
			continue
		}
		content, err := readSharedReviewText(root, input.Review.Path, input.Review.SHA256)
		if err != nil {
			return SharedReviewArtifact{}, err
		}
		if _, err := s.DirectiveStatus(project, a, outbox); err != nil {
			return SharedReviewArtifact{}, err
		}
		return SharedReviewArtifact{TaskID: input.TaskID, ArtifactID: artifactID, SHA256: input.Review.SHA256, Text: content}, nil
	}
	return SharedReviewArtifact{}, errors.New("review artifact is not shared with this exact dependent assignment")
}

func readSharedReviewText(root, path, digest string) (string, error) {
	if !filepath.IsAbs(root) || !filepath.IsLocal(path) || filepath.Clean(path) == "." || strings.ContainsAny(path, ":\x00") || !reviewDigestPattern.MatchString(digest) {
		return "", errors.New("shared review artifact path or digest is invalid")
	}
	opened, err := os.OpenRoot(root)
	if err != nil {
		return "", errors.New("shared review artifact root is unavailable")
	}
	defer opened.Close()
	info, err := opened.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxSharedReviewBytes {
		return "", errors.New("shared review artifact must be a bounded regular file")
	}
	file, err := opened.Open(path)
	if err != nil {
		return "", errors.New("shared review artifact is unavailable")
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) || actual.Size() > maxSharedReviewBytes {
		return "", errors.New("shared review artifact changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSharedReviewBytes+1))
	if err != nil || len(data) > maxSharedReviewBytes || int64(len(data)) != actual.Size() || !utf8.Valid(data) || strings.ContainsRune(string(data), '\x00') {
		return "", errors.New("shared review artifact must be exact bounded UTF-8 text")
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return "", errors.New("shared review artifact bytes differ from the accepted digest")
	}
	return string(data), nil
}

// VerifyShareableReviewText lets the operator path validate the exact file
// before recording a sharing attestation.
func VerifyShareableReviewText(root, path, digest string) error {
	_, err := readSharedReviewText(root, path, digest)
	return err
}
