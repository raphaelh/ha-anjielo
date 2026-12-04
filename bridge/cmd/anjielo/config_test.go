package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clearEnv empties every variable loadConfig reads, so the host environment
// cannot leak into a test.
func clearEnv(t *testing.T) {
	for _, k := range []string{"TUYA_DEVICE_ID", "TUYA_IP", "TUYA_LOCAL_KEY", "TUYA_LOCAL_KEY_FILE",
		"DEVICES_JSON", "DEVICE_PASSWORD", "DEVICE_PASSWORD_FILE", "DEVICE_NAME", "API_TOKEN",
		"API_TOKEN_FILE", "STREAM_ADDR", "API_ADDR", "RTSP_ADDR"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
}

func TestSecretEnvThenFile(t *testing.T) {
	clearEnv(t)
	if v, err := secret("DEVICE_PASSWORD"); v != "" || err != nil {
		t.Fatalf("unset: %q %v", v, err)
	}
	f := filepath.Join(t.TempDir(), "pw")
	_ = os.WriteFile(f, []byte(" filepw\n"), 0o600)
	t.Setenv("DEVICE_PASSWORD_FILE", f)
	if v, _ := secret("DEVICE_PASSWORD"); v != "filepw" {
		t.Errorf("file: %q", v)
	}
	t.Setenv("DEVICE_PASSWORD", "envpw")
	if v, _ := secret("DEVICE_PASSWORD"); v != "envpw" {
		t.Errorf("env must win: %q", v)
	}
	t.Setenv("DEVICE_PASSWORD", "")
	t.Setenv("DEVICE_PASSWORD_FILE", filepath.Join(t.TempDir(), "missing"))
	if _, err := secret("DEVICE_PASSWORD"); err == nil {
		t.Error("an unreadable _FILE must be an error")
	}
}

func TestLoadOrCreateToken(t *testing.T) {
	f := filepath.Join(t.TempDir(), "api_token")
	tok, err := loadOrCreateToken(f)
	if err != nil || len(tok) != 64 {
		t.Fatalf("generated: %q %v", tok, err)
	}
	if st, _ := os.Stat(f); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}
	if again, _ := loadOrCreateToken(f); again != tok {
		t.Error("the stored token must be reused")
	}
	if _, err := loadOrCreateToken(filepath.Join(t.TempDir(), "no", "dir", "tok")); err == nil {
		t.Error("an unwritable path must be an error")
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Setenv("TUYA_DEVICE_ID", "dev")
	t.Setenv("TUYA_IP", "192.0.2.10")
	t.Setenv("TUYA_LOCAL_KEY", "key")
	t.Setenv("API_TOKEN_FILE", filepath.Join(dir, "api_token"))
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Name != "Intercom" || cfg.StreamAddr != "" || cfg.Password != "" {
		t.Errorf("defaults: name=%q stream=%q password=%q", cfg.Name, cfg.StreamAddr, cfg.Password)
	}
	if cfg.APIToken == "" {
		t.Error("a token must be generated when none is given")
	}
	if cfg.PhotoSeries != 4 {
		t.Errorf("PhotoSeries = %d, want 4", cfg.PhotoSeries)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "api_token"))
	if strings.TrimSpace(string(raw)) != cfg.APIToken {
		t.Error("the generated token must be stored")
	}
}

func TestLoadConfigDevicesJSON(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	devs := filepath.Join(dir, "devices.json")
	_ = os.WriteFile(devs, []byte(`[{"id":"dev","key":"filekey","ip":"192.0.2.10","name":"Door"}]`), 0o600)
	t.Setenv("DEVICES_JSON", devs)
	t.Setenv("TUYA_LOCAL_KEY", "envkey")
	t.Setenv("API_TOKEN", "tok")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DeviceID != "dev" || cfg.IP != "192.0.2.10" || cfg.Name != "Door" || cfg.LocalKey != "envkey" {
		t.Errorf("cfg = %+v", cfg)
	}
	if cfg.APIToken != "tok" {
		t.Errorf("API_TOKEN must win: %q", cfg.APIToken)
	}
	if _, err := os.Stat(filepath.Join(dir, "api_token")); err == nil {
		t.Error("no token file when API_TOKEN is set")
	}
}

func TestLoadConfigIncomplete(t *testing.T) {
	clearEnv(t)
	t.Setenv("API_TOKEN_FILE", filepath.Join(t.TempDir(), "api_token"))
	t.Setenv("TUYA_IP", "192.0.2.10")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "local_key") {
		t.Errorf("err = %v", err)
	}
	if _, err := os.Stat(os.Getenv("API_TOKEN_FILE")); err == nil {
		t.Error("no token written for an invalid configuration")
	}
}

func TestLogLevel(t *testing.T) {
	for in, want := range map[string]slog.Level{"": slog.LevelInfo, "INFO": slog.LevelInfo,
		"debug": slog.LevelDebug, "DEBUG": slog.LevelDebug, "warning": slog.LevelWarn,
		"warn": slog.LevelWarn, "error": slog.LevelError, "bogus": slog.LevelInfo} {
		if got := logLevel(in); got != want {
			t.Errorf("logLevel(%q) = %v, want %v", in, got, want)
		}
	}
}

// The removed tuning variables are ignored: fixed values only.
func TestLoadConfigIgnoresRemovedTuning(t *testing.T) {
	clearEnv(t)
	t.Setenv("TUYA_DEVICE_ID", "dev")
	t.Setenv("TUYA_IP", "192.0.2.10")
	t.Setenv("TUYA_LOCAL_KEY", "key")
	t.Setenv("API_TOKEN", "tok")
	t.Setenv("PHOTO_SERIES", "0")
	t.Setenv("MEDIA_LINGER", "1m")
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PhotoSeries != 4 || cfg.Linger != 5*time.Second {
		t.Errorf("PhotoSeries %d, Linger %v: want 4, 5s", cfg.PhotoSeries, cfg.Linger)
	}
}
