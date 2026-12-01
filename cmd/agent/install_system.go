package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/LensBridge/agent/internal/core/config"
	"github.com/LensBridge/agent/internal/core/fsutil"
	"github.com/LensBridge/agent/packaging"
)

// runInstallSystem is `install-system`: write the system files embedded in
// this binary (packaging/): the systemd units, udev rules, the sudoers
// allow-list, the modules-load list, the kiosk launcher and the kiosk's local
// page, and, on a Raspberry Pi, the config.txt line that looks for a DS3231
// clock module. setup.sh runs it once the binary is in place, and the updater
// after every agent update. It is idempotent: a file that already has the
// right bytes and mode is left alone, and running it again changes nothing.
func runInstallSystem(args []string) {
	fs := flag.NewFlagSet("install-system", flag.ExitOnError)
	// Every board gets RTC support now; --rtc is still accepted so that older
	// setup scripts and notes keep working.
	_ = fs.Bool("rtc", false, "no effect: every board is ready for a DS3231 RTC")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: sudo musallahboard-agent install-system")
		os.Exit(2)
	}
	requireRoot("install-system")
	changed, err := installSystem("/", packaging.System, packaging.Obsolete, runVisudo)
	for _, c := range changed {
		fmt.Println("  " + c)
	}
	if err != nil {
		fail("%v", err)
	}
	// Optional: a board whose boot partition cannot be written still gets
	// everything else, and the next run tries again.
	rtc, rtcErr := ensureRTCOverlay("/")
	if rtc != "" {
		fmt.Println("  " + rtc)
	}
	if rtcErr != nil {
		warnf("RTC detection not set up: %v", rtcErr)
	}
	// A board whose service port is on gets the current DHCP client settings
	// for eth0 (serviceport_cli.go), so an update brings the faster service
	// port to boards set up before them. It changes nothing on a cable that
	// is plugged in now: NetworkManager uses them from the next connection.
	lan := ""
	if cfg, err := config.Load(defaultConfigPath); err == nil && cfg.ServicePort() {
		if ok, err := tuneLANForServicePort(); err != nil {
			warnf("service port: %v", err)
		} else if ok {
			lan = "configured NetworkManager connection " + lanConn + " for the service port"
			fmt.Println("  " + lan)
		}
	}
	if len(changed) == 0 && rtc == "" && lan == "" {
		fmt.Println("System files are up to date.")
	}

	// Each step is idempotent; failures are reported but do not stop the
	// rest (a VM has no exfat module, say).
	for _, cmd := range [][]string{
		{"systemctl", "daemon-reload"},
		append([]string{"systemctl", "enable", "--quiet"}, packaging.Units...),
		{"udevadm", "control", "--reload"},
		// Apply the rtc0 permissions now. Not the block subsystem: that
		// would start an import from a stick that happens to be plugged in.
		{"udevadm", "trigger", "--subsystem-match=rtc", "--action=change"},
		// The USB helper's sandbox (ProtectKernelModules=yes) cannot load
		// filesystem drivers; modules-load.d loads them at boot, this now.
		{"modprobe", "-a", "exfat", "ntfs3"},
	} {
		if out, err := runCmd(cmd[0], cmd[1:]...); err != nil {
			warnf("%s: %v %s", strings.Join(cmd, " "), err, firstLine(out))
		}
	}
}

