// Command openplayx-relay / openplayx-connector is a single Go service: the Web
// configuration manager plus embedded sing-box and frp (frps on Relay, frpc
// on Connector). No Python runtime or separately downloaded proxy binaries.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// commit is the source commit, set with -ldflags "-X main.commit=...".
var commit = "unknown"

const (
	singBoxVersion = "1.12.12"
	frpVersion     = "0.65.0"
)

func binaryName() string { return "openplayx-" + role }

func defaultConfigDir() string {
	if directory := os.Getenv("OPENPLAYX_CONNECTOR_CONFIG_DIR"); directory != "" && role == roleConnector {
		return directory
	}
	if role == roleConnector && (runtime.GOOS == "windows" || runtime.GOOS == "darwin") {
		return desktopConfigDir()
	}
	switch {
	case runtime.GOOS == "linux" && isOpenWrt():
		return "/etc/openplayx-" + role // /var is a RAM disk
	case runtime.GOOS == "freebsd" && !exists("/var/lib/openplayx-"+role):
		return "/var/db/openplayx-" + role
	}
	return "/var/lib/openplayx-" + role
}

func discardLogger() *log.Logger { return log.New(io.Discard, "", 0) }

func usage() {
	fmt.Fprintf(os.Stderr, `%[1]s %[2]s (sing-box %[3]s, frp %[4]s)

Usage: %[1]s <command> [flags]

Commands:
  managed          run a centrally managed Relay node
  desktop          start the desktop tray/menu bar and browser manager
  serve            run the Web manager and the embedded sing-box/%[5]s (default)
  apply            apply the saved revision to the installed service
  status           print saved/applied revision and component state
  check            validate the saved configuration with the embedded upstream checks
  render           write derived sing-box/%[5]s configuration for inspection
  renew-bootstrap  issue a new 15 minute local bootstrap credential (--print shows it)
  set-password     set the local administrator password from standard input
  container        container image entry point: drop root, then serve
  healthcheck      exit 0 while the manager is reachable on this host
`, binaryName(), version, singBoxVersion, frpVersion, map[string]string{roleRelay: "frps", roleConnector: "frpc"}[role])
	if role == roleRelay {
		fmt.Fprintln(os.Stderr, "  pair             create relay/, connector/ and app.json for a new deployment")
	} else {
		fmt.Fprintln(os.Stderr, "  enable-lan       save LAN management access for an existing configuration")
	}
	fmt.Fprintf(os.Stderr, `  install          install or update this binary as a service (systemd, OpenWrt,
                   OpenRC, SysV init or FreeBSD rc.d; root)
  update           same as install
  rollback         switch the service back to the previous installed binary
  uninstall        remove the service, keeping configuration and releases
  version          print versions

Run "%s <command> -h" for flags.
`, binaryName())
	if role == roleConnector {
		fmt.Fprintf(os.Stderr, `
Pre-registration (file downloaded from https://openplayx.com/account/connectors):
  sudo %[1]s install --enroll FILE                 installed service
  %[1]s serve --enroll FILE --config-dir DIR   foreground (macOS, FreeBSD, others)
`, binaryName())
	}
}

