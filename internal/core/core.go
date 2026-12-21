package core

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	Pending    = "PENDING"
	Ready      = "READY"
	Assigned   = "ASSIGNED"
	Running    = "RUNNING"
	Verifying  = "VERIFYING"
	Accepted   = "ACCEPTED"
	Blocked    = "BLOCKED"
	Superseded = "SUPERSEDED"
)

const (
	MissionActive    = "ACTIVE"
	MissionCompleted = "COMPLETED"
	MissionBlocked   = "BLOCKED"
	MissionPaused    = "PAUSED"
)

const (
	SessionProvisional = "PROVISIONAL"
	SessionEnrolled    = "ENROLLED"
	SessionRetired     = "RETIRED"
)

const (
	RoleCoordinator    = "coordinator"
	RoleImplementation = "implementation"
	RoleReviewer       = "reviewer"
	RoleWatchdog       = "watchdog"
	RoleAcquisition    = "acquisition"
	RoleSecurity       = "security"
)

func NormalizeRole(role string) (string, error) {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "worker" {
		role = RoleImplementation
	}
	switch role {
	case RoleCoordinator, RoleImplementation, RoleReviewer, RoleWatchdog, RoleAcquisition, RoleSecurity:
		return role, nil
	default:
		return "", errors.New("invalid role")
	}
}

func ValidateRole(role string) error { _, err := NormalizeRole(role); return err }

var ErrStaleVersion = errors.New("stale version")
var ErrStaleGeneration = errors.New("stale generation")
var ErrInvalidTransition = errors.New("invalid state transition")
var ErrDuplicateClaim = errors.New("task already has an active assignment")

type Mission struct {
	ProjectID       string
	MissionID       string
	Objective       string
	Authority       string
	PolicyVersion   int
	MaxDispatches   int
	MaxRepairRounds int
}

type Task struct {
	ID             string
	MissionID      string
	Objective      string
	State          string
	Version        int
	Priority       int
	Dependencies   []string
	RequiredGate   string
	RequiredRole   string
	NativeRequired bool `json:"native_required,omitempty"`
}

type Assignment struct {
	ID         string
	TaskID     string
	SessionID  string
	Generation int
	State      string
}

type Gate struct {
	ID         string
	Required   bool
	Outcome    string
	EvidenceID string
}

func NewID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s", hex.EncodeToString(b[0:4]), hex.EncodeToString(b[4:6]), hex.EncodeToString(b[6:8]), hex.EncodeToString(b[8:10]), hex.EncodeToString(b[10:16]))
}

func ValidateTask(t Task) error {
	if strings.TrimSpace(t.ID) == "" || strings.TrimSpace(t.MissionID) == "" || strings.TrimSpace(t.Objective) == "" {
		return errors.New("task id, mission id and objective are required")
	}
	if utf8.RuneCountInString(t.Objective) > 1000 || strings.IndexFunc(t.Objective, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return errors.New("task objective must be at most 1000 characters without control characters")
	}
	if t.Version < 1 {
		return errors.New("task version must be positive")
	}
	return nil
}

func CanTransition(from, to string) bool {
	switch from {
	case Pending:
		return to == Ready || to == Blocked
	case Ready:
		return to == Assigned || to == Blocked
	case Assigned:
		return to == Running || to == Verifying || to == Blocked
	case Running:
		return to == Verifying || to == Blocked
	case Verifying:
		return to == Accepted || to == Ready || to == Blocked
	default:
		return false
	}
}

func EvaluateAcceptance(gates []Gate) (bool, string) {
	for _, g := range gates {
		if !g.Required {
			continue
		}
		if g.Outcome != "PASS" || strings.TrimSpace(g.EvidenceID) == "" {
			return false, "required gate is not proven PASS"
		}
	}
	return true, "all required gates passed"
}