// installSystem writes files under root (normally "/"), removes the obsolete
// paths, and returns a line for everything it changed. check validates a
// sudoers file before it is put in place.
func installSystem(root string, files []packaging.File, obsolete []string, check func(path string) error) ([]string, error) {
	var changed []string
	for _, f := range files {
		data, err := packaging.Read(f.Name)
		if err != nil {
			return changed, err
		}
		dst := filepath.Join(root, f.Path)
		if old, err := os.ReadFile(dst); err == nil && bytes.Equal(old, data) {
			if fi, err := os.Stat(dst); err == nil && fi.Mode().Perm() == f.Mode {
				continue
			}
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return changed, err
		}
		if strings.HasPrefix(f.Path, "/etc/sudoers.d/") {
			// A broken sudoers file breaks sudo for everyone: check it
			// first, under a name sudo ignores (it has a dot).
			tmp := dst + ".new"
			if err := fsutil.WriteAtomic(tmp, data, f.Mode); err != nil {
				return changed, err
			}
			if err := check(tmp); err != nil {
				os.Remove(tmp)
				return changed, fmt.Errorf("%s failed validation: %w", f.Path, err)
			}
			if err := os.Rename(tmp, dst); err != nil {
				return changed, err
			}
		} else if err := fsutil.WriteAtomic(dst, data, f.Mode); err != nil {
			return changed, fmt.Errorf("write %s: %w", f.Path, err)
		}
		// WriteAtomic's mode is subject to the umask.
		if err := os.Chmod(dst, f.Mode); err != nil {
			return changed, err
		}
		changed = append(changed, "wrote "+f.Path)
	}
	for _, p := range obsolete {
		dst := filepath.Join(root, p)
		if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if root == "/" && strings.HasPrefix(p, "/lib/systemd/system/") {
			_, _ = runCmd("systemctl", "disable", "--now", "--quiet", filepath.Base(p))
		}
		if err := os.Remove(dst); err != nil {
			return changed, err
		}
		changed = append(changed, "removed "+p)
	}
	return changed, nil
}

func runVisudo(path string) error {
	if out, err := runCmd("visudo", "-c", "-f", path); err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

// bootConfigs are where a Raspberry Pi's config.txt lives: /boot/firmware on
// Raspberry Pi OS bookworm and later, /boot before that.
var bootConfigs = []string{"/boot/firmware/config.txt", "/boot/config.txt"}

// rtcOverlayBlock is what ensureRTCOverlay appends. The [all] filter makes
// the line apply whatever conditional section ([pi4], [cm5], ...) the file
// happened to end in.
const rtcOverlayBlock = "\n# MusallahBoard: use a DS3231 clock module if one is fitted (nothing\n" +
	"# happens if not). Added by musallahboard-agent install-system.\n[all]\n" +
	packaging.RTCOverlay + "\n"

// ensureRTCOverlay adds packaging.RTCOverlay to the Pi's config.txt under
// root, so the kernel looks for a DS3231 at boot: fitting one is then all it
// takes. With no module the driver finds nothing and no rtc0 appears. It
// returns a line describing the change, or "" when there was nothing to do:
// not a Raspberry Pi (no config.txt, as in the test VM), or an i2c-rtc
// overlay is already there, the ds3231 one or one for another clock chip,
// which is left as it is. The change takes effect at the next boot.
func ensureRTCOverlay(root string) (string, error) {
	var path string
	for _, p := range bootConfigs {
		if fi, err := os.Stat(filepath.Join(root, p)); err == nil && fi.Mode().IsRegular() {
			path = p
			break
		}
	}
	if path == "" {
		return "", nil
	}
	dst := filepath.Join(root, path)
	old, err := os.ReadFile(dst)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(old), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "dtoverlay=i2c-rtc") {
			return "", nil
		}
	}
	data := append([]byte{}, old...)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		data = append(data, '\n')
	}
	data = append(data, rtcOverlayBlock...)
	if err := replaceOnFAT(dst, data); err != nil {
		return "", fmt.Errorf("add %s to %s: %w", packaging.RTCOverlay, path, err)
	}
	return fmt.Sprintf("added %s to %s (a DS3231 clock module is used from the next restart)", packaging.RTCOverlay, path), nil
}

// replaceOnFAT replaces path with data, all or nothing: a new file beside it,
// synced, renamed over it. Unlike fsutil.WriteAtomic it sets no owner or
// mode: the boot partition is FAT, which has neither, and refuses a chmod to
// anything its mount options do not already give.
func replaceOnFAT(path string, data []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return fsutil.SyncDir(dir)
}