func main() {
	log.SetFlags(log.LstdFlags)
	privateUmask()
	args := os.Args[1:]
	command := "serve"
	if role == roleConnector && (runtime.GOOS == "windows" || runtime.GOOS == "darwin") && len(args) == 0 {
		command = "desktop"
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	var err error
	switch command {
	case "managed":
		if role != roleRelay {
			err = errors.New("managed mode is available on Relay only")
		} else {
			err = cmdManaged(args)
		}
	case "desktop":
		err = cmdDesktop(args)
	case "serve":
		err = cmdServe(args)
	case "apply":
		err = cmdApply(args)
	case "status":
		err = cmdStatus(args)
	case "check", "render":
		err = cmdCheck(command, args)
	case "renew-bootstrap":
		err = cmdRenewBootstrap(args)
	case "set-password":
		err = cmdSetPassword(args)
	case "container":
		err = cmdContainer(args)
	case "healthcheck":
		err = cmdHealthcheck(args)
	case "enable-lan":
		err = cmdEnableLAN(args)
	case "pair":
		if role != roleRelay {
			err = errors.New("pair is only available on Relay")
		} else {
			err = cmdPair(args)
		}
	case "install", "update":
		err = cmdInstall(args)
	case "rollback":
		err = cmdRollback(args)
	case "uninstall":
		err = cmdUninstall(args)
	case "service-exec": // internal: a program of an installed service
		err = cmdServiceExec(args)
	case "service-run": // internal: an OpenPlayX service that is part of this program
		err = cmdServiceRun(args)
	case "version", "--version", "-version":
		fmt.Printf("%s %s\nsing-box %s\nfrp %s\ncommit %s\n", binaryName(), version, singBoxVersion, frpVersion, commit)
	case "help", "-h", "--help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		var configError *ConfigError
		if errors.As(err, &configError) {
			fmt.Fprintln(os.Stderr, configError.Code+": "+configError.Message)
		} else {
			fmt.Fprintln(os.Stderr, "Operation failed:", err)
		}
		os.Exit(1)
	}
}

func newFlags(name string) (*flag.FlagSet, *string) {
	flags := flag.NewFlagSet(binaryName()+" "+name, flag.ExitOnError)
	directory := flags.String("config-dir", defaultConfigDir(), "private configuration directory")
	return flags, directory
}

// openStore opens the state directory. When a root CLI command modifies a
// directory owned by the service account, ownership is restored afterwards.
func openStore(directory string) (*Store, func(), error) {
	store, err := NewStore(directory, role)
	if err != nil {
		return nil, nil, err
	}
	return store, func() { restoreOwnership(store.dir) }, nil
}

func cmdServe(args []string) error {
	flags, directory := newFlags("serve")
	platformMode := flags.Bool("platform", os.Getenv("OPENPLAYX_CONNECTOR_PLATFORM") == "1", "Connector: use platform account enrollment and service registration")
	desktop := flags.Bool("desktop-child", false, "internal desktop background process")
	enrollPath := flags.String("enroll", "", "Connector: import a pre-registration file from the account page (implies --platform)")
	_ = flags.Parse(args)
	if *enrollPath != "" {
		if role != roleConnector {
			return errors.New("--enroll is only supported by Connector")
		}
		*platformMode = true
	}
	store, err := NewStore(*directory, role)
	if err != nil {
		return err
	}
	if *enrollPath != "" {
		if err = stageEnrollment(*enrollPath, store); err != nil {
			return err
		}
	}
	var desktopUnlock func()
	if *desktop {
		if role != roleConnector {
			return errors.New("desktop mode is Connector only")
		}
		desktopUnlock, err = lockFile(store.file(".desktop-lock"), true)
		if err != nil {
			return fmt.Errorf("desktop instance already running: %w", err)
		}
		defer desktopUnlock()
		releaseMarker, err := desktopInstallMarker()
		if err != nil {
			return err
		}
		defer releaseMarker()
	}
	management, err := func() (obj, error) {
		cfg, err := store.load()
		if err != nil {
			return nil, err
		}
		management := cfg["management"].(obj)
		if role == roleConnector {
			return management, store.validateManagement(management)
		}
		_, _, public := frontendEndpoint(management)
		if listen, err := netip.ParseAddr(stringValue(management["listen"])); err != nil || !listen.Unmap().IsLoopback() || public {
			values, err := store.secrets()
			if err != nil {
				return nil, err
			}
			if _, err = store.validate(cfg, values); err != nil {
				return nil, err
			}
		}
		return management, nil
	}()
	if err != nil {
		// Recovery uses a fixed safe loopback listener, never guessed public
		// settings, and never writes defaults over the unrecognised file.
		management = store.blank()["management"].(obj)
		management["listen"] = "127.0.0.1"
		fmt.Println("Configuration unavailable; using authenticated loopback recovery. Original files preserved.")
	}
	if management, err = applyEnvironment(management); err != nil {
		return err
	}
	if *desktop {
		management = cloneObj(management)
		management["listen"] = "127.0.0.1"
	}
	runtime := NewRuntime(role)
	defer runtime.Stop()
	runtime.onChange = store.writeRuntimeState
	store.controller = runtime
	address := ""
	if *desktop {
		address = "127.0.0.1:0"
	}
	server, err := NewManagerServer(store, management, address)
	if err != nil {
		return err
	}
	defer server.Close()

	store.writeRuntimeState(nil, runtime.Components())
	listenPort := server.port
	fmt.Printf("OpenPlayX %s manager: %s://%s:%d\n", role, server.scheme, management["listen"], listenPort)
	if role == roleConnector && (management["listen"] == "0.0.0.0" || management["listen"] == "::") {
		fmt.Printf("LAN access: %s://<Connector LAN IP>:%d\n", server.scheme, listenPort)
	}
	if exists(store.file("bootstrap-token")) {
		fmt.Println("Read local bootstrap-token in the private config directory to sign in (15 minute expiry).")
	}
	if frontendIP, frontendPort, ok := frontendEndpoint(management); ok && role == roleRelay {
		address := net.JoinHostPort(frontendIP.String(), strconv.Itoa(frontendPort))
		feed, err := server.serveFrontend(&net.TCPAddr{IP: net.IP(frontendIP.AsSlice()), Port: frontendPort})
		if err != nil {
			return err
		}
		// A failed bind (wrong IP, port still held by another program) must
		// not take down the manager or the components.
		if frontend, err := NewFrontend(address, feed, runtime.proxyTarget); err != nil {
			log.Printf("public TLS entry %s unavailable: %v; manager and components keep running", address, err)
		} else {
			defer frontend.Close()
			go frontend.Serve()
			fmt.Printf("Public TLS entry: %s (SNI of the applied proxy.serverName -> sing-box, other TLS -> manager)\n", address)
		}
	}
	var platformCancel context.CancelFunc
	var platformDone chan struct{}
	defer func() {
		if platformCancel != nil {
			platformCancel()
			<-platformDone
		}
	}()
	if *platformMode && role == roleConnector {
		platform, err := newConnectorPlatform(store, runtime)
		if err != nil {
			return err
		}
		server.platform = platform
		server.admin.minimum = 8
		ctx, cancel := context.WithCancel(context.Background())
		platformCancel = cancel
		platformDone = make(chan struct{})
		go func() { defer close(platformDone); platform.run(ctx) }()
	} else {
		go startApplied(store, runtime)
	}
	if *desktop {
		if err := server.prepareDesktop(); err != nil {
			return err
		}
		defer os.Remove(store.file("desktop.json"))
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signals)
	servingDone := make(chan struct{})
	defer close(servingDone)
	go func() {
		select {
		case <-signals:
		case <-servingDone:
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()
	err = server.Serve()
	return err
}

// startApplied runs the last successfully applied revision at boot. A
// failure leaves the manager running so the administrator can fix it.
func startApplied(store *Store, runtime *Runtime) {
	store.applyMu.Lock()
	defer store.applyMu.Unlock()
	applied := store.readOptional("last-good.json")
	if applied == nil {
		fmt.Println("No applied revision yet; components stay stopped until a saved revision is applied.")
		return
	}
	values, err := store.secrets()
	if err != nil {
		log.Printf("cannot read secrets: %v", err)
		return
	}
	plan, err := store.plan(applied, values)
	if err != nil {
		logRedacted("applied revision is no longer valid: %v", values, err)
		runtime.mu.Lock()
		runtime.state["sing-box"], runtime.state[runtime.frpName()] = "failed", "failed"
		runtime.notifyLocked()
		runtime.mu.Unlock()
		return
	}
	if err = runtime.Restart(applied, plan); err == nil {
		fmt.Printf("Started components for applied revision %v.\n", applied["revision"])
	}
}

func cmdApply(args []string) error {
	flags, directory := newFlags("apply")
	_ = flags.Parse(args)
	store, done, err := openStore(*directory)
	if err != nil {
		return err
	}
	defer done()
	manager := installedServiceManager()
	if manager == nil {
		return errors.New("the service is not installed; apply from the running Web manager instead")
	}
	cfg, err := store.load()
	if err != nil {
		return err
	}
	result, err := store.apply(cfg["revision"], &serviceController{store: store, manager: manager})
	if err != nil {
		return err
	}
	fmt.Println("Applied revision", result["appliedRevision"])
	return nil
}

func cmdStatus(args []string) error {
	flags, directory := newFlags("status")
	_ = flags.Parse(args)
	store, err := NewStore(*directory, role)
	if err != nil {
		return err
	}
	status, err := store.status()
	if err != nil {
		return err
	}
	data, err := encodeJSON(status)
	if err != nil {
		return err
	}
	_, err = os.Stdout.Write(data)
	return err
}

func cmdCheck(command string, args []string) error {
	flags, directory := newFlags(command)
	output := flags.String("output", "generated", "render: output directory")
	_ = flags.Parse(args)
	store, err := NewStore(*directory, role)
	if err != nil {
		return err
	}
	cfg, err := store.load()
	if err != nil {
		return err
	}
	values, err := store.secrets()
	if err != nil {
		return err
	}
	plan, err := store.plan(cfg, values)
	if err != nil {
		var configError *ConfigError
		if !errors.As(err, &configError) {
			logRedacted("%v", values, err)
			return cfgErr("componentCheckFailed", "组件配置校验失败；请检查证书、凭据与内置组件配置。")
		}
		return err
	}
	if command == "render" {
		absolute, _ := filepath.Abs(*output)
		if err = writeRendered(plan, absolute, store.frpName()); err != nil {
			return err
		}
		fmt.Println("Rendered revision", cfg["revision"], "to", absolute, "(files contain credentials)")
		return nil
	}
	fmt.Println("Revision", cfg["revision"], "passed sing-box and", store.frpName(), "checks.")
	return nil
}

func cmdRenewBootstrap(args []string) error {
	flags, directory := newFlags("renew-bootstrap")
	show := flags.Bool("print", false, "print the credential instead of only writing it to the private directory")
	_ = flags.Parse(args)
	store, done, err := openStore(*directory)
	if err != nil {
		return err
	}
	defer done()
	if err = NewAdmin(store.dir).bootstrap(true); err != nil {
		return err
	}
	if *show {
		token, err := os.ReadFile(store.file("bootstrap-token"))
		if err != nil {
			return err
		}
		fmt.Println(strings.TrimSpace(string(token)))
		return nil
	}
	fmt.Println("Renewed local bootstrap credential file; expires in 15 minutes.")
	return nil
}

func cmdEnableLAN(args []string) error {
	flags, directory := newFlags("enable-lan")
	_ = flags.Parse(args)
	store, done, err := openStore(*directory)
	if err != nil {
		return err
	}
	defer done()
	cfg, err := store.enableLAN()
	if err != nil {
		return err
	}
	fmt.Println("Saved Connector LAN management access on port", cfg["management"].(obj)["port"], "; restart the service to use it.")
	return nil
}
