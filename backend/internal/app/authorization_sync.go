package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

type authorizationSyncState struct {
	ManualRefs    []string
	GeneratedRefs []string
	DeniedRefs    []string
}

type authorizationDiffItem struct {
	ResourceType  string   `json:"resource_type"`
	ResourceName  string   `json:"resource_name"`
	CurrentRefs   []string `json:"current_refs"`
	ManualRefs    []string `json:"manual_refs"`
	GeneratedRefs []string `json:"generated_refs"`
	DesiredRefs   []string `json:"desired_refs"`
	DeniedRefs    []string `json:"denied_refs"`
	AddedRefs     []string `json:"added_refs"`
	RemovedRefs   []string `json:"removed_refs"`
}

func (a *App) loadAuthorizationPreviousState(ctx context.Context) (map[string]authorizationSyncState, error) {
	rows, err := a.db.QueryContext(ctx, `SELECT resource_type, resource_name, manual_refs, generated_refs, denied_refs FROM authorization_sync_state`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string]authorizationSyncState{}
	for rows.Next() {
		var resourceType, name, manualRaw, generatedRaw, deniedRaw string
		if err := rows.Scan(&resourceType, &name, &manualRaw, &generatedRaw, &deniedRaw); err != nil {
			return nil, err
		}
		state := authorizationSyncState{}
		if err := json.Unmarshal([]byte(manualRaw), &state.ManualRefs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(generatedRaw), &state.GeneratedRefs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(deniedRaw), &state.DeniedRefs); err != nil {
			return nil, err
		}
		result[strings.ToLower(strings.TrimSpace(resourceType))+"\x00"+strings.ToLower(strings.TrimSpace(name))] = state
	}
	return result, rows.Err()
}

func (a *App) authorizationSyncMeta(ctx context.Context) (resourceGroupSyncMeta, error) {
	var lastSuccess, updated sql.NullString
	var lastError string
	err := a.db.QueryRowContext(ctx, `SELECT CAST(last_success_at AS TEXT), last_error, CAST(updated_at AS TEXT) FROM authorization_sync_meta WHERE id = 1`).Scan(&lastSuccess, &lastError, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return resourceGroupSyncMeta{}, nil
	}
	if err != nil {
		return resourceGroupSyncMeta{}, err
	}
	meta := resourceGroupSyncMeta{LastError: lastError}
	if lastSuccess.Valid {
		if parsed, ok := parseDBTime(lastSuccess.String); ok {
			meta.LastSuccessAt = apiDateTimePtr(&parsed)
		}
	}
	if updated.Valid {
		if parsed, ok := parseDBTime(updated.String); ok {
			meta.UpdatedAt = apiDateTimePtr(&parsed)
		}
	}
	return meta, nil
}

func (a *App) recordAuthorizationSyncError(ctx context.Context, syncErr error) {
	message := ""
	if syncErr != nil {
		message = syncErr.Error()
	}
	now := dbTime(time.Now())
	_, _ = a.db.ExecContext(ctx, `
		INSERT INTO authorization_sync_meta(id, last_success_at, last_error, updated_at)
		VALUES (1, NULL, ?, ?)
		ON CONFLICT(id) DO UPDATE SET last_error = excluded.last_error, updated_at = excluded.updated_at
	`, message, now)
}

func accessResourceEntry(inventory []*resourceGroupUpstreamInventory, record resourceGroupUpstreamRecord) *resourceGroupUpstreamInventory {
	credentialID := strings.ToLower(strings.TrimSpace(record.CredentialID))
	fingerprint := strings.ToLower(strings.TrimSpace(record.Fingerprint))
	for _, item := range inventory {
		if credentialID != "" && strings.EqualFold(item.CredentialID, credentialID) {
			return item
		}
		if fingerprint != "" && strings.EqualFold(item.Fingerprint, fingerprint) && item.Assignable {
			return item
		}
	}
	return nil
}

