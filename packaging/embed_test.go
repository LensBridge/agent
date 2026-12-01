package packaging

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/LensBridge/agent/internal/core/portguard"
)

// The installed starting page is file:// and needs nothing from anyone: it
// must carry the update screen's style, font included, with the marker gone.
func TestStartingPageCarriesTheScreenStyle(t *testing.T) {
	b, err := Read("starting.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, screenCSS) {
		t.Fatal("marker left in starting.html")
	}
	for _, want := range []string{"@font-face", "@property --bg-h", ".focal", "MusallahBoard is starting", "/_mb/alive.gif"} {
		if !strings.Contains(s, want) {
			t.Errorf("starting.html has no %q", want)
		}
	}
	if strings.Contains(s, "https://") {
		t.Error("starting.html must not load anything from the network")
	}
}

// The cursor theme: a valid Xcursor file whose one pixel is transparent,
// installed under every cursor name, in the "default" theme cage loads.
func TestCursorThemeIsTransparent(t *testing.T) {
	b, err := Read(cursorFile)
	if err != nil {
		t.Fatal(err)
	}
	le := func(off int) uint32 {
		return uint32(b[off]) | uint32(b[off+1])<<8 | uint32(b[off+2])<<16 | uint32(b[off+3])<<24
	}
	if string(b[:4]) != "Xcur" || le(4) != 16 || le(12) != 1 {
		t.Fatalf("not an Xcursor file with one entry: % x", b[:16])
	}
	pos := int(le(24))
	if le(16) != 0xfffd0002 || pos != 28 || le(pos) != 36 || le(pos+4) != 0xfffd0002 {
		t.Fatalf("bad table of contents or image chunk: % x", b)
	}
	if w, h := le(pos+16), le(pos+20); w != 1 || h != 1 {
		t.Fatalf("image %dx%d", w, h)
	}
	if px := le(pos + 36); px != 0 || len(b) != pos+40 {
		t.Fatalf("pixel %#x, length %d", px, len(b))
	}

	want := map[string]bool{}
	for _, n := range []string{"default", "left_ptr", "pointer", "text"} {
		want[CursorDir+"/default/cursors/"+n] = true
	}
	want[CursorDir+"/default/index.theme"] = true
	for _, f := range System {
		if want[f.Path] {
			if _, err := Read(f.Name); err != nil {
				t.Errorf("%s: %v", f.Path, err)
			}
			delete(want, f.Path)
		}
	}
	if len(want) > 0 {
		t.Errorf("not installed: %v", want)
	}
}

// The service port's NetworkManager files name the same connection and
// leases file as the guard, and the dispatcher script deletes the leases
// exactly when that connection goes down.
func TestServicePortFiles(t *testing.T) {
	read := func(name string) string {
		b, err := Read(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if !regexp.MustCompile(`(?m)^dhcp-authoritative$`).MatchString(read("networkmanager/dnsmasq-shared.conf")) {
		t.Error("dnsmasq-shared.conf does not make dnsmasq authoritative")
	}
	if !strings.Contains(read("tmpfiles.d/musallahboard.conf"), "\nr "+portguard.LeasesPath+"\n") {
		t.Error("tmpfiles.d does not remove " + portguard.LeasesPath + " at boot")
	}
	script := read("networkmanager/90-musallahboard-service-port")
	if !strings.Contains(script, `"`+portguard.Conn+`"`) || !strings.Contains(script, " "+portguard.LeasesPath+"\n") {
		t.Fatal("dispatcher script names another connection or leases file than the guard")
	}
	installed := map[string]fs.FileMode{}
	for _, f := range System {
		installed[f.Path] = f.Mode
	}
	for path, mode := range map[string]fs.FileMode{
		"/etc/NetworkManager/dnsmasq-shared.d/musallahboard-service-port.conf": 0o644,
		"/etc/NetworkManager/dispatcher.d/90-musallahboard-service-port":       0o755,
		"/etc/tmpfiles.d/musallahboard.conf":                                   0o644,
	} {
		if installed[path] != mode {
			t.Errorf("%s installed with mode %v, want %v", path, installed[path], mode)
		}
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	leases := filepath.Join(dir, "leases")
	path := filepath.Join(dir, "script")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(script, portguard.LeasesPath, leases)), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		action, conn string
		removed      bool
	}{
		{"up", portguard.Conn, false},
		{"down", portguard.LANConn, false},
		{"down", "", false},
		{"down", portguard.Conn, true},
	} {
		if err := os.WriteFile(leases, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(sh, path, "eth0", c.action)
		cmd.Env = []string{"CONNECTION_ID=" + c.conn}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %q: %v %s", c.action, c.conn, err, out)
		}
		_, err := os.Stat(leases)
		if removed := errors.Is(err, fs.ErrNotExist); removed != c.removed {
			t.Errorf("%s %q: leases removed = %v, want %v", c.action, c.conn, removed, c.removed)
		}
	}
}
