package packager

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"intune-autopackager/internal/model"
	"intune-autopackager/internal/sources"
)

type Store interface {
	FindBestSource(ctx context.Context, appName, publisher, preferredProvider string) (model.PackageSource, error)
	GetSourceByID(ctx context.Context, id int64) (model.PackageSource, error)
}

type Engine struct {
	Store                 Store
	Resolver              sources.Resolver
	IntuneWinAppUtilPath  string
	DefaultWorkspaceBuild string
}

func (e *Engine) Build(ctx context.Context, req model.BuildRequest) (model.BuildResult, error) {
	result := model.BuildResult{
		Mode:     req.Mode,
		AppName:  req.AppName,
		Provider: req.Provider,
		Notes:    make([]string, 0),
	}

	if req.OutputDir == "" {
		if e.DefaultWorkspaceBuild != "" {
			req.OutputDir = e.DefaultWorkspaceBuild
		} else {
			req.OutputDir = filepath.Join("build", "out")
		}
	}
	if err := os.MkdirAll(req.OutputDir, 0o755); err != nil {
		return model.BuildResult{}, fmt.Errorf("create output dir: %w", err)
	}

	switch req.Mode {
	case model.BuildModeCustomLocal:
		return e.buildCustomLocal(ctx, req, result)
	case model.BuildModeCustomRemote:
		return e.buildCustomRemote(ctx, req, result)
	case model.BuildModeStandardProvider:
		return e.buildStandardProvider(ctx, req, result)
	default:
		return model.BuildResult{}, fmt.Errorf("unsupported build mode: %s", req.Mode)
	}
}

func (e *Engine) buildCustomLocal(ctx context.Context, req model.BuildRequest, result model.BuildResult) (model.BuildResult, error) {
	if req.LocalInputDir == "" {
		return model.BuildResult{}, fmt.Errorf("local_input_dir is required")
	}
	setup := req.SetupFile
	if setup == "" {
		setup = discoverSetupFile(req.LocalInputDir)
	}
	if setup == "" {
		return model.BuildResult{}, fmt.Errorf("setup_file is required when no .exe/.msi found in local_input_dir")
	}

	pkgPath, pkgType, notes, err := e.compilePackage(ctx, req.LocalInputDir, setup, req.OutputDir)
	if err != nil {
		return model.BuildResult{}, err
	}

	result.PackagePath = pkgPath
	result.PackageType = pkgType
	result.InstallCommand = fmt.Sprintf("%s /quiet", setup)
	result.UninstallCommand = ""
	result.Notes = append(result.Notes, notes...)
	result.Notes = append(result.Notes, "custom local package created")
	return result, nil
}

func (e *Engine) buildCustomRemote(ctx context.Context, req model.BuildRequest, result model.BuildResult) (model.BuildResult, error) {
	if req.RemoteURL == "" {
		return model.BuildResult{}, fmt.Errorf("remote_url is required")
	}

	workDir, cleanup, err := newWorkingDir("custom-remote")
	if err != nil {
		return model.BuildResult{}, err
	}
	defer cleanup()

	downloaded, shaValue, err := downloadFile(ctx, req.RemoteURL, workDir)
	if err != nil {
		return model.BuildResult{}, err
	}
	if req.RemoteSHA256 != "" && !strings.EqualFold(req.RemoteSHA256, shaValue) {
		return model.BuildResult{}, fmt.Errorf("sha256 mismatch: expected %s got %s", req.RemoteSHA256, shaValue)
	}

	setup := req.SetupFile
	if setup == "" {
		setup = filepath.Base(downloaded)
	}

	pkgPath, pkgType, notes, err := e.compilePackage(ctx, workDir, setup, req.OutputDir)
	if err != nil {
		return model.BuildResult{}, err
	}

	result.DownloadedFile = downloaded
	result.DownloadedSHA256 = shaValue
	result.PackagePath = pkgPath
	result.PackageType = pkgType
	result.InstallCommand = fmt.Sprintf("%s /quiet", setup)
	result.UninstallCommand = ""
	result.Notes = append(result.Notes, notes...)
	result.Notes = append(result.Notes, "custom remote package created")
	return result, nil
}