func (a *App) accessAuthorizationDesired(ctx context.Context, cfg AppConfig, state accessState) (resourceAllowlistRules, map[string]bool, map[string]bool, map[string][]string, map[string][]string, error) {
	config, _, err := a.loadResourceGroupUpstreamConfig(ctx, cfg)
	if err != nil {
		return resourceAllowlistRules{}, nil, nil, nil, nil, err
	}
	inventory, err := inventoryResourceGroupsUpstreams(config)
	if err != nil {
		return resourceAllowlistRules{}, nil, nil, nil, nil, err
	}
	desired := resourceAllowlistRules{AuthFiles: map[string][]string{}, UpstreamAPIKeys: map[string][]string{}}
	managedAuth := map[string]bool{}
	managedUpstream := map[string]bool{}
	deniedAuth := map[string][]string{}
	deniedUpstream := map[string][]string{}
	for _, tag := range state.ResourceTags {
		resourceTagID := int(tag.ID)
		refs := accessAllowedRefs(state, []int{resourceTagID})
		denied := accessDeniedRefs(state, []int{resourceTagID})
		for _, name := range tag.AuthFiles {
			key := strings.ToLower(strings.TrimSpace(name))
			if key == "" {
				continue
			}
			managedAuth[key] = true
			desired.AuthFiles[key] = mergeRefSets(desired.AuthFiles[key], refs)
			deniedAuth[key] = mergeRefSets(deniedAuth[key], denied)
		}
		for _, record := range tag.Upstreams {
			entry := accessResourceEntry(inventory, record)
			if entry == nil {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(entry.CredentialID))
			if key == "" {
				key = strings.ToLower(strings.TrimSpace(entry.Key))
			}
			if key == "" {
				continue
			}
			managedUpstream[key] = true
			desired.UpstreamAPIKeys[key] = mergeRefSets(desired.UpstreamAPIKeys[key], refs)
			deniedUpstream[key] = mergeRefSets(deniedUpstream[key], denied)
		}
	}
	return desired, managedAuth, managedUpstream, deniedAuth, deniedUpstream, nil
}

func authorizationDiffs(current resourceAllowlistRules, next resourceAllowlistRules, previous map[string]authorizationSyncState, deniedAuth, deniedUpstream map[string][]string) []authorizationDiffItem {
	items := []authorizationDiffItem{}
	appendItems := func(resourceType string, currentRules, desiredRules map[string][]string) {
		keys := map[string]bool{}
		for key := range currentRules {
			keys[key] = true
		}
		for key := range desiredRules {
			keys[key] = true
		}
		for key := range previous {
			parts := strings.SplitN(key, "\x00", 2)
			if len(parts) == 2 && parts[0] == resourceType {
				keys[parts[1]] = true
			}
		}
		for key := range keys {
			currentRefs := normalizeResourceGroupRefs(currentRules[key])
			desiredRefs := normalizeResourceGroupRefs(desiredRules[key])
			prev := previous[resourceType+"\x00"+strings.ToLower(key)]
			manual := normalizeResourceGroupRefs(prev.ManualRefs)
			generated := normalizeResourceGroupRefs(prev.GeneratedRefs)
			added := differenceRefs(desiredRefs, currentRefs)
			removed := differenceRefs(currentRefs, desiredRefs)
			denied := deniedAuth[key]
			if resourceType == resourceGroupTypeUpstream {
				denied = deniedUpstream[key]
			}
			if len(added) == 0 && len(removed) == 0 && len(denied) == 0 {
				continue
			}
			items = append(items, authorizationDiffItem{ResourceType: resourceType, ResourceName: key, CurrentRefs: currentRefs, ManualRefs: manual, GeneratedRefs: generated, DesiredRefs: desiredRefs, DeniedRefs: normalizeResourceGroupRefs(denied), AddedRefs: added, RemovedRefs: removed})
		}
	}
	appendItems(resourceGroupTypeAuthFile, current.AuthFiles, next.AuthFiles)
	appendItems(resourceGroupTypeUpstream, current.UpstreamAPIKeys, next.UpstreamAPIKeys)
	sort.Slice(items, func(i, j int) bool {
		if items[i].ResourceType == items[j].ResourceType {
			return items[i].ResourceName < items[j].ResourceName
		}
		return items[i].ResourceType < items[j].ResourceType
	})
	return items
}

func differenceRefs(left, right []string) []string {
	set := map[string]bool{}
	for _, value := range right {
		set[strings.ToLower(strings.TrimSpace(value))] = true
	}
	result := []string{}
	for _, value := range left {
		normalized := strings.ToLower(strings.TrimSpace(value))
		if normalized != "" && !set[normalized] {
			result = append(result, normalized)
		}
	}
	return normalizeResourceGroupRefs(result)
}

