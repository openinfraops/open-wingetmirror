package sources

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

type CatalogResult struct {
	Name    string `json:"name"`
	ID      string `json:"id"`
	Version string `json:"version"`
	Match   string `json:"match"`
}

type WingetPackageDetails struct {
	Name          string            `json:"name"`
	ID            string            `json:"id"`
	Version       string            `json:"version"`
	Publisher     string            `json:"publisher"`
	PublisherURL  string            `json:"publisher_url"`
	Homepage      string            `json:"homepage"`
	IconURL       string            `json:"icon_url,omitempty"`
	InstallerType string            `json:"installer_type"`
	InstallerURL  string            `json:"installer_url"`
	InstallerSHA  string            `json:"installer_sha256"`
	Raw           map[string]string `json:"raw"`
}

func SearchWinget(ctx context.Context, query string, limit int) ([]CatalogResult, error) {
	if strings.TrimSpace(query) == "" {
		return nil, fmt.Errorf("query is required")
	}
	if limit <= 0 || limit > 50 {
		limit = 10
	}

	if _, err := exec.LookPath("winget"); err != nil {
		return nil, fmt.Errorf("winget not found in PATH")
	}

	cmd := exec.CommandContext(
		ctx,
		"winget",
		"search",
		query,
		"--accept-source-agreements",
		"--source",
		"winget",
		"-n",
		fmt.Sprintf("%d", limit),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("winget search failed: %w: %s", err, strings.TrimSpace(string(out)))
	}

	ids := extractWingetIDs(string(out))
	results := make([]CatalogResult, 0, len(ids))
	for _, id := range ids {
		if len(results) >= limit {
			break
		}
		details, err := WingetShow(ctx, id)
		if err != nil {
			continue
		}
		results = append(results, CatalogResult{
			Name:    details.Name,
			ID:      details.ID,
			Version: details.Version,
		})
	}

	if len(results) > 0 {
		return results, nil
	}

	return parseWingetSearchTable(string(out)), nil
}

func WingetShow(ctx context.Context, id string) (WingetPackageDetails, error) {
	if strings.TrimSpace(id) == "" {
		return WingetPackageDetails{}, fmt.Errorf("id is required")
	}
	if _, err := exec.LookPath("winget"); err != nil {
		return WingetPackageDetails{}, fmt.Errorf("winget not found in PATH")
	}

	cmd := exec.CommandContext(
		ctx,
		"winget",
		"show",
		"--id",
		id,
		"--exact",
		"--accept-source-agreements",
		"--source",
		"winget",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return WingetPackageDetails{}, fmt.Errorf("winget show failed: %w: %s", err, strings.TrimSpace(string(out)))
	}

	return parseWingetShow(string(out), id), nil
}

func WingetInstallForce(ctx context.Context, id, sourceName string) (string, error) {
	if strings.TrimSpace(id) == "" {
		return "", fmt.Errorf("id is required")
	}
	if strings.TrimSpace(sourceName) == "" {
		sourceName = "intuneautorepo-https"
	}
	if _, err := exec.LookPath("winget"); err != nil {
		return "", fmt.Errorf("winget not found in PATH")
	}

	cmd := exec.CommandContext(
		ctx,
		"winget",
		"install",
		"--id",
		id,
		"--exact",
		"--source",
		sourceName,
		"--force",
		"--accept-source-agreements",
		"--accept-package-agreements",
		"--silent",
	)
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return trimmed, fmt.Errorf("winget install --force failed: %w: %s", err, trimmed)
	}

	return trimmed, nil
}

func parseWingetSearchTable(out string) []CatalogResult {
	results := make([]CatalogResult, 0)
	lines := strings.Split(out, "\n")
	sepRe := regexp.MustCompile(`\s{2,}`)

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "Name") || strings.HasPrefix(line, "---") {
			continue
		}
		parts := sepRe.Split(line, -1)
		if len(parts) < 2 {
			continue
		}

		res := CatalogResult{Name: strings.TrimSpace(parts[0]), ID: strings.TrimSpace(parts[1])}
		if len(parts) >= 3 {
			res.Version = strings.TrimSpace(parts[2])
		}
		if len(parts) >= 4 {
			res.Match = strings.TrimSpace(parts[3])
		}
		if res.Name == "" || res.ID == "" {
			continue
		}
		results = append(results, res)
	}

	return results
}

func extractWingetIDs(out string) []string {
	idRe := regexp.MustCompile(`\b[a-zA-Z0-9][a-zA-Z0-9._-]*\.[a-zA-Z0-9._-]+\b`)
	raw := idRe.FindAllString(out, -1)
	seen := map[string]bool{}
	ids := make([]string, 0)
	for _, item := range raw {
		candidate := strings.TrimSpace(item)
		if candidate == "" {
			continue
		}
		if strings.Contains(candidate, "://") {
			continue
		}
		if !hasLetter(candidate) {
			continue
		}
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		ids = append(ids, candidate)
	}
	return ids
}

func hasLetter(v string) bool {
	for _, r := range v {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

func parseWingetShow(out string, fallbackID string) WingetPackageDetails {
	d := WingetPackageDetails{ID: fallbackID, Raw: make(map[string]string)}

	firstLineRe := regexp.MustCompile(`^Found\s+(.+)\s+\[([^\]]+)\]$`)
	for _, raw := range strings.Split(out, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}

		if m := firstLineRe.FindStringSubmatch(line); len(m) == 3 {
			d.Name = strings.TrimSpace(m[1])
			d.ID = strings.TrimSpace(m[2])
			continue
		}

		idx := strings.Index(line, ":")
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		value := strings.TrimSpace(line[idx+1:])
		d.Raw[key] = value
	}

	if d.Name == "" {
		d.Name = fallbackID
	}
	d.Version = d.Raw["Version"]
	d.Publisher = d.Raw["Publisher"]
	d.PublisherURL = d.Raw["Publisher Url"]
	d.Homepage = d.Raw["Homepage"]
	d.IconURL = pickWingetIconURL(d.Raw)
	d.InstallerType = d.Raw["Installer Type"]
	d.InstallerURL = d.Raw["Installer Url"]
	d.InstallerSHA = d.Raw["Installer SHA256"]
	return d
}

func pickWingetIconURL(raw map[string]string) string {
	if len(raw) == 0 {
		return ""
	}
	for _, key := range []string{"Icon Url", "Icon URL", "Icon", "Logo Url", "Logo URL"} {
		v := strings.TrimSpace(raw[key])
		if strings.HasPrefix(strings.ToLower(v), "http://") || strings.HasPrefix(strings.ToLower(v), "https://") {
			return v
		}
	}

	for k, v := range raw {
		kLower := strings.ToLower(strings.TrimSpace(k))
		if !strings.Contains(kLower, "icon") && !strings.Contains(kLower, "logo") {
			continue
		}
		val := strings.TrimSpace(v)
		if strings.HasPrefix(strings.ToLower(val), "http://") || strings.HasPrefix(strings.ToLower(val), "https://") {
			return val
		}
	}

	return ""
}
