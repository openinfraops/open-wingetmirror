package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"intune-autopackager/internal/appsvc"
	"intune-autopackager/internal/httpapi"
	"intune-autopackager/internal/model"
	"intune-autopackager/internal/packager"
	"intune-autopackager/internal/sources"
	"intune-autopackager/internal/storage"
)

func main() {
	if err := run(os.Args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	root := flag.NewFlagSet("autopackager", flag.ContinueOnError)
	mode := root.String("mode", "cli", "Execution mode: cli|web|service")
	addr := root.String("addr", ":8080", "HTTP listen address")
	wingetAddr := root.String("winget-addr", "", "Optional dedicated listen address for Winget REST source API")
	wingetTLSAddr := root.String("winget-tls-addr", "", "Optional dedicated TLS listen address for Winget REST source API")
	wingetTLSCert := root.String("winget-tls-cert", "", "Path to TLS certificate file (PEM) for Winget REST source API")
	wingetTLSKey := root.String("winget-tls-key", "", "Path to TLS key file (PEM) for Winget REST source API")
	dbPath := root.String("db", "./data/catalog.db", "SQLite database path")
	intuneUtil := root.String("intuneutil", "", "Path to IntuneWinAppUtil.exe (optional)")
	svcCmd := root.String("service-cmd", "", "Service command: install|uninstall|start|stop|restart")
	bootstrapAdminUser := root.String("bootstrap-admin-user", "", "Bootstrap first admin username (only if database has no users)")
	bootstrapAdminPass := root.String("bootstrap-admin-pass", "", "Bootstrap first admin password")

	if err := root.Parse(args[1:]); err != nil {
		return err
	}

	store, err := storage.OpenSQLite(*dbPath)
	if err != nil {
		return err
	}
	defer store.Close()

	if *bootstrapAdminUser != "" && *bootstrapAdminPass != "" {
		if err := store.BootstrapAdmin(context.Background(), *bootstrapAdminUser, *bootstrapAdminUser, *bootstrapAdminPass); err != nil {
			return err
		}
	}

	engine := &packager.Engine{
		Store:                 store,
		Resolver:              sources.ProviderMux{},
		IntuneWinAppUtilPath:  *intuneUtil,
		DefaultWorkspaceBuild: "./build/out",
	}

	switch *mode {
	case "web":
		return runWeb(store, engine, *addr, *wingetAddr, *wingetTLSAddr, *wingetTLSCert, *wingetTLSKey)
	case "service":
		return runService(store, engine, *addr, *svcCmd)
	case "cli":
		return runCLI(root.Args(), store, engine)
	default:
		return fmt.Errorf("unsupported mode: %s", *mode)
	}
}

func runWeb(store *storage.SQLiteStore, engine *packager.Engine, addr, wingetAddr, wingetTLSAddr, wingetTLSCert, wingetTLSKey string) error {
	server := httpapi.NewServer(addr, store, engine)
	stop := make(chan struct{})

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		close(stop)
	}()

	if wingetAddr != "" && wingetAddr != addr {
		go func() {
			if err := httpapi.RunWingetREST(wingetAddr, store, stop); err != nil {
				fmt.Fprintln(os.Stderr, "winget rest listener error:", err)
			}
		}()
	}

	if wingetTLSAddr != "" {
		go func() {
			if err := httpapi.RunWingetRESTTLS(wingetTLSAddr, store, wingetTLSCert, wingetTLSKey, stop); err != nil {
				fmt.Fprintln(os.Stderr, "winget rest tls listener error:", err)
			}
		}()
	}

	return server.Run(stop)
}

func runService(store *storage.SQLiteStore, engine *packager.Engine, addr, svcCommand string) error {
	runner := httpapi.NewServer(addr, store, engine)
	program := appsvc.NewProgram(runner)
	cfg := appsvc.NewServiceConfig("intune-autopackager", "Auto package service for Intune source/build workflows")
	return appsvc.RunAsService(program, cfg, svcCommand)
}

func runCLI(args []string, store *storage.SQLiteStore, engine *packager.Engine) error {
	if len(args) == 0 {
		printCLIUsage()
		return nil
	}

	switch args[0] {
	case "app":
		return handleAppCLI(args[1:], store)
	case "source":
		return handleSourceCLI(args[1:], store)
	case "build":
		return handleBuildCLI(args[1:], engine)
	case "user":
		return handleUserCLI(args[1:], store)
	case "classification":
		return handleClassificationCLI(args[1:], store)
	case "serve":
		return runWeb(store, engine, ":8080", "", "", "", "")
	default:
		printCLIUsage()
		return fmt.Errorf("unknown command: %s", args[0])
	}
}

