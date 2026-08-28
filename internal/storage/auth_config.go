package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) ListAuthSourceConfigs(ctx context.Context) ([]model.AuthSourceConfig, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT source, is_enabled, settings_json, updated_at FROM auth_source_configs ORDER BY source`)
	if err != nil {
		return nil, fmt.Errorf("list auth source configs: %w", err)
	}
	defer rows.Close()

	items := make([]model.AuthSourceConfig, 0)
	for rows.Next() {
		var cfg model.AuthSourceConfig
		var enabled int
		var settingsJSON string
		if err := rows.Scan(&cfg.Source, &enabled, &settingsJSON, &cfg.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan auth source config: %w", err)
		}
		cfg.IsEnabled = enabled == 1
		cfg.Settings = map[string]string{}
		if strings.TrimSpace(settingsJSON) != "" {
			_ = json.Unmarshal([]byte(settingsJSON), &cfg.Settings)
		}
		items = append(items, cfg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ensureRequiredAuthSourceConfigs(items), nil
}

func (s *SQLiteStore) UpsertAuthSourceConfig(ctx context.Context, source string, enabled bool, settings map[string]string) error {
	normalized := strings.ToLower(strings.TrimSpace(source))
	if normalized != model.AuthSourceLocal && normalized != model.AuthSourceSAMLv2 {
		return fmt.Errorf("source must be local or samlv2")
	}
	if settings == nil {
		settings = map[string]string{}
	}
	if normalized == model.AuthSourceLocal {
		settings = map[string]string{}
	}
	blob, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("marshal settings: %w", err)
	}

	_, err = s.db.ExecContext(
		ctx,
		`INSERT INTO auth_source_configs(source, is_enabled, settings_json, updated_at)
		 VALUES(?, ?, ?, CURRENT_TIMESTAMP)
		 ON CONFLICT(source) DO UPDATE SET
		   is_enabled = excluded.is_enabled,
		   settings_json = excluded.settings_json,
		   updated_at = CURRENT_TIMESTAMP`,
		normalized,
		boolToInt(enabled),
		string(blob),
	)
	if err != nil {
		return fmt.Errorf("upsert auth source config: %w", err)
	}
	return nil
}

func ensureRequiredAuthSourceConfigs(items []model.AuthSourceConfig) []model.AuthSourceConfig {
	foundLocal := false
	foundSAML := false
	for _, item := range items {
		if item.Source == model.AuthSourceLocal {
			foundLocal = true
		}
		if item.Source == model.AuthSourceSAMLv2 {
			foundSAML = true
		}
	}
	if !foundLocal {
		items = append(items, model.AuthSourceConfig{Source: model.AuthSourceLocal, IsEnabled: true, Settings: map[string]string{}})
	}
	if !foundSAML {
		items = append(items, model.AuthSourceConfig{Source: model.AuthSourceSAMLv2, IsEnabled: false, Settings: map[string]string{}})
	}
	return items
}