func (e *Engine) buildStandardProvider(ctx context.Context, req model.BuildRequest, result model.BuildResult) (model.BuildResult, error) {
	var src model.PackageSource
	var err error

	if req.SourceID > 0 {
		src, err = e.Store.GetSourceByID(ctx, req.SourceID)
	} else {
		src, err = e.Store.FindBestSource(ctx, req.AppName, req.Publisher, req.Provider)
	}
	if err != nil {
		return model.BuildResult{}, err
	}

	result.ResolvedSourceID = src.ID
	result.Provider = src.ProviderName
	result.InstallCommand = src.InstallCommand
	result.UninstallCommand = src.UninstallCmd

	url, notes, err := e.Resolver.ResolveDownload(ctx, src)
	if err != nil {
		return model.BuildResult{}, err
	}
	result.Notes = append(result.Notes, notes...)

	if src.Type == model.SourceTypeStore {
		result.PackageType = "store-deployment"
		result.PackagePath = ""
		result.Notes = append(result.Notes, "store deployment should use Intune Microsoft Store app flow")
		return result, nil
	}

	workDir, cleanup, err := newWorkingDir("standard-provider")
	if err != nil {
		return model.BuildResult{}, err
	}
	defer cleanup()

	downloaded, shaValue, err := downloadFile(ctx, url, workDir)
	if err != nil {
		return model.BuildResult{}, err
	}
	if src.SHA256 != "" && !strings.EqualFold(src.SHA256, shaValue) {
		return model.BuildResult{}, fmt.Errorf("source sha256 mismatch: expected %s got %s", src.SHA256, shaValue)
	}

	setup := src.Identifier
	if src.Type == model.SourceTypeWinget || strings.Contains(strings.ToLower(src.InstallCommand), "winget install") {
		setup = filepath.Base(downloaded)
	} else if setup == "" || strings.Contains(setup, ".") == false {
		setup = filepath.Base(downloaded)
	}
	if req.SetupFile != "" {
		setup = req.SetupFile
	}

	// For standard provider sources imported from Winget, prefer packaged-local execution
	// when the artifact is an executable installer. For archive/portable artifacts
	// (e.g. .zip), keep the provider command because a generic local install command
	// cannot reliably perform application installation.
	if src.Type == model.SourceTypeWinget || strings.Contains(strings.ToLower(src.InstallCommand), "winget install") {
		ext := strings.ToLower(filepath.Ext(setup))
		if ext == ".msi" || ext == ".exe" {
			result.InstallCommand = defaultInstallCommandForSetup(setup)
			result.UninstallCommand = ""
			result.Notes = append(result.Notes, "install_command switched to packaged local installer execution")
		} else {
			result.Notes = append(result.Notes, "winget artifact is non-executable (archive/portable); keeping provider install command")
		}
	}

	pkgPath, pkgType, compileNotes, err := e.compilePackage(ctx, workDir, setup, req.OutputDir)
	if err != nil {
		return model.BuildResult{}, err
	}

	result.DownloadedFile = downloaded
	result.DownloadedSHA256 = shaValue
	result.PackagePath = pkgPath
	result.PackageType = pkgType
	result.Notes = append(result.Notes, compileNotes...)
	result.Notes = append(result.Notes, "standard provider package created")
	return result, nil
}

