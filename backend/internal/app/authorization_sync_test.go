package app

import (
	"reflect"
	"testing"
)

func TestAuthorizationDiffsExposeCurrentDesiredAndDeniedRefs(t *testing.T) {
	current := resourceAllowlistRules{
		AuthFiles: map[string][]string{
			"team.json": {"manual", "old-user"},
		},
		UpstreamAPIKeys: map[string][]string{
			"upstream-one": {"manual"},
		},
	}
	next := resourceAllowlistRules{
		AuthFiles: map[string][]string{
			"team.json": {"manual", "new-user"},
		},
		UpstreamAPIKeys: map[string][]string{
			"upstream-one": {"manual", "new-user"},
		},
	}
	previous := map[string]authorizationSyncState{
		resourceGroupTypeAuthFile + "\x00team.json": {
			ManualRefs:    []string{"manual"},
			GeneratedRefs: []string{"old-user"},
		},
	}
	deniedAuth := map[string][]string{"team.json": {"blocked-user"}}
	deniedUpstream := map[string][]string{"upstream-one": {"blocked-user"}}

	items := authorizationDiffs(current, next, previous, deniedAuth, deniedUpstream)
	if len(items) != 2 {
		t.Fatalf("diff item count = %d, items = %#v", len(items), items)
	}
	if items[0].ResourceType != resourceGroupTypeAuthFile || items[1].ResourceType != resourceGroupTypeUpstream {
		t.Fatalf("diff ordering = %#v", items)
	}
	if !reflect.DeepEqual(items[0].CurrentRefs, []string{"manual", "old-user"}) || !reflect.DeepEqual(items[0].DesiredRefs, []string{"manual", "new-user"}) {
		t.Fatalf("auth current/desired = %#v", items[0])
	}
	if !reflect.DeepEqual(items[0].AddedRefs, []string{"new-user"}) || !reflect.DeepEqual(items[0].RemovedRefs, []string{"old-user"}) {
		t.Fatalf("auth added/removed = %#v", items[0])
	}
	if !reflect.DeepEqual(items[0].DeniedRefs, []string{"blocked-user"}) {
		t.Fatalf("auth denied refs = %#v", items[0].DeniedRefs)
	}
	if !reflect.DeepEqual(items[1].DeniedRefs, []string{"blocked-user"}) {
		t.Fatalf("upstream denied refs = %#v", items[1].DeniedRefs)
	}
}
