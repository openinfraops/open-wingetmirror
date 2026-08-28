package sources

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"intune-autopackager/internal/model"
)

type Resolver interface {
	ResolveDownload(ctx context.Context, src model.PackageSource) (string, []string, error)
}

type ProviderMux struct{}

func (ProviderMux) ResolveDownload(ctx context.Context, src model.PackageSource) (string, []string, error) {
	switch src.Type {
	case model.SourceTypeVendor, model.SourceTypeRemote, model.SourceTypeLocal:
		if src.URL == "" {
			return "", nil, fmt.Errorf("source %d has empty URL", src.ID)
		}
		return src.URL, []string{"direct URL from source catalog"}, nil
	case model.SourceTypeWinget:
		return resolveWinget(ctx, src)
	case model.SourceTypeStore:
		return "", []string{"store source selected: binary download is not exposed by Microsoft Store API for classic repackaging"}, nil
	default:
		if src.URL != "" {
			return src.URL, []string{"fallback to direct URL"}, nil
		}
		return "", nil, fmt.Errorf("unsupported source type: %s", src.Type)
	}
}

func resolveWinget(ctx context.Context, src model.PackageSource) (string, []string, error) {
	if src.URL != "" {
		return src.URL, []string{"winget source contains explicit URL"}, nil
	}
	if src.Identifier == "" {
		return "", nil, fmt.Errorf("winget source %d has empty identifier", src.ID)
	}

	if _, err := exec.LookPath("winget"); err != nil {
		return "", nil, fmt.Errorf("winget not found in PATH and no direct URL configured")
	}

	cmd := exec.CommandContext(ctx, "winget", "show", "--id", src.Identifier, "--accept-source-agreements")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", nil, fmt.Errorf("winget show failed: %w: %s", err, strings.TrimSpace(string(output)))
	}

	url, ok := parseWingetInstallerURL(string(output))
	if !ok {
		return "", nil, fmt.Errorf("unable to parse installer URL from winget show output")
	}

	notes := []string{
		"resolved via winget show",
		fmt.Sprintf("winget id: %s", src.Identifier),
	}
	return url, notes, nil
}

func parseWingetInstallerURL(out string) (string, bool) {
	re := regexp.MustCompile(`(?im)^\s*Installer\s+Url\s*:\s*(\S+)\s*$`)
	matches := re.FindStringSubmatch(out)
	if len(matches) == 2 {
		return strings.TrimSpace(matches[1]), true
	}

	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(strings.ToLower(line), "installer") && strings.Contains(line, "http") {
			idx := strings.Index(line, "http")
			if idx > -1 {
				candidate := strings.TrimSpace(line[idx:])
				candidate = strings.TrimSuffix(candidate, ".")
				if strings.HasPrefix(candidate, "http://") || strings.HasPrefix(candidate, "https://") {
					return candidate, true
				}
			}
		}
	}

	return "", false
}

func GuessSetupFile(path string) string {
	base := filepath.Base(path)
	if strings.HasSuffix(strings.ToLower(base), ".msi") || strings.HasSuffix(strings.ToLower(base), ".exe") {
		return base
	}
	return ""
}
