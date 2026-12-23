package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalizeServerURLAndFields(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"quota.example.com", "https://quota.example.com"},
		{"  quota.example.com/  ", "https://quota.example.com"},
		{"https://quota.example.com///", "https://quota.example.com"},
		{"HTTPS://Quota.Example.Com/", "https://Quota.Example.Com"},
		{"localhost:8096", "http://localhost:8096"},
		{"localhost:8096/", "http://localhost:8096"},
		{"127.0.0.1:8096/", "http://127.0.0.1:8096"},
		{"[::1]:8096/", "http://[::1]:8096"},
		{"http://127.0.0.1:8096/", "http://127.0.0.1:8096"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeServerURL(tc.in); got != tc.want {
			t.Fatalf("NormalizeServerURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	cfg := &AgentConfig{
		ServerURL:   " quota.example.com/ ",
		CarpoolCode: " agy abcd efgh 2345 ",
		Email:       "  Alice@Gmail.COM ",
	}
	cfg.Normalize()
	if cfg.ServerURL != "https://quota.example.com" {
		t.Fatalf("normalized ServerURL got %q", cfg.ServerURL)
	}
	if cfg.CarpoolCode != "AGY-ABCD-EFGH-2345" {
		t.Fatalf("normalized CarpoolCode got %q", cfg.CarpoolCode)
	}
	if cfg.Email != "alice@gmail.com" {
		t.Fatalf("normalized Email got %q", cfg.Email)
	}
	if !cfg.IsThreeParamMode() {
		t.Fatalf("expected IsThreeParamMode=true")
	}
	if got := MaskCarpoolCode(cfg.CarpoolCode); got != "AGY-****-2345" {
		t.Fatalf("MaskCarpoolCode got %q, want AGY-****-2345", got)
	}
}

func TestResolveAgentConfigPathPriority(t *testing.T) {
	tmp := t.TempDir()
	flagPath := filepath.Join(tmp, "flag.json")
	envPath := filepath.Join(tmp, "env.json")
	exeDir := filepath.Join(tmp, "exe")
	workDir := filepath.Join(tmp, "cwd")
	homeDir := filepath.Join(tmp, "home")
	defaultPath := filepath.Join(homeDir, "config.json")

	for _, d := range []string{exeDir, workDir, homeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 全部不存在时返回 Exists=false，默认推荐写入 exeDir/agy-quota.json
	resNone := ResolveAgentConfigPathWithOptions(ResolveConfigOptions{
		ExeDir:      exeDir,
		WorkDir:     workDir,
		DefaultPath: defaultPath,
	})
	if resNone.Exists || resNone.Source != "none" || resNone.Path != filepath.Join(exeDir, ConfigFileName) {
		t.Fatalf("expected none fallback to exeDir, got %+v", resNone)
	}

	// 2. 仅 ~/.agy-quota/config.json 存在
	if err := os.WriteFile(defaultPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resHome := ResolveAgentConfigPathWithOptions(ResolveConfigOptions{
		ExeDir:      exeDir,
		WorkDir:     workDir,
		DefaultPath: defaultPath,
	})
	if !resHome.Exists || resHome.Source != "user_home" || resHome.Path != defaultPath {
		t.Fatalf("expected user_home, got %+v", resHome)
	}

	// 3. 当前目录 agy-quota.json 优先于 ~/.agy-quota/config.json
	cwdFile := filepath.Join(workDir, ConfigFileName)
	if err := os.WriteFile(cwdFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resCwd := ResolveAgentConfigPathWithOptions(ResolveConfigOptions{
		ExeDir:      exeDir,
		WorkDir:     workDir,
		DefaultPath: defaultPath,
	})
	if !resCwd.Exists || resCwd.Source != "cwd" || resCwd.Path != cwdFile {
		t.Fatalf("expected cwd > user_home, got %+v", resCwd)
	}

	// 4. 程序同目录 agy-quota.json 优先于当前目录
	exeFile := filepath.Join(exeDir, ConfigFileName)
	if err := os.WriteFile(exeFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resExe := ResolveAgentConfigPathWithOptions(ResolveConfigOptions{
		ExeDir:      exeDir,
		WorkDir:     workDir,
		DefaultPath: defaultPath,
	})
	if !resExe.Exists || resExe.Source != "exe_dir" || resExe.Path != exeFile {
		t.Fatalf("expected exe_dir > cwd, got %+v", resExe)
	}

	// 5. 环境变量 AGY_QUOTA_CONFIG 优先于程序同目录
	if err := os.WriteFile(envPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resEnv := ResolveAgentConfigPathWithOptions(ResolveConfigOptions{
		EnvPath:     envPath,
		ExeDir:      exeDir,
		WorkDir:     workDir,
		DefaultPath: defaultPath,
	})
	if !resEnv.Exists || resEnv.Source != "env" || resEnv.Path != envPath {
		t.Fatalf("expected env > exe_dir, got %+v", resEnv)
	}

	// 6. 命令行 --config 优先级最高
	if err := os.WriteFile(flagPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	resFlag := ResolveAgentConfigPathWithOptions(ResolveConfigOptions{
		ExplicitPath: flagPath,
		EnvPath:      envPath,
		ExeDir:       exeDir,
		WorkDir:      workDir,
		DefaultPath:  defaultPath,
	})
	if !resFlag.Exists || resFlag.Source != "flag" || resFlag.Path != flagPath {
		t.Fatalf("expected flag > env, got %+v", resFlag)
	}
}

func TestWriteTemplateConfigAndFallback(t *testing.T) {
	tmp := t.TempDir()
	exeDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	defaultPath := filepath.Join(tmp, "home", "config.json")

	// 1. 程序目录可写时优先生成到 exeDir/agy-quota.json，且仅包含干净 3 字段
	written, err := WriteTemplateConfig(exeDir, defaultPath)
	if err != nil {
		t.Fatalf("WriteTemplateConfig failed: %v", err)
	}
	wantPath := filepath.Join(exeDir, ConfigFileName)
	if written != wantPath {
		t.Fatalf("written path got %q, want %q", written, wantPath)
	}
	raw, err := os.ReadFile(written)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("template JSON invalid: %v", err)
	}
	if len(obj) != 3 {
		t.Fatalf("template must contain exactly 3 fields, got %d: %s", len(obj), string(raw))
	}
	for _, key := range []string{"server_url", "carpool_code", "email"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("template missing key %q: %s", key, string(raw))
		}
	}
	loaded, err := LoadAgentConfig(written)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.IsPlaceholderTemplate() {
		t.Fatalf("expected newly generated template to report IsPlaceholderTemplate=true")
	}

	// 2. 程序目录不可写（模拟指向一个普通文件而非目录）时自动退回到 defaultPath
	notADir := filepath.Join(tmp, "readonly-file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fallbackWritten, err := WriteTemplateConfig(notADir, defaultPath)
	if err != nil {
		t.Fatalf("fallback WriteTemplateConfig failed: %v", err)
	}
	if fallbackWritten != defaultPath {
		t.Fatalf("expected fallback to %q, got %q", defaultPath, fallbackWritten)
	}
	if _, err := os.Stat(defaultPath); err != nil {
		t.Fatalf("expected fallback file to exist: %v", err)
	}
}

func TestAgentStateMatchesBindingAndNoPlaintextCode(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	code := "AGY-2345-6789-ABCD"
	st := &AgentState{
		ServerURL:       "quota.example.com/",
		CarpoolCodeHash: HashCarpoolCode(code),
		Email:           "Alice@Gmail.com",
		DeviceToken:     "agy_dev_abcdef1234567890",
	}
	if err := SaveAgentState(statePath, st); err != nil {
		t.Fatalf("SaveAgentState failed: %v", err)
	}
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), code) {
		t.Fatalf("state.json must never store plaintext carpool code!")
	}

	reloaded, err := LoadAgentState(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.MatchesBinding("https://quota.example.com", "agy 2345 6789 abcd", "alice@gmail.com") {
		t.Fatalf("expected MatchesBinding=true for normalized equivalent values")
	}
	if reloaded.MatchesBinding("https://quota.example.com", code, "bob@gmail.com") {
		t.Fatalf("expected MatchesBinding=false when email changes")
	}
	if reloaded.MatchesBinding("https://other.example.com", code, "alice@gmail.com") {
		t.Fatalf("expected MatchesBinding=false when server_url changes")
	}
	if reloaded.MatchesBinding("https://quota.example.com", "AGY-ZZZZ-YYYY-XXXX", "alice@gmail.com") {
		t.Fatalf("expected MatchesBinding=false when carpool_code changes")
	}
}
