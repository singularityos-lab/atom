package control

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/singularityos-lab/atom/internal/core"
	"github.com/singularityos-lab/atom/internal/unit"
)

func TestSixSwitchGatesTrial(t *testing.T) {
	dir := t.TempDir()
	units := filepath.Join(dir, "units")
	if err := os.Mkdir(units, 0o755); err != nil {
		t.Fatal(err)
	}
	writeUnit(t, units, "base.target", "[Unit]\n")
	writeUnit(t, units, "six-bridge.service", "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n")
	m, err := core.Build(&unit.Loader{Paths: []string{units}}, "base.target")
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "boot-state")
	if err := os.WriteFile(state, []byte("target=active\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "six", "enabled")
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatal(err)
	}
	attempt := filepath.Join(dir, "six", "attempted-0123456789abcdef")
	if err := os.WriteFile(attempt, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	srv := &SDBServer{m: m, cfg: SDBConfig{
		SixUnit:      "six-bridge.service",
		SixMarker:    marker,
		SixBootState: state,
	}}

	if rep := srv.sixStatus(); !rep.OK || rep.State != "off" {
		t.Fatalf("initial: %+v", rep)
	}
	if rep := srv.setSixEnabled(true); !rep.OK || rep.State != "on" {
		t.Fatalf("enable: %+v", rep)
	}
	if _, err := os.Stat(attempt); !os.IsNotExist(err) {
		t.Fatalf("attempt record kept: %v", err)
	}
	if got := m.State("six-bridge.service"); got != "active" {
		t.Fatalf("unit state %q", got)
	}

	progress := filepath.Join(dir, "six", "progress")
	if err := os.WriteFile(progress, []byte("42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.sixStatus(); !rep.OK || rep.State != "downloading:42" {
		t.Fatalf("signed updater progress: %+v", rep)
	}
	if err := os.WriteFile(progress, []byte("100\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.sixStatus(); !rep.OK || rep.State != "on" {
		t.Fatalf("premature completion: %+v", rep)
	}

	fetch := filepath.Join(dir, "six-active.erofs.tmp")
	srv.cfg.SixDownload = fetch
	if err := os.WriteFile(filepath.Join(dir, "six", "size"), []byte("200\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fetch, make([]byte, 50), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.sixStatus(); !rep.OK || rep.State != "downloading:25" {
		t.Fatalf("downloading: %+v", rep)
	}
	if err := os.WriteFile(fetch, make([]byte, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.sixStatus(); !rep.OK || rep.State != "on" {
		t.Fatalf("downloaded: %+v", rep)
	}

	update := []byte("target=next\ntrial=1\nattempts=3\n")
	if err := os.WriteFile(state, update, 0o644); err != nil {
		t.Fatal(err)
	}
	kernel := filepath.Join(dir, "kernelcache-next.efi")
	if err := os.WriteFile(kernel, []byte("system update kernel"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.sixStatus(); !rep.OK || rep.State != "waiting" {
		t.Fatalf("update on trial: %+v", rep)
	}
	if rep := srv.setSixEnabled(false); !rep.OK || rep.State != "off" {
		t.Fatalf("disable during update trial: %+v", rep)
	}
	if data, err := os.ReadFile(state); err != nil || string(data) != string(update) {
		t.Fatalf("update trial touched: %q %v", data, err)
	}
	if rep := srv.setSixEnabled(true); !rep.OK || rep.State != "waiting" {
		t.Fatalf("re-enable: %+v", rep)
	}

	if err := os.WriteFile(kernel, []byte("six kernel"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("target=next\ntrial=1\nattempts=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	staged := "c1d1e1f1"
	if err := os.WriteFile(filepath.Join(dir, "six", "staged"), []byte(staged+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.sixStatus(); !rep.OK || rep.State != "waiting" {
		t.Fatalf("foreign staged record: %+v", rep)
	}
	sum := sha256.Sum256([]byte("six kernel"))
	if err := os.WriteFile(filepath.Join(dir, "six", "staged"), []byte(hex.EncodeToString(sum[:])+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.sixStatus(); !rep.OK || rep.State != "ready" {
		t.Fatalf("staged: %+v", rep)
	}
	for _, attempts := range []string{"0", "-1", "invalid"} {
		exhausted := "target=next\ntrial=1\nattempts=" + attempts + "\n"
		if err := os.WriteFile(state, []byte(exhausted), 0o644); err != nil {
			t.Fatal(err)
		}
		if rep := srv.sixStatus(); !rep.OK || rep.State != "waiting" {
			t.Fatalf("invalid or exhausted attempts %q reported as ready: %+v", attempts, rep)
		}
	}
	if rep := srv.setSixEnabled(false); !rep.OK || rep.State != "off" {
		t.Fatalf("disable: %+v", rep)
	}
	data, err := os.ReadFile(state)
	if err != nil || string(data) != "target=active\n" {
		t.Fatalf("staged trial not cancelled: %q %v", data, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("marker kept: %v", err)
	}
}

func TestSixOTAToggleDelegatesCancellation(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "enabled")
	state := filepath.Join(dir, "boot-state")
	canceled := filepath.Join(dir, "canceled")
	bridge := filepath.Join(dir, "six-bridge-ota")
	script := "#!/bin/sh\nset -eu\ntest ! -e \"$1\"\n: > \"$2\"\n"
	if err := os.WriteFile(bridge, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	writeUnit(t, dir, "base.target", "[Unit]\n")
	writeUnit(t, dir, "six-bridge.service", "[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/bin/true\n")
	writeUnit(t, dir, "six-bridge-cancel.service",
		"[Service]\nType=oneshot\nExecStart="+bridge+" "+marker+" "+canceled+"\n")
	m, err := core.Build(&unit.Loader{Paths: []string{dir}}, "base.target")
	if err != nil {
		t.Fatal(err)
	}
	srv := &SDBServer{m: m, cfg: SDBConfig{
		SixUnit: "six-bridge.service", SixBridge: bridge, SixMarker: marker, SixBootState: state,
	}}
	if rep := srv.setSixEnabled(true); !rep.OK {
		t.Fatalf("enable: %+v", rep)
	}
	if err := os.WriteFile(filepath.Join(dir, "attempted"), []byte("v417"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep := srv.setSixEnabled(true); !rep.OK {
		t.Fatalf("second enable: %+v", rep)
	}
	if _, err := os.Stat(filepath.Join(dir, "attempted")); err != nil {
		t.Fatalf("second enable cleared the attempt: %v", err)
	}
	if rep := srv.setSixEnabled(false); !rep.OK || rep.State != "off" {
		t.Fatalf("disable: %+v", rep)
	}
	if _, err := os.Stat(canceled); err != nil {
		t.Fatalf("cancel unit did not run: %v", err)
	}
	if err := os.WriteFile(bridge, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if rep := srv.setSixEnabled(true); !rep.OK {
		t.Fatalf("re-enable: %+v", rep)
	}
	if rep := srv.setSixEnabled(false); rep.OK || rep.Error == "" {
		t.Fatalf("failed cancellation reported success: %+v", rep)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("failed cancellation left the toggle off: %v", err)
	}
}
