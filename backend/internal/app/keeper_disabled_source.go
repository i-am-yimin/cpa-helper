package app

import "context"

// Source is recorded only on a real transition. The quota and manual latches
// remain authoritative for routing. Diagnostic messages can change independently.
func (a *App) recordKeeperDisabledSource(ctx context.Context, name, provider, source string) error {
	if source == "" {
		_, err := a.db.ExecContext(ctx, `DELETE FROM keeper_disabled_sources WHERE auth_name = ?`, name)
		return err
	}
	_, err := a.db.ExecContext(ctx, `INSERT INTO keeper_disabled_sources (auth_name, provider, source)
		VALUES (?, ?, ?) ON CONFLICT(auth_name) DO UPDATE SET
		provider = excluded.provider, source = excluded.source`, name, provider, source)
	return err
}

func (a *App) attachKeeperDisabledSources(ctx context.Context, accounts []keeperAccount) error {
	disabled := make(map[string]*keeperAccount)
	for i := range accounts {
		if accounts[i].Disabled {
			disabled[accounts[i].Name] = &accounts[i]
		}
	}
	if len(disabled) == 0 {
		return nil
	}
	rows, err := a.db.QueryContext(ctx, `SELECT auth_name, provider, source FROM keeper_disabled_sources`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, provider, source string
		if err := rows.Scan(&name, &provider, &source); err != nil {
			return err
		}
		if account := disabled[name]; account != nil && account.Provider == provider {
			account.DisabledSource = source
		}
	}
	return rows.Err()
}
