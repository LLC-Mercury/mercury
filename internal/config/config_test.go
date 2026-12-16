package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func loadWith(t *testing.T, vars map[string]string) (*Config, error) {
	t.Helper()
	for _, k := range []string{"MERCURY_SMTP_HOST", "MERCURY_SMTP_PORT", "MERCURY_SMTP_USER", "MERCURY_SMTP_PASSWORD",
		"MERCURY_SMTP_FROM", "MERCURY_SMTP_TLS", "MERCURY_TELEGRAM_API_URL", "MERCURY_PYTHON_SIDECAR_URL", "MERCURY_PYTHON_SIDECAR_TOKEN", "MERCURY_MARKETPLACE_INDEXES", "MERCURY_CLAMAV_ADDR", "MERCURY_CLAMAV_TIMEOUT"} {
		t.Setenv(k, "")
	}
	t.Setenv("MERCURY_MASTER_KEY", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	for k, v := range vars {
		t.Setenv(k, v)
	}
	return Load([]string{"-data", t.TempDir()})
}

func TestSMTPOffByDefault(t *testing.T) {
	c, err := loadWith(t, map[string]string{"MERCURY_SMTP_FROM": "bot@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if c.SMTP != (SMTP{}) {
		t.Fatalf("SMTP without a host: %+v", c.SMTP)
	}
}

func TestSMTPDefaults(t *testing.T) {
	c, err := loadWith(t, map[string]string{"MERCURY_SMTP_HOST": "smtp.example.com", "MERCURY_SMTP_FROM": "Mercury <bot@example.com>",
		"MERCURY_SMTP_USER": "bot", "MERCURY_SMTP_PASSWORD": "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if c.SMTP.Port != 587 || c.SMTP.TLS != "starttls" || c.SMTP.Password != "pw" {
		t.Fatalf("defaults: %+v", c.SMTP)
	}
	c, err = loadWith(t, map[string]string{"MERCURY_SMTP_HOST": "smtp.example.com", "MERCURY_SMTP_FROM": "bot@example.com", "MERCURY_SMTP_TLS": "TLS"})
	if err != nil {
		t.Fatal(err)
	}
	if c.SMTP.Port != 465 || c.SMTP.TLS != "tls" {
		t.Fatalf("implicit TLS: %+v", c.SMTP)
	}
}

func TestSMTPRejects(t *testing.T) {
	cases := map[string]map[string]string{
		"no from":       {"MERCURY_SMTP_HOST": "smtp.example.com"},
		"bad from":      {"MERCURY_SMTP_HOST": "smtp.example.com", "MERCURY_SMTP_FROM": "not an address"},
		"bad tls":       {"MERCURY_SMTP_HOST": "smtp.example.com", "MERCURY_SMTP_FROM": "a@example.com", "MERCURY_SMTP_TLS": "ssl"},
		"bad port":      {"MERCURY_SMTP_HOST": "smtp.example.com", "MERCURY_SMTP_FROM": "a@example.com", "MERCURY_SMTP_PORT": "70000"},
		"public none":   {"MERCURY_SMTP_HOST": "8.8.8.8", "MERCURY_SMTP_FROM": "a@example.com", "MERCURY_SMTP_TLS": "none"},
		"password only": {"MERCURY_SMTP_HOST": "smtp.example.com", "MERCURY_SMTP_FROM": "a@example.com", "MERCURY_SMTP_PASSWORD": "pw"},
		"bad telegram":  {"MERCURY_TELEGRAM_API_URL": "ftp://x"},
	}
	for name, vars := range cases {
		if _, err := loadWith(t, vars); err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "pw") {
			t.Errorf("%s: the password leaked into the error: %v", name, err)
		}
	}
	for _, host := range []string{"127.0.0.1", "10.0.0.5", "localhost", "mailhog"} {
		if _, err := loadWith(t, map[string]string{"MERCURY_SMTP_HOST": host, "MERCURY_SMTP_FROM": "a@example.com", "MERCURY_SMTP_TLS": "none"}); err != nil {
			t.Errorf("none for %s: %v", host, err)
		}
	}
}

func TestPythonSidecar(t *testing.T) {
	c, err := loadWith(t, nil)
	if err != nil || c.PythonSidecarURL != "" || c.PythonSidecarToken != "" {
		t.Fatalf("off by default: %+v %v", c, err)
	}
	c, err = loadWith(t, map[string]string{"MERCURY_PYTHON_SIDECAR_URL": " http://127.0.0.1:8800/ ", "MERCURY_PYTHON_SIDECAR_TOKEN": "tok"})
	if err != nil || c.PythonSidecarURL != "http://127.0.0.1:8800" || c.PythonSidecarToken != "tok" {
		t.Fatalf("%q %v", c.PythonSidecarURL, err)
	}
	for _, bad := range []string{"ftp://x", "127.0.0.1:8800", "http://"} {
		if _, err := loadWith(t, map[string]string{"MERCURY_PYTHON_SIDECAR_URL": bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPythonRuntimeSettings(t *testing.T) {
	c, err := loadWith(t, nil)
	if err != nil || c.Python.Warm != 2 || c.Python.MaxRuns < 2 || c.Python.MemoryMB != 512 || c.Python.Network || c.Python.Archive != "" || c.Python.IndexURL != "" {
		t.Fatalf("defaults: %+v %v", c.Python, err)
	}
	c, err = loadWith(t, map[string]string{"MERCURY_PYTHON_WARM": "0", "MERCURY_PYTHON_MAX_RUNS": "3", "MERCURY_PYTHON_MEMORY_MB": "0",
		"MERCURY_PYTHON_NETWORK": "true", "MERCURY_PYTHON_ARCHIVE": " /x/py.tar.gz ", "MERCURY_PYTHON_INDEX_URL": "https://pypi.example/simple"})
	if err != nil || c.Python.Warm != 0 || c.Python.MaxRuns != 3 || c.Python.MemoryMB != 0 || !c.Python.Network ||
		c.Python.Archive != "/x/py.tar.gz" || c.Python.IndexURL != "https://pypi.example/simple" {
		t.Fatalf("%+v %v", c.Python, err)
	}
	for k, v := range map[string]string{"MERCURY_PYTHON_WARM": "99", "MERCURY_PYTHON_MAX_RUNS": "0", "MERCURY_PYTHON_MEMORY_MB": "-5", "MERCURY_PYTHON_INDEX_URL": "--evil"} {
		if _, err := loadWith(t, map[string]string{k: v}); err == nil {
			t.Errorf("%s=%s accepted", k, v)
		}
	}
}

func TestMarketplaceIndexes(t *testing.T) {
	c, err := loadWith(t, map[string]string{"MERCURY_MARKETPLACE_INDEXES": " https://a.example.com/i.json, http://b.example.org/x.json ,"})
	if err != nil || len(c.MarketplaceIndexes) != 2 || c.MarketplaceIndexes[1] != "http://b.example.org/x.json" {
		t.Fatalf("indexes: %v %v", c.MarketplaceIndexes, err)
	}
	if c, err = loadWith(t, nil); err != nil || len(c.MarketplaceIndexes) != 0 {
		t.Fatalf("default: %v %v", c.MarketplaceIndexes, err)
	}
	for _, bad := range []string{"ftp://a.example.com/i.json", "not a url", "https://user:pw@a.example.com/i.json"} {
		if _, err := loadWith(t, map[string]string{"MERCURY_MARKETPLACE_INDEXES": bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestClamAV(t *testing.T) {
	c, err := loadWith(t, nil)
	if err != nil || c.ClamAVAddr != "" || c.ClamAVTimeout.Seconds() != 30 {
		t.Fatalf("off by default: %v %+v", err, c)
	}
	c, err = loadWith(t, map[string]string{"MERCURY_CLAMAV_ADDR": "tcp://clamav:3310", "MERCURY_CLAMAV_TIMEOUT": "45s"})
	if err != nil || c.ClamAVAddr != "clamav:3310" || c.ClamAVTimeout.Seconds() != 45 {
		t.Fatalf("set: %v %+v", err, c)
	}
	for _, v := range []map[string]string{
		{"MERCURY_CLAMAV_ADDR": "clamav"},
		{"MERCURY_CLAMAV_ADDR": "clamav:3310", "MERCURY_CLAMAV_TIMEOUT": "soon"},
		{"MERCURY_CLAMAV_ADDR": "clamav:3310", "MERCURY_CLAMAV_TIMEOUT": "1ms"},
	} {
		if _, err := loadWith(t, v); err == nil {
			t.Errorf("accepted %v", v)
		}
	}
}
