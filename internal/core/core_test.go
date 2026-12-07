package core

import "testing"

func TestTransitionsAndAcceptance(t *testing.T) {
	for _, tc := range [][2]string{{Pending, Ready}, {Ready, Assigned}, {Assigned, Running}, {Running, Verifying}, {Verifying, Accepted}} {
		if !CanTransition(tc[0], tc[1]) {
			t.Fatalf("expected %s -> %s", tc[0], tc[1])
		}
	}
	if CanTransition(Ready, Accepted) {
		t.Fatal("illegal transition accepted")
	}
	if ok, _ := EvaluateAcceptance([]Gate{{ID: "G", Required: true, Outcome: "PASS", EvidenceID: "E"}}); !ok {
		t.Fatal("gate should pass")
	}
	if ok, _ := EvaluateAcceptance([]Gate{{ID: "G", Required: true, Outcome: "PASS"}}); ok {
		t.Fatal("missing evidence should block")
	}
}

func TestNormalizeRoleCanonicalizesLegacyAndOperatorInput(t *testing.T) {
	for input, want := range map[string]string{" worker ": RoleImplementation, "IMPLEMENTATION": RoleImplementation, "reviewer": RoleReviewer} {
		got, err := NormalizeRole(input)
		if err != nil || got != want {
			t.Fatalf("NormalizeRole(%q)=%q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := NormalizeRole("unknown"); err == nil {
		t.Fatal("unknown role accepted")
	}
}
