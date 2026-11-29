package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// sixStatus reports whether the desktop owner opted in to the SIX kernel
// trial. "ready" means the next boot is staged to try SIX, "downloading:N"
// that N percent of the image has arrived, and "waiting" that the image is
// here but a system update is still on trial, so SIX cannot be staged yet.
func (s *SDBServer) sixStatus() Reply {
	if s.cfg.SixMarker == "" {
		return Reply{Error: "six control not configured"}
	}
	if _, err := os.Stat(s.cfg.SixMarker); err != nil {
		return Reply{OK: true, State: "off"}
	}
	trial, attempts := s.sixTrial()
	if trial && attempts > 0 && s.sixStagedKernel() {
		return Reply{OK: true, State: "ready"}
	}
	if pct, ok := s.sixDownload(); ok {
		return Reply{OK: true, State: fmt.Sprintf("downloading:%d", pct)}
	}
	if trial {
		return Reply{OK: true, State: "waiting"}
	}
	return Reply{OK: true, State: "on"}
}

func (s *SDBServer) sixTrial() (bool, int) {
	if s.cfg.SixBootState == "" {
		return false, 0
	}
	data, err := os.ReadFile(s.cfg.SixBootState)
	if err != nil {
		return false, 0
	}
	var target, trial bool
	var attempts int
	for _, line := range strings.Split(string(data), "\n") {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "target":
			target = value == "next"
		case "trial":
			trial = value == "1"
		case "attempts":
			if n, err := strconv.Atoi(value); err == nil && n > 0 {
				attempts = n
			} else {
				attempts = 0
			}
		}
	}
	return target && trial, attempts
}

func (s *SDBServer) sixStagedKernel() bool {
	want, err := os.ReadFile(filepath.Join(filepath.Dir(s.cfg.SixMarker), "staged"))
	if err != nil {
		return false
	}
	f, err := os.Open(filepath.Join(filepath.Dir(s.cfg.SixBootState), "kernelcache-next.efi"))
	if err != nil {
		return false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return strings.TrimSpace(string(want)) == hex.EncodeToString(h.Sum(nil))
}

func (s *SDBServer) sixDownload() (int, bool) {
	if s.m != nil {
		state := s.m.State(s.cfg.SixUnit)
		if state == "active" || state == "activating" {
			raw, err := os.ReadFile(filepath.Join(filepath.Dir(s.cfg.SixMarker), "progress"))
			if err == nil {
				n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
				if err == nil && n >= 0 && n < 100 {
					return n, true
				}
			}
		}
	}
	if s.cfg.SixDownload == "" {
		return 0, false
	}
	st, err := os.Stat(s.cfg.SixDownload)
	if err != nil {
		return 0, false
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(s.cfg.SixMarker), "size"))
	if err != nil {
		return 0, false
	}
	total, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || total <= 0 || st.Size() >= total {
		return 0, false
	}
	return int(st.Size() * 100 / total), true
}

// setSixEnabled toggles the opt-in marker read by the bridge unit. Enabling
// clears earlier attempt records so the owner gets one fresh trial; disabling
// cancels a trial that is staged but has not run yet.
func (s *SDBServer) setSixEnabled(on bool) Reply {
	s.sixMu.Lock()
	defer s.sixMu.Unlock()
	if s.cfg.SixMarker == "" || s.cfg.SixUnit == "" {
		return Reply{Error: "six control not configured"}
	}
	dir := filepath.Dir(s.cfg.SixMarker)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if on {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Reply{Error: err.Error()}
		}
		_, err := os.Stat(s.cfg.SixMarker)
		fresh := os.IsNotExist(err)
		if err != nil && !fresh {
			return Reply{Error: err.Error()}
		}
		if fresh {
			old, _ := filepath.Glob(filepath.Join(dir, "attempted*"))
			for _, p := range old {
				if err := os.Remove(p); err != nil {
					return Reply{Error: err.Error()}
				}
			}
			if err := writeMarker(s.cfg.SixMarker); err != nil {
				return Reply{Error: err.Error()}
			}
		}
		if err := s.m.StartUnit(ctx, s.cfg.SixUnit); err != nil {
			if fresh {
				_ = os.Remove(s.cfg.SixMarker)
				_ = syncMarkerDir(s.cfg.SixMarker)
			}
			return Reply{Error: err.Error()}
		}
		return s.sixStatus()
	}
	err := os.Remove(s.cfg.SixMarker)
	wasEnabled := err == nil
	if err != nil && !os.IsNotExist(err) {
		return Reply{Error: err.Error()}
	}
	if wasEnabled {
		if err := syncMarkerDir(s.cfg.SixMarker); err != nil {
			_ = writeMarker(s.cfg.SixMarker)
			return Reply{Error: err.Error()}
		}
	}
	if _, ok := s.m.Get(s.cfg.SixUnit); ok {
		_ = s.m.StopUnit(ctx, s.cfg.SixUnit)
	}
	if s.cfg.SixBridge != "" {
		if _, err := os.Stat(s.cfg.SixBridge); err == nil {
			if err := s.m.StartUnit(ctx, "six-bridge-cancel.service"); err != nil {
				if wasEnabled {
					_ = writeMarker(s.cfg.SixMarker)
				}
				return Reply{Error: fmt.Sprintf("cancel SIX: %v", err)}
			}
			return s.sixStatus()
		} else if !os.IsNotExist(err) {
			if wasEnabled {
				_ = writeMarker(s.cfg.SixMarker)
			}
			return Reply{Error: err.Error()}
		}
	}
	if trial, _ := s.sixTrial(); trial && s.sixStagedKernel() {
		if err := writeSynced(s.cfg.SixBootState, []byte("target=active\n")); err != nil {
			return Reply{Error: err.Error()}
		}
	}
	return s.sixStatus()
}

func writeMarker(path string) error {
	return writeSynced(path, nil)
}

func writeSynced(path string, data []byte) error {
	tmp := path + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncMarkerDir(path)
}
