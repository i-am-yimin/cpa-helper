package app

import "testing"

func TestRoutingDraftValidation(t *testing.T) {
	for _, content := range []string{"# empty", "routing: [", "[]", "a: 1\n---\na: 2", "routing: {}\nrouting: {}"} {
		if _, err := parseRoutingConfig(content); err == nil {
			t.Errorf("accepted invalid document %q", content)
		}
	}
	draft, err := parseRoutingConfig("routing: {strategy: weighted-round-robin}\nplugins: {enabled: true, configs: {cpa-group-scheduler: {enabled: true}}}")
	if err != nil || !draft.weighted() || !draft.groupEnabled() {
		t.Fatalf("configuration: %+v %v", draft, err)
	}
}
