package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"intune-autopackager/internal/model"
)

func (s *SQLiteStore) ListApplicationCatalog(ctx context.Context) ([]model.ApplicationCatalogItem, error) {
	rows, err := s.db.QueryContext(
		ctx,
		`SELECT
			a.id,
			a.name,
			a.publisher,
			a.description,
			COALESCE(a.custom_icon_url, '') AS custom_icon_url,
			COALESCE((
				SELECT GROUP_CONCAT(DISTINCT av2.version)
				FROM application_versions av2
				JOIN package_sources psv ON psv.id = av2.source_id
				WHERE av2.app_id = a.id
			), '') AS versions,
			COUNT(DISTINCT ps.id) AS source_count,
			COALESCE((
				SELECT MAX(av2.created_at)
				FROM application_versions av2
				JOIN package_sources psv ON psv.id = av2.source_id
				WHERE av2.app_id = a.id
			), a.created_at) AS updated_at,
			COALESCE(wt.identifier, '') AS winget_id,
			COALESCE(wt.status, '') AS winget_status,
			COALESCE(wt.current_version, '') AS winget_current_version,
			COALESCE(wt.latest_version, '') AS winget_latest_version,
			COALESCE(wt.last_error, '') AS winget_error,
			COALESCE(wt.checked_at, '') AS winget_checked_at,
			CASE WHEN EXISTS (
				SELECT 1
				FROM package_sources ps2
				JOIN winget_repo_cache rc2 ON LOWER(rc2.identifier) = LOWER(ps2.identifier)
				WHERE ps2.app_id = a.id
			) THEN 1 ELSE 0 END AS winget_published,
			COALESCE((
				SELECT rc3.version
				FROM package_sources ps3
				JOIN winget_repo_cache rc3 ON LOWER(rc3.identifier) = LOWER(ps3.identifier)
				WHERE ps3.app_id = a.id
				ORDER BY rc3.updated_at DESC
				LIMIT 1
			), '') AS winget_repo_version,
			COALESCE((
				SELECT rc4.metadata_json
				FROM package_sources ps4
				JOIN winget_repo_cache rc4 ON LOWER(rc4.identifier) = LOWER(ps4.identifier)
				WHERE ps4.app_id = a.id
				ORDER BY rc4.updated_at DESC
				LIMIT 1
			), '') AS winget_repo_metadata_json
		 FROM applications a
		 LEFT JOIN package_sources ps ON ps.app_id = a.id
		 LEFT JOIN app_winget_tracking wt ON wt.app_id = a.id
		 GROUP BY a.id, a.name, a.publisher, a.description, a.created_at
		 ORDER BY a.name`,
	)
	if err != nil {
		return nil, fmt.Errorf("list application catalog: %w", err)
	}
	defer rows.Close()

	items := make([]model.ApplicationCatalogItem, 0)
	for rows.Next() {
		var item model.ApplicationCatalogItem
		var versionsCSV sql.NullString
		var wingetPublishedInt int
		var wingetRepoMetadataJSON string
		if err := rows.Scan(
			&item.AppID,
			&item.Name,
			&item.Publisher,
			&item.Description,
			&item.CustomIconURL,
			&versionsCSV,
			&item.SourceCount,
			&item.UpdatedAt,
			&item.WingetID,
			&item.WingetStatus,
			&item.WingetCurrent,
			&item.WingetLatest,
			&item.WingetError,
			&item.WingetChecked,
			&wingetPublishedInt,
			&item.WingetRepoVersion,
			&wingetRepoMetadataJSON,
		); err != nil {
			return nil, fmt.Errorf("scan catalog item: %w", err)
		}
		item.WingetPublished = wingetPublishedInt != 0
		item.WingetIconURL = extractWingetIconURLFromMetadataJSON(wingetRepoMetadataJSON)
		item.Versions = splitVersions(versionsCSV.String)
		if len(item.Versions) > 0 {
			item.LatestVersion = item.Versions[len(item.Versions)-1]
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func extractWingetIconURLFromMetadataJSON(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" {
		return ""
	}

	var payload struct {
		IconURL string            `json:"icon_url"`
		Raw     map[string]string `json:"raw"`
	}
	if err := json.Unmarshal([]byte(v), &payload); err != nil {
		return ""
	}

	if looksLikeURL(payload.IconURL) {
		return strings.TrimSpace(payload.IconURL)
	}

	for k, val := range payload.Raw {
		kLower := strings.ToLower(strings.TrimSpace(k))
		if !strings.Contains(kLower, "icon") && !strings.Contains(kLower, "logo") {
			continue
		}
		if looksLikeURL(val) {
			return strings.TrimSpace(val)
		}
	}

	return ""
}

func looksLikeURL(v string) bool {
	s := strings.ToLower(strings.TrimSpace(v))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func splitVersions(csv string) []string {
	if strings.TrimSpace(csv) == "" {
		return []string{}
	}
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, p := range parts {
		v := strings.TrimSpace(p)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}
