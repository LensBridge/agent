package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LensBridge/agent/packaging"
)

func TestInstallSystemIsIdempotent(t *testing.T) {
	root := t.TempDir()
	old := filepath.Join(root, "etc/musallahboard/kiosk-url")
	if err := os.MkdirAll(filepath.Dir(old), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(old, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	checked := 0
	check := func(string) error { checked++; return nil }

	changed, err := installSystem(root, packaging.System, []string{"/etc/musallahboard/kiosk-url"}, check)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != len(packaging.System)+1 || checked != 1 {
		t.Fatalf("first run changed %d (want %d), sudoers checked %d times", len(changed), len(packaging.System)+1, checked)
	}
	for _, f := range packaging.System {
		fi, err := os.Stat(filepath.Join(root, f.Path))
		if err != nil || fi.Mode().Perm() != f.Mode {
			t.Errorf("%s: %v, mode %v want %v", f.Path, err, fi.Mode().Perm(), f.Mode)
		}
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Error("obsolete file kept")
	}

	changed, err = installSystem(root, packaging.System, []string{"/etc/musallahboard/kiosk-url"}, check)
	if err != nil || len(changed) != 0 {
		t.Fatalf("second run changed %v, %v", changed, err)
	}
}

// A sudoers file that fails validation is never put in place.
func TestInstallSystemRefusesBadSudoers(t *testing.T) {
	root := t.TempDir()
	_, err := installSystem(root, packaging.System, nil, func(string) error { return errors.New("syntax error") })
	if err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(filepath.Join(root, "etc/sudoers.d/musallahboard-agent")); err == nil {
		t.Fatal("unvalidated sudoers installed")
	}
	if m, _ := filepath.Glob(filepath.Join(root, "etc/sudoers.d/*")); len(m) != 0 {
		t.Fatalf("left behind: %v", m)
	}
}

// A Pi's config.txt gets the DS3231 overlay once, under [all], and keeps
// everything it had; a second run changes nothing.
func TestRTCOverlayAddedOnce(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "boot/firmware/config.txt")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := "dtparam=audio=on\n[cm5]\ndtoverlay=dwc2,dr_mode=host" // no final newline
	if err := os.WriteFile(cfg, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	msg, err := ensureRTCOverlay(root)
	if err != nil || msg == "" {
		t.Fatalf("first run: %q, %v", msg, err)
	}
	got, _ := os.ReadFile(cfg)
	if want := orig + "\n" + rtcOverlayBlock; string(got) != want {
		t.Fatalf("config.txt:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(string(got), "[all]\n"+packaging.RTCOverlay+"\n") {
		t.Fatal("overlay not under [all]")
	}
	if left, _ := filepath.Glob(filepath.Join(root, "boot/firmware/.*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}

	if msg, err := ensureRTCOverlay(root); err != nil || msg != "" {
		t.Fatalf("second run: %q, %v", msg, err)
	}
	if again, _ := os.ReadFile(cfg); string(again) != string(got) {
		t.Fatal("second run changed config.txt")
	}
}

// An i2c-rtc overlay that is already there, for this chip or another, is left
// alone; so is a machine with no config.txt (not a Raspberry Pi: the VM).
func TestRTCOverlayLeavesExistingAndNonPiAlone(t *testing.T) {
	for _, existing := range []string{packaging.RTCOverlay, "  dtoverlay=i2c-rtc,pcf8523"} {
		root := t.TempDir()
		cfg := filepath.Join(root, "boot/config.txt") // the pre-bookworm place
		if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "dtparam=i2c_arm=on\n" + existing + "\n"
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if msg, err := ensureRTCOverlay(root); err != nil || msg != "" {
			t.Fatalf("%q: %q, %v", existing, msg, err)
		}
		if got, _ := os.ReadFile(cfg); string(got) != body {
			t.Fatalf("%q: config.txt changed:\n%s", existing, got)
		}
	}
	if msg, err := ensureRTCOverlay(t.TempDir()); err != nil || msg != "" {
		t.Fatalf("no config.txt: %q, %v", msg, err)
	}
}

// The RTC's boot-time read and its udev trigger are on every board now.
func TestEveryBoardGetsTheRTCFiles(t *testing.T) {
	want := map[string]bool{
		"/etc/udev/rules.d/85-musallahboard-rtc.rules":  true,
		"/lib/systemd/system/musallahboard-rtc.service": true,
		"/etc/udev/rules.d/90-musallahboard-rtc.rules":  true,
	}
	for _, f := range packaging.System {
		delete(want, f.Path)
	}
	if len(want) != 0 {
		t.Fatalf("not installed on every board: %v", want)
	}
}