func (e *Engine) compilePackage(ctx context.Context, sourceDir, setupFile, outputDir string) (string, string, []string, error) {
	if e.IntuneWinAppUtilPath != "" {
		if _, err := os.Stat(e.IntuneWinAppUtilPath); err == nil {
			cmd := exec.CommandContext(
				ctx,
				e.IntuneWinAppUtilPath,
				"-c", sourceDir,
				"-s", setupFile,
				"-o", outputDir,
				"-q",
			)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return "", "", nil, fmt.Errorf("intunewin build failed: %w: %s", err, strings.TrimSpace(string(out)))
			}

			candidate := filepath.Join(outputDir, strings.TrimSuffix(setupFile, filepath.Ext(setupFile))+".intunewin")
			if _, err := os.Stat(candidate); err == nil {
				return candidate, "intunewin", []string{"compiled with IntuneWinAppUtil.exe"}, nil
			}
			return outputDir, "intunewin", []string{"compiled with IntuneWinAppUtil.exe"}, nil
		}
	}

	timestamp := time.Now().UTC().Format("20060102-150405")
	archiveName := fmt.Sprintf("%s-%s.zip", strings.TrimSuffix(setupFile, filepath.Ext(setupFile)), timestamp)
	archivePath := filepath.Join(outputDir, archiveName)
	if err := zipDirectory(sourceDir, archivePath); err != nil {
		return "", "", nil, err
	}

	meta := map[string]any{
		"setup_file": setupFile,
		"source_dir": sourceDir,
		"created_at": time.Now().UTC().Format(time.RFC3339),
	}
	metaBytes, _ := json.MarshalIndent(meta, "", "  ")
	_ = os.WriteFile(filepath.Join(outputDir, strings.TrimSuffix(archiveName, ".zip")+".metadata.json"), metaBytes, 0o644)
	return archivePath, "zip", []string{"IntuneWinAppUtil.exe not found; created ZIP fallback"}, nil
}

func newWorkingDir(prefix string) (string, func(), error) {
	tmp, err := os.MkdirTemp("", "autopackager-"+prefix+"-")
	if err != nil {
		return "", nil, fmt.Errorf("create temp dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmp) }
	return tmp, cleanup, nil
}

func downloadFile(ctx context.Context, rawURL, dir string) (string, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", "", fmt.Errorf("build request: %w", err)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", fmt.Errorf("download failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", "", fmt.Errorf("download failed with status %d", resp.StatusCode)
	}

	name := filepath.Base(req.URL.Path)
	if name == "" || name == "/" || name == "." {
		name = "installer.bin"
	}
	fullPath := filepath.Join(dir, name)
	file, err := os.Create(fullPath)
	if err != nil {
		return "", "", fmt.Errorf("create file: %w", err)
	}
	defer file.Close()

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(file, h), resp.Body); err != nil {
		return "", "", fmt.Errorf("write file: %w", err)
	}

	return fullPath, hex.EncodeToString(h.Sum(nil)), nil
}

func defaultInstallCommandForSetup(setup string) string {
	ext := strings.ToLower(filepath.Ext(setup))
	switch ext {
	case ".msi":
		return fmt.Sprintf("msiexec /i \"%s\" /qn /norestart", setup)
	case ".exe":
		return fmt.Sprintf("\"%s\" /quiet", setup)
	default:
		return fmt.Sprintf("\"%s\"", setup)
	}
}

func zipDirectory(sourceDir, outputZip string) error {
	zipFile, err := os.Create(outputZip)
	if err != nil {
		return fmt.Errorf("create zip: %w", err)
	}
	defer zipFile.Close()

	zw := zip.NewWriter(zipFile)
	defer zw.Close()

	return filepath.Walk(sourceDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(sourceDir, path)
		if err != nil {
			return err
		}

		w, err := zw.Create(rel)
		if err != nil {
			return err
		}

		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()

		_, err = io.Copy(w, f)
		return err
	})
}

func discoverSetupFile(localInputDir string) string {
	entries, err := os.ReadDir(localInputDir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := strings.ToLower(entry.Name())
		if strings.HasSuffix(name, ".msi") || strings.HasSuffix(name, ".exe") {
			return entry.Name()
		}
	}
	return ""
}
