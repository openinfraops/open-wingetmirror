package sources

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const wingetMirrorRootDir = "data/winget-mirror"

func MirrorRootDir() string {
	return wingetMirrorRootDir
}

func MirrorRelativePath(identifier, version, installerURL string) string {
	id := sanitizePathSegment(identifier)
	if id == "" {
		id = "unknown"
	}
	ver := sanitizePathSegment(version)
	if ver == "" {
		ver = "unknown"
	}
	name := installerFileName(installerURL)
	if name == "" {
		name = id + "-" + ver + ".bin"
	}
	return path.Join(id, ver, name)
}

func MirrorInstaller(ctx context.Context, details WingetPackageDetails) (string, string, error) {
	installerURL := strings.TrimSpace(details.InstallerURL)
	if installerURL == "" {
		return "", "", fmt.Errorf("installer url is empty for %s", strings.TrimSpace(details.ID))
	}

	rel := MirrorRelativePath(details.ID, details.Version, installerURL)
	fullPath := filepath.Join(wingetMirrorRootDir, filepath.FromSlash(rel))

	expectedSHA := strings.ToLower(strings.TrimSpace(details.InstallerSHA))
	if info, err := os.Stat(fullPath); err == nil && !info.IsDir() {
		actualSHA, hashErr := fileSHA256(fullPath)
		if hashErr == nil {
			if expectedSHA == "" || strings.EqualFold(expectedSHA, actualSHA) {
				if isPortableArchive(details.InstallerType, installerURL) {
					exePath, err := ensurePortableExecutable(fullPath, details.ID)
					if err != nil {
						return "", "", err
					}
					exeSHA, err := fileSHA256(exePath)
					if err != nil {
						return "", "", fmt.Errorf("hash extracted portable executable: %w", err)
					}
					exeRel, err := relativeMirrorPath(exePath)
					if err != nil {
						return "", "", err
					}
					return exeRel, exeSHA, nil
				}
				return rel, actualSHA, nil
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		return "", "", fmt.Errorf("create mirror directory: %w", err)
	}

	tmpPath := fullPath + ".tmp"
	_ = os.Remove(tmpPath)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, installerURL, nil)
	if err != nil {
		return "", "", fmt.Errorf("build download request: %w", err)
	}

	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("download installer: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", fmt.Errorf("download installer failed: http %d", resp.StatusCode)
	}

	f, err := os.Create(tmpPath)
	if err != nil {
		return "", "", fmt.Errorf("create mirror temp file: %w", err)
	}

	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, h), resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("write mirror file: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("close mirror file: %w", closeErr)
	}

	actualSHA := strings.ToLower(hex.EncodeToString(h.Sum(nil)))
	if expectedSHA != "" && !strings.EqualFold(expectedSHA, actualSHA) {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("sha256 mismatch for %s: expected %s got %s", details.ID, expectedSHA, actualSHA)
	}

	if err := os.Rename(tmpPath, fullPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", fmt.Errorf("move mirror file: %w", err)
	}

	if isPortableArchive(details.InstallerType, installerURL) {
		exePath, err := ensurePortableExecutable(fullPath, details.ID)
		if err != nil {
			return "", "", err
		}
		exeSHA, err := fileSHA256(exePath)
		if err != nil {
			return "", "", fmt.Errorf("hash extracted portable executable: %w", err)
		}
		exeRel, err := relativeMirrorPath(exePath)
		if err != nil {
			return "", "", err
		}
		return exeRel, exeSHA, nil
	}

	return rel, actualSHA, nil
}

func isPortableArchive(installerType, installerURL string) bool {
	t := strings.ToLower(strings.TrimSpace(installerType))
	u := strings.ToLower(strings.TrimSpace(installerURL))
	return (strings.Contains(t, "portable") || strings.Contains(t, "zip")) && strings.HasSuffix(u, ".zip")
}

func ensurePortableExecutable(zipPath, identifier string) (string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", fmt.Errorf("open portable archive: %w", err)
	}
	defer zr.Close()

	preferredName := strings.ToLower(portableExeNameFromIdentifier(identifier))
	var selected *zip.File

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		base := strings.ToLower(filepath.Base(f.Name))
		if preferredName != "" && base == preferredName {
			selected = f
			break
		}
	}

	if selected == nil {
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			if strings.HasSuffix(strings.ToLower(filepath.Base(f.Name)), ".exe") {
				selected = f
				break
			}
		}
	}

	if selected == nil {
		return "", fmt.Errorf("portable archive has no executable for %s", strings.TrimSpace(identifier))
	}

	destName := sanitizePathSegment(filepath.Base(selected.Name))
	if !strings.HasSuffix(strings.ToLower(destName), ".exe") {
		destName += ".exe"
	}
	destPath := filepath.Join(filepath.Dir(zipPath), destName)

	in, err := selected.Open()
	if err != nil {
		return "", fmt.Errorf("open entry %s: %w", selected.Name, err)
	}
	defer in.Close()

	out, err := os.Create(destPath)
	if err != nil {
		return "", fmt.Errorf("create extracted executable: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return "", fmt.Errorf("write extracted executable: %w", err)
	}
	if err := out.Close(); err != nil {
		return "", fmt.Errorf("close extracted executable: %w", err)
	}

	return destPath, nil
}

func relativeMirrorPath(fullPath string) (string, error) {
	rel, err := filepath.Rel(wingetMirrorRootDir, fullPath)
	if err != nil {
		return "", fmt.Errorf("build mirror relative path: %w", err)
	}
	return filepath.ToSlash(rel), nil
}

func portableExeNameFromIdentifier(identifier string) string {
	id := strings.TrimSpace(identifier)
	if id == "" {
		return ""
	}
	parts := strings.Split(id, ".")
	base := strings.TrimSpace(parts[len(parts)-1])
	if base == "" {
		return ""
	}
	return sanitizePathSegment(base) + ".exe"
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return strings.ToLower(hex.EncodeToString(h.Sum(nil))), nil
}

func installerFileName(installerURL string) string {
	u, err := neturl.Parse(strings.TrimSpace(installerURL))
	if err != nil {
		return ""
	}
	name := path.Base(strings.TrimSpace(u.Path))
	if name == "." || name == "/" || name == "" {
		return ""
	}
	return sanitizePathSegment(name)
}

func sanitizePathSegment(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	mapped := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z':
			return r
		case r >= 'A' && r <= 'Z':
			return r
		case r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}, v)
	mapped = strings.Trim(mapped, "._-")
	if mapped == "" {
		return "x"
	}
	return mapped
}