func handleUserCLI(args []string, store *storage.SQLiteStore) error {
	if len(args) == 0 {
		return fmt.Errorf("user command required: add|list|role|auth-source")
	}

	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("user add", flag.ContinueOnError)
		username := fs.String("username", "", "Username")
		email := fs.String("email", "", "Email")
		displayName := fs.String("display-name", "", "Display name")
		password := fs.String("password", "", "Password")
		authSource := fs.String("source", model.AuthSourceLocal, "Auth source: local|samlv2")
		externalID := fs.String("external-id", "", "External identity id (required for samlv2)")
		grantAdmin := fs.Bool("admin", false, "Grant admin role")
		grantIT := fs.Bool("it", false, "Grant IT packager role")
		grantHash := fs.Bool("hash-validator", false, "Grant hash validator role")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}

		id, err := store.CreateUserWithSource(context.Background(), *username, *email, *displayName, *password, *authSource, *externalID)
		if err != nil {
			return err
		}
		if *grantAdmin {
			if err := store.SetUserRole(context.Background(), id, model.RoleAdmin, true); err != nil {
				return err
			}
		}
		if *grantIT {
			if err := store.SetUserRole(context.Background(), id, model.RoleITPackager, true); err != nil {
				return err
			}
		}
		if *grantHash {
			if err := store.SetUserRole(context.Background(), id, model.RoleHashValidator, true); err != nil {
				return err
			}
		}
		fmt.Printf("user saved with id=%d\n", id)
		return nil
	case "list":
		users, err := store.ListUsers(context.Background())
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(users)
	case "role":
		fs := flag.NewFlagSet("user role", flag.ContinueOnError)
		userID := fs.Int64("user-id", 0, "User ID")
		role := fs.String("role", "", "Role name: admin|it_packager|hash_validator")
		enable := fs.Bool("enable", true, "Enable role if true, disable if false")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *userID <= 0 {
			return fmt.Errorf("--user-id is required")
		}
		if *role == "" {
			return fmt.Errorf("--role is required")
		}
		if err := store.SetUserRole(context.Background(), *userID, *role, *enable); err != nil {
			return err
		}
		fmt.Println("role updated")
		return nil
	case "auth-source":
		fs := flag.NewFlagSet("user auth-source", flag.ContinueOnError)
		userID := fs.Int64("user-id", 0, "User ID")
		authSource := fs.String("source", "", "Auth source: local|samlv2")
		externalID := fs.String("external-id", "", "External identity id (required for samlv2)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *userID <= 0 {
			return fmt.Errorf("--user-id is required")
		}
		if *authSource == "" {
			return fmt.Errorf("--source is required")
		}
		if err := store.SetUserAuthSource(context.Background(), *userID, *authSource, *externalID); err != nil {
			return err
		}
		fmt.Println("auth source updated")
		return nil
	default:
		return fmt.Errorf("unknown user command: %s", args[0])
	}
}

func handleClassificationCLI(args []string, store *storage.SQLiteStore) error {
	if len(args) == 0 {
		return fmt.Errorf("classification command required: add|list|assign")
	}

	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("classification add", flag.ContinueOnError)
		name := fs.String("name", "", "Classification name")
		description := fs.String("description", "", "Classification description")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *name == "" {
			return fmt.Errorf("--name is required")
		}
		id, err := store.AddClassification(context.Background(), *name, *description)
		if err != nil {
			return err
		}
		fmt.Printf("classification saved with id=%d\n", id)
		return nil
	case "list":
		items, err := store.ListClassifications(context.Background())
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(items)
	case "assign":
		fs := flag.NewFlagSet("classification assign", flag.ContinueOnError)
		appID := fs.Int64("app-id", 0, "Application ID")
		classificationID := fs.Int64("classification-id", 0, "Classification ID")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *appID <= 0 || *classificationID <= 0 {
			return fmt.Errorf("--app-id and --classification-id are required")
		}
		if err := store.AssignClassificationToApp(context.Background(), *appID, *classificationID); err != nil {
			return err
		}
		fmt.Println("classification assigned")
		return nil
	default:
		return fmt.Errorf("unknown classification command: %s", args[0])
	}
}

