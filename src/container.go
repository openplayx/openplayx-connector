package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
)

// Settings for hosts where nobody edits connector.json by hand (containers,
// NAS packages). They apply to this run and are never written to the file.
const (
	envPort          = "OPENPLAYX_CONNECTOR_PORT"
	envAllowedHosts  = "OPENPLAYX_CONNECTOR_ALLOWED_HOSTS"
	envPassword      = "OPENPLAYX_CONNECTOR_ADMIN_PASSWORD"
	envPasswordFile  = "OPENPLAYX_CONNECTOR_ADMIN_PASSWORD_FILE"
	envPrintFirstUse = "OPENPLAYX_CONNECTOR_PRINT_BOOTSTRAP"
)

// managementPort is the port the manager listens on; it can never be
// published as a home service.
var managementPort = 9080

// applyEnvironment overlays the environment on the stored management settings.
func applyEnvironment(management obj) (obj, error) {
	if role != roleConnector {
		return management, nil
	}
	result := cloneObj(management)
	if value := strings.TrimSpace(os.Getenv(envPort)); value != "" {
		number, err := strconv.Atoi(value)
		if err != nil || number < 1 || number > 65535 {
			return nil, errors.New(envPort + " must be a port number")
		}
		result["port"] = number
	}
	hosts, _ := result["allowedHosts"].([]any)
	hosts = append([]any{}, hosts...)
	for _, value := range strings.Split(os.Getenv(envAllowedHosts), ",") {
		if value = strings.TrimSpace(value); value == "" {
			continue
		}
		name, err := host(value)
		if err != nil {
			return nil, errors.New(envAllowedHosts + " must list IP addresses or host names, without scheme or port")
		}
		hosts = append(hosts, name)
	}
	result["allowedHosts"] = hosts
	if number, err := port(result["port"]); err == nil {
		managementPort = number
	}
	return result, nil
}

// containerMedia is the optional volume for the files of installed services.
const containerMedia = "/media"

// handMedia gives a freshly created, empty media volume to the service
// account. A folder that already has content or another owner is left alone.
func handMedia(folder string, uid, gid int) {
	if entries, err := os.ReadDir(folder); err == nil && len(entries) == 0 && isMount(folder) && ownerOf(folder) == 0 {
		_ = os.Lchown(folder, uid, gid)
	}
}

// cmdContainer is the image entry point: it hands the mounted state directory
// to an unprivileged account, drops root for good, then serves.
func cmdContainer(args []string) error {
	if role != roleConnector {
		return errors.New("container mode is Connector only")
	}
	flags, directory := newFlags("container")
	_ = flags.Parse(args)
	if os.Geteuid() == 0 {
		uid, err := accountID("PUID")
		if err != nil {
			return err
		}
		gid, err := accountID("PGID")
		if err != nil {
			return err
		}
		if err = os.MkdirAll(*directory, 0o700); err != nil {
			return err
		}
		if err = chownTree(*directory, uid, gid); err != nil {
			return fmt.Errorf("cannot hand %s to %d:%d: %w", *directory, uid, gid, err)
		}
		if err = os.Chmod(*directory, 0o700); err != nil {
			return err
		}
		handMedia(containerMedia, uid, gid)
		if err = dropPrivileges(uid, gid); err != nil {
			return err
		}
	}
	store, err := NewStore(*directory, role)
	if err != nil {
		return fmt.Errorf("state directory %s is not usable by uid %d: %w", *directory, os.Geteuid(), err)
	}
	admin := NewAdmin(store.dir)
	if !exists(store.file("admin.json")) {
		password, err := environmentPassword()
		if err != nil {
			return err
		}
		if password != "" {
			if err = admin.setPassword(password); err != nil {
				return err
			}
			fmt.Println("Administrator password set from the environment.")
		} else if os.Getenv(envPrintFirstUse) == "1" {
			// Opt-in for hosts whose users only see the container log.
			if err = admin.bootstrap(true); err != nil {
				return err
			}
			token, err := os.ReadFile(store.file("bootstrap-token"))
			if err != nil {
				return err
			}
			fmt.Printf("First sign-in credential (15 minutes, until a password is set): %s\n", strings.TrimSpace(string(token)))
		} else {
			fmt.Printf("No administrator password yet. Get a 15 minute sign-in credential with: docker exec <container> %s renew-bootstrap --print\n", binaryName())
		}
	}
	// The password has served its purpose; components never see it.
	_ = os.Unsetenv(envPassword)
	return cmdServe([]string{"--config-dir", *directory})
}

func accountID(name string) (int, error) {
	value := os.Getenv(name)
	if value == "" {
		return 10001, nil
	}
	id, err := strconv.Atoi(value)
	if err != nil || id < 1 {
		return 0, errors.New(name + " must be a positive number (the service does not run as root)")
	}
	return id, nil
}

func environmentPassword() (string, error) {
	if path := os.Getenv(envPasswordFile); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("%s: %w", envPasswordFile, err)
		}
		return strings.TrimRight(string(data), "\r\n"), nil
	}
	return os.Getenv(envPassword), nil
}

// cmdSetPassword reads the password from standard input, never from arguments.
func cmdSetPassword(args []string) error {
	flags, directory := newFlags("set-password")
	_ = flags.Parse(args)
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	store, done, err := openStore(*directory)
	if err != nil {
		return err
	}
	defer done()
	if err = NewAdmin(store.dir).setPassword(strings.TrimRight(line, "\r\n")); err != nil {
		return err
	}
	fmt.Println("Administrator password saved.")
	return nil
}

// cmdHealthcheck succeeds while the manager accepts connections.
func cmdHealthcheck(args []string) error {
	flags, directory := newFlags("healthcheck")
	_ = flags.Parse(args)
	return checkManager(*directory)
}

// checkManager connects to the manager port configured in directory.
func checkManager(directory string) error {
	store, err := NewStore(directory, role)
	if err != nil {
		return err
	}
	management := store.blank()["management"].(obj)
	if cfg, err := store.load(); err == nil {
		management = cfg["management"].(obj)
	}
	if management, err = applyEnvironment(management); err != nil {
		return err
	}
	number, err := port(management["port"])
	if err != nil {
		return err
	}
	address := "127.0.0.1"
	if ip, err := netip.ParseAddr(stringValue(management["listen"])); err == nil && !ip.IsUnspecified() {
		address = ip.String()
	}
	connection, err := net.DialTimeout("tcp", net.JoinHostPort(address, strconv.Itoa(number)), 3*time.Second)
	if err != nil {
		return err
	}
	return connection.Close()
}