func (a *App) syncAuthorizationAttempt(ctx context.Context, write bool) (resourceGroupSyncMeta, []authorizationDiffItem, error) {
	cfg, err := a.loadConfig(ctx)
	if err != nil {
		return resourceGroupSyncMeta{}, nil, err
	}
	state, err := a.loadAccessState(ctx)
	if err != nil {
		return resourceGroupSyncMeta{}, nil, err
	}
	previous, err := a.loadAuthorizationPreviousState(ctx)
	if err != nil {
		return resourceGroupSyncMeta{}, nil, err
	}
	resourcePreviousAuth, resourcePreviousUpstream, err := a.loadResourceGroupPreviousState(ctx)
	if err != nil {
		return resourceGroupSyncMeta{}, nil, err
	}
	externalAuth := map[string][]string{}
	for key, item := range resourcePreviousAuth {
		externalAuth[key] = item.GeneratedRefs
	}
	externalUpstream := map[string][]string{}
	for key, item := range resourcePreviousUpstream {
		externalUpstream[key] = item.GeneratedRefs
	}
	desired := resourceAllowlistRules{AuthFiles: map[string][]string{}, UpstreamAPIKeys: map[string][]string{}}
	managedAuth := map[string]bool{}
	managedUpstream := map[string]bool{}
	deniedAuth := map[string][]string{}
	deniedUpstream := map[string][]string{}
	if len(state.ResourceTags) > 0 && len(state.Policies) > 0 {
		desired, managedAuth, managedUpstream, deniedAuth, deniedUpstream, err = a.accessAuthorizationDesired(ctx, cfg, state)
		if err != nil {
			return resourceGroupSyncMeta{}, nil, err
		}
	}
	current, revision, err := a.loadResourceGroupAllowlists(ctx, cfg)
	if err != nil {
		return resourceGroupSyncMeta{}, nil, err
	}
	previousLegacy := map[string]resourceGroupSyncState{}
	for key, item := range previous {
		previousLegacy[key] = resourceGroupSyncState{ManualRefs: item.ManualRefs, GeneratedRefs: item.GeneratedRefs}
	}
	nextAuth, nextAuthState, authChanged := reconcileResourceGroupRulesWithExternal(current.AuthFiles, desired.AuthFiles, managedAuth, filterAuthorizationState(previousLegacy, resourceGroupTypeAuthFile), externalAuth)
	nextUpstream, nextUpstreamState, upstreamChanged := reconcileResourceGroupRulesWithExternal(current.UpstreamAPIKeys, desired.UpstreamAPIKeys, managedUpstream, filterAuthorizationState(previousLegacy, resourceGroupTypeUpstream), externalUpstream)
	nextRules := resourceAllowlistRules{AuthFiles: nextAuth, UpstreamAPIKeys: nextUpstream, Models: current.Models}
	diffs := authorizationDiffs(current, nextRules, previous, deniedAuth, deniedUpstream)
	if !write {
		return resourceGroupSyncMeta{}, diffs, nil
	}
	if authChanged || upstreamChanged {
		if err := a.putResourceGroupAllowlists(ctx, cfg, nextRules, revision); err != nil {
			return resourceGroupSyncMeta{}, diffs, err
		}
	}
	now := dbTime(time.Now())
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return resourceGroupSyncMeta{}, diffs, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM authorization_sync_state`); err != nil {
		return resourceGroupSyncMeta{}, diffs, err
	}
	insert := func(resourceType string, states map[string]resourceGroupSyncState, denied map[string][]string) error {
		for name, item := range states {
			manual, _ := json.Marshal(item.ManualRefs)
			generated, _ := json.Marshal(item.GeneratedRefs)
			deniedRaw, _ := json.Marshal(denied[name])
			if _, err := tx.ExecContext(ctx, `INSERT INTO authorization_sync_state(resource_type, resource_name, manual_refs, generated_refs, denied_refs, updated_at) VALUES (?, ?, ?, ?, ?, ?)`, resourceType, name, string(manual), string(generated), string(deniedRaw), now); err != nil {
				return err
			}
		}
		return nil
	}
	if err := insert(resourceGroupTypeAuthFile, nextAuthState, deniedAuth); err != nil {
		return resourceGroupSyncMeta{}, diffs, err
	}
	if err := insert(resourceGroupTypeUpstream, nextUpstreamState, deniedUpstream); err != nil {
		return resourceGroupSyncMeta{}, diffs, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO authorization_sync_meta(id, last_success_at, last_error, updated_at) VALUES (1, ?, '', ?) ON CONFLICT(id) DO UPDATE SET last_success_at = excluded.last_success_at, last_error = '', updated_at = excluded.updated_at`, now, now); err != nil {
		return resourceGroupSyncMeta{}, diffs, err
	}
	if err := tx.Commit(); err != nil {
		return resourceGroupSyncMeta{}, diffs, err
	}
	meta, err := a.authorizationSyncMeta(ctx)
	return meta, diffs, err
}

func filterAuthorizationState(previous map[string]resourceGroupSyncState, resourceType string) map[string]resourceGroupSyncState {
	result := map[string]resourceGroupSyncState{}
	prefix := resourceType + "\x00"
	for key, item := range previous {
		if strings.HasPrefix(key, prefix) {
			result[strings.TrimPrefix(key, prefix)] = item
		}
	}
	return result
}

func (a *App) syncAuthorizationPoliciesLocked(ctx context.Context) (resourceGroupSyncMeta, error) {
	meta, _, err := a.syncAuthorizationAttempt(ctx, true)
	if err != nil {
		a.recordAuthorizationSyncError(ctx, err)
	}
	return meta, err
}

func (a *App) authorizationPreview(ctx context.Context) ([]authorizationDiffItem, resourceGroupSyncMeta, error) {
	_, diffs, err := a.syncAuthorizationAttempt(ctx, false)
	meta, metaErr := a.authorizationSyncMeta(ctx)
	if err != nil {
		return nil, meta, err
	}
	if metaErr != nil {
		return nil, meta, metaErr
	}
	return diffs, meta, nil
}
