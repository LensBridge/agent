// Package packaging embeds the system files the agent installs itself: its
// systemd units, udev rules, sudoers allow-list, modules-load list, the kiosk
// launcher and the kiosk's local pages. `musallahboard-agent install-system`
// writes them (setup.sh runs it), so a board set up by the curl|bash setup.sh
// (which has no repository checkout) gets exactly these bytes, and there is
// one copy of each.
package packaging

import (
	"bytes"
	"embed"
	"io/fs"

	updateanim "github.com/LensBridge/agent/update-anim"
)

//go:embed *.service *.path start-kiosk.sh starting.html udev sudoers.d modules-load.d rtc networkmanager tmpfiles.d
var files embed.FS

// File is one system file: its name in this directory, where it goes, and
// its mode.
type File struct {
	Name string
	Path string
	Mode fs.FileMode
}

// Units are the systemd units every board has, enabled by install-system.
var Units = []string{
	"musallahboard-agent.service",
	"musallahboard-kiosk.service",
	"musallahboard-agent-update.path",
}

// System is what every board gets.
var System = []File{
	{"musallahboard-agent.service", "/lib/systemd/system/musallahboard-agent.service", 0o644},
	{"musallahboard-kiosk.service", "/lib/systemd/system/musallahboard-kiosk.service", 0o644},
	{"musallahboard-agent-update.path", "/lib/systemd/system/musallahboard-agent-update.path", 0o644},
	{"musallahboard-agent-update.service", "/lib/systemd/system/musallahboard-agent-update.service", 0o644},
	{"musallahboard-usb-import@.service", "/lib/systemd/system/musallahboard-usb-import@.service", 0o644},
	{"udev/90-musallahboard-usb.rules", "/etc/udev/rules.d/90-musallahboard-usb.rules", 0o644},
	{"udev/90-musallahboard-rtc.rules", "/etc/udev/rules.d/90-musallahboard-rtc.rules", 0o644},
	// Every board can use a DS3231 clock module: these do nothing until one is
	// fitted (rtc0 never appears), so they are not optional any more.
	{"rtc/85-musallahboard-rtc.rules", "/etc/udev/rules.d/85-musallahboard-rtc.rules", 0o644},
	{"rtc/musallahboard-rtc.service", "/lib/systemd/system/musallahboard-rtc.service", 0o644},
	{"sudoers.d/musallahboard-agent", "/etc/sudoers.d/musallahboard-agent", 0o440},
	{"modules-load.d/musallahboard.conf", "/etc/modules-load.d/musallahboard.conf", 0o644},
	// The ethernet service port (docs/architecture.md, section 13): dnsmasq
	// answers a laptop's request for its old address at once, and the leases
	// the port handed out are forgotten when it goes down and at boot, so the
	// service-port guard counts only the devices on the cable now. They do
	// nothing on a board whose service port is off.
	{"networkmanager/dnsmasq-shared.conf", "/etc/NetworkManager/dnsmasq-shared.d/musallahboard-service-port.conf", 0o644},
	{"networkmanager/90-musallahboard-service-port", "/etc/NetworkManager/dispatcher.d/90-musallahboard-service-port", 0o755},
	{"tmpfiles.d/musallahboard.conf", "/etc/tmpfiles.d/musallahboard.conf", 0o644},
	{"start-kiosk.sh", "/usr/bin/start-kiosk.sh", 0o755},
	{"starting.html", "/usr/share/musallahboard/starting.html", 0o644},
}

// RTCOverlay is the config.txt line that has a Raspberry Pi's kernel look for
// a DS3231 clock module at boot. install-system adds it to every Pi: with no
// module fitted the driver finds nothing and no rtc0 appears.
const RTCOverlay = "dtoverlay=i2c-rtc,ds3231"

// Obsolete are files earlier versions installed and nothing uses any more;
// install-system removes them (units are disabled first).
var Obsolete = []string{
	// The kiosk loaded the URL in kiosk-url and was restarted when it
	// changed; it always loads the local server now.
	"/lib/systemd/system/musallahboard-kiosk-watch.path",
	"/lib/systemd/system/musallahboard-kiosk-reload.service",
	"/etc/musallahboard/kiosk-url",
	// The enrollment splash; an unprovisioned board's screen is served by
	// the local server now.
	"/usr/share/musallahboard/waiting.html",
}

// screenCSS is the marker in starting.html that Read replaces with the
// update screen's stylesheet and the shared screen styles.
const screenCSS = "/*{{screen-css}}*/"

// Read returns the embedded file named name. starting.html comes back with
// the update screen's style filled in, so the page on disk is complete; the
// cursor theme's files are generated (cursors.go).
func Read(name string) ([]byte, error) {
	if b, ok := generated(name); ok {
		return b, nil
	}
	b, err := files.ReadFile(name)
	if err != nil || name != "starting.html" {
		return b, err
	}
	return bytes.Replace(b, []byte(screenCSS), []byte(updateanim.Style+updateanim.SharedCSS), 1), nil
}
