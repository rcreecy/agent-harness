package core

import "regexp"

// ProfileRuntime holds native runtime selectors. A zero field in a profile
// leaves that selector to the operator's delegated Codex configuration.
type ProfileRuntime struct {
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

var runtimeSelector = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

func (r ProfileRuntime) Valid() bool {
	for _, value := range []string{r.Provider, r.Model, r.ReasoningEffort} {
		if value != "" && !runtimeSelector.MatchString(value) {
			return false
		}
	}
	return true
}

func (r ProfileRuntime) Matches(observed ProfileRuntime) bool {
	return (r.Provider == "" || r.Provider == observed.Provider) &&
		(r.Model == "" || r.Model == observed.Model) &&
		(r.ReasoningEffort == "" || r.ReasoningEffort == observed.ReasoningEffort)
}