func handleAppCLI(args []string, store *storage.SQLiteStore) error {
	if len(args) == 0 {
		return fmt.Errorf("app command required: add|list")
	}

	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("app add", flag.ContinueOnError)
		name := fs.String("name", "", "Application name")
		publisher := fs.String("publisher", "", "Publisher")
		description := fs.String("description", "", "Description")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *name == "" || *publisher == "" {
			return fmt.Errorf("--name and --publisher are required")
		}

		id, err := store.AddApplication(context.Background(), model.Application{
			Name:        *name,
			Publisher:   *publisher,
			Description: *description,
		})
		if err != nil {
			return err
		}
		fmt.Printf("application saved with id=%d\n", id)
		return nil
	case "list":
		apps, err := store.ListApplications(context.Background())
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(apps)
	default:
		return fmt.Errorf("unknown app command: %s", args[0])
	}
}

func handleSourceCLI(args []string, store *storage.SQLiteStore) error {
	if len(args) == 0 {
		return fmt.Errorf("source command required: add")
	}
	if args[0] != "add" {
		return fmt.Errorf("unknown source command: %s", args[0])
	}

	fs := flag.NewFlagSet("source add", flag.ContinueOnError)
	appID := fs.Int64("app-id", 0, "Application ID")
	typ := fs.String("type", "vendor", "Source type: store|winget|vendor|remote|local")
	provider := fs.String("provider", "", "Provider name")
	identifier := fs.String("identifier", "", "Package ID (winget id, store id, etc.)")
	version := fs.String("version", "", "Version")
	url := fs.String("url", "", "Direct download URL")
	sha := fs.String("sha256", "", "Expected SHA256")
	install := fs.String("install-cmd", "", "Install command")
	uninstall := fs.String("uninstall-cmd", "", "Uninstall command")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	if *appID <= 0 {
		return fmt.Errorf("--app-id is required")
	}

	providerName := *provider
	if providerName == "" {
		providerName = *typ
	}

	id, err := store.AddSource(context.Background(), model.PackageSource{
		AppID:          *appID,
		Type:           model.SourceType(*typ),
		ProviderName:   providerName,
		Identifier:     *identifier,
		Version:        *version,
		URL:            *url,
		SHA256:         *sha,
		InstallCommand: *install,
		UninstallCmd:   *uninstall,
		MetadataJSON:   "{}",
	})
	if err != nil {
		return err
	}

	fmt.Printf("source saved with id=%d\n", id)
	return nil
}

func handleBuildCLI(args []string, engine *packager.Engine) error {
	fs := flag.NewFlagSet("build", flag.ContinueOnError)
	mode := fs.String("mode", string(model.BuildModeStandardProvider), "Build mode: custom-local|custom-remote|standard-provider")
	appName := fs.String("app", "", "Application name")
	publisher := fs.String("publisher", "", "Publisher")
	sourceID := fs.Int64("source-id", 0, "Source ID")
	remoteURL := fs.String("remote-url", "", "Remote URL for custom-remote")
	remoteSHA := fs.String("remote-sha256", "", "Expected SHA256 for remote")
	inputDir := fs.String("input-dir", "", "Local input directory")
	setup := fs.String("setup", "", "Setup file name")
	output := fs.String("output", "./build/out", "Output directory")
	provider := fs.String("provider", "", "Preferred provider")
	if err := fs.Parse(args); err != nil {
		return err
	}

	result, err := engine.Build(context.Background(), model.BuildRequest{
		Mode:          model.BuildMode(*mode),
		AppName:       *appName,
		Publisher:     *publisher,
		SourceID:      *sourceID,
		RemoteURL:     *remoteURL,
		RemoteSHA256:  *remoteSHA,
		LocalInputDir: *inputDir,
		SetupFile:     *setup,
		OutputDir:     *output,
		Provider:      *provider,
	})
	if err != nil {
		return err
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(result)
}

func printCLIUsage() {
	fmt.Print(`autopackager CLI

Usage:
  autopackager -mode cli [command]

Commands:
  app add --name --publisher [--description]
  app list
  source add --app-id --type --provider [--identifier] [--url] [--sha256]
  build --mode custom-local|custom-remote|standard-provider [...]
	user add --username --password [--display-name] [--admin] [--it] [--hash-validator]
	user list
	user role --user-id --role admin|it_packager|hash_validator [--enable=true|false]
	user auth-source --user-id --source local|samlv2 [--external-id]
	classification add --name [--description]
	classification list
	classification assign --app-id --classification-id

Alternative modes:
  autopackager -mode web -addr :8080
  autopackager -mode service [-service-cmd install|start|stop|uninstall]
`)
}
