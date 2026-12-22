package scanner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAccountTimelineMultiAccountSwitchInSameSession(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	baseDir := t.TempDir()

	// 构建模拟 Orca 会话根目录：同一个会话上午登录账号 A，下午切换为账号 B。
	orcaRoot := filepath.Join(baseDir, "agy-sessions")
	sess1 := filepath.Join(orcaRoot, "sess-alpha")
	sess1LogDir := filepath.Join(sess1, "log")
	sess1ConvDir := filepath.Join(sess1, "brain", "conv-1", ".system_generated", "logs")
	if err := os.MkdirAll(sess1LogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sess1ConvDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 上午 09:00 登录 alice@gmail.com，下午 14:30 切换为 ultra@koraalab.com
	logMorning := strings.Join([]string{
		"I1222 09:00:01.123456      12 server_oauth.go:385] applyAuthResult: email=Alice@Gmail.com, authMethod=consumer, quotaProject=",
		"I1222 09:00:01.124000      12 server_oauth.go:403] OAuth: authenticated successfully as Alice@Gmail.com",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(sess1LogDir, "acp-server-20261222_090000-1001.log"), []byte(logMorning), 0o644); err != nil {
		t.Fatal(err)
	}

	logAfternoon := strings.Join([]string{
		"I1222 14:30:05.500000      34 server_oauth.go:385] applyAuthResult: email=ultra@koraalab.com, authMethod=consumer, quotaProject=",
		"I1222 14:30:05.501000      34 server_oauth.go:403] OAuth: authenticated successfully as ultra@koraalab.com",
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(sess1LogDir, "acp-server-20261222_143000-2002.log"), []byte(logAfternoon), 0o644); err != nil {
		t.Fatal(err)
	}

	// 第二个独立 Orca 会话目录，上午 10:00 登录 bob@gmail.com，不能串味影响 sess-alpha！
	sess2 := filepath.Join(orcaRoot, "sess-beta")
	sess2LogDir := filepath.Join(sess2, "log")
	sess2ConvDir := filepath.Join(sess2, "brain", "conv-2", ".system_generated", "logs")
	if err := os.MkdirAll(sess2LogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sess2ConvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logSess2 := "I1222 10:00:00.000000      55 server_oauth.go:403] OAuth: authenticated successfully as bob@gmail.com\n"
	if err := os.WriteFile(filepath.Join(sess2LogDir, "acp-server-20261222_100000-3003.log"), []byte(logSess2), 0o644); err != nil {
		t.Fatal(err)
	}

	// CLI 根目录 cli.log（11:00 登录 cliuser@gmail.com）
	cliBrain := filepath.Join(baseDir, "antigravity-cli", "brain")
	if err := os.MkdirAll(cliBrain, 0o755); err != nil {
		t.Fatal(err)
	}
	cliLogPath := filepath.Join(baseDir, "antigravity-cli", "cli.log")
	cliContent := "I1222 11:00:00.000000       1 browser.go:167] consumerOAuth: authenticated successfully as cliuser@gmail.com\n"
	if err := os.WriteFile(cliLogPath, []byte(cliContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cliModTime := time.Date(2026, 12, 22, 11, 5, 0, 0, loc)
	_ = os.Chtimes(cliLogPath, cliModTime, cliModTime)

	resolver := NewAccountResolver(AccountResolverOptions{
		Location:       loc,
		AppStoragePath: filepath.Join(baseDir, "nonexistent-app_storage.json"),
	})
	roots := []SourceRoot{
		{Kind: "orca_sessions", Label: "Orca", Path: orcaRoot},
		{Kind: "agy_cli", Label: "CLI", Path: cliBrain},
	}
	resolver.Refresh(roots, nil)

	transcript1 := filepath.Join(sess1ConvDir, "transcript.jsonl")
	transcript2 := filepath.Join(sess2ConvDir, "transcript.jsonl")

	// 上午 10:30（尽管 sess-beta 在 10:00 登录了 bob，但 sess-alpha 独立时间线仍应归属 alice@gmail.com！）
	tMorning := time.Date(2026, 12, 22, 10, 30, 0, 0, loc)
	if got := resolver.ResolveAccount("orca_sessions", transcript1, tMorning); got != "alice@gmail.com" {
		t.Fatalf("sess-alpha 10:30 want alice@gmail.com, got %q", got)
	}

	// 下午 15:00 -> 精确切换为 ultra@koraalab.com
	tAfternoon := time.Date(2026, 12, 22, 15, 0, 0, 0, loc)
	if got := resolver.ResolveAccount("orca_sessions", transcript1, tAfternoon); got != "ultra@koraalab.com" {
		t.Fatalf("sess-alpha 15:00 want ultra@koraalab.com, got %q", got)
	}

	// sess-beta 10:30 -> 独立归属 bob@gmail.com
	if got := resolver.ResolveAccount("orca_sessions", transcript2, tMorning); got != "bob@gmail.com" {
		t.Fatalf("sess-beta 10:30 want bob@gmail.com, got %q", got)
	}

	// 远早于所有日志的孤儿记录（08:00）-> 无法识别，应返回空字符串（严格模式可过滤）
	tOrphan := time.Date(2026, 12, 22, 8, 0, 0, 0, loc)
	if got := resolver.ResolveAccount("orca_sessions", transcript1, tOrphan); got != "" {
		t.Fatalf("orphan 08:00 want empty email, got %q", got)
	}

	// 当前最新账号应识别为 14:30 登录的 ultra@koraalab.com
	cur := resolver.CurrentAccount()
	if cur.Email != "ultra@koraalab.com" {
		t.Fatalf("CurrentAccount want ultra@koraalab.com, got %+v", cur)
	}
}

func TestDesktopAppStorageReadAndFallback(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	baseDir := t.TempDir()

	appStorage := filepath.Join(baseDir, "app_storage.json")
	if err := os.WriteFile(appStorage, []byte(`{"agy.onboarding.lastLoginUsername":"DesktopUser@Example.COM"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 12, 22, 12, 0, 0, 0, loc)
	_ = os.Chtimes(appStorage, t1, t1)

	// 同时放一条 CLI 日志（10:00 登录 cli@example.com）
	cliBrain := filepath.Join(baseDir, "antigravity-cli", "brain")
	cliLogDir := filepath.Join(baseDir, "antigravity-cli", "log")
	if err := os.MkdirAll(cliBrain, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cliLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cliLog := filepath.Join(cliLogDir, "acp-server-20261222_100000-111.log")
	if err := os.WriteFile(cliLog, []byte("I1222 10:00:00.000000 1 server_oauth.go:403] OAuth: authenticated successfully as cli@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	resolver := NewAccountResolver(AccountResolverOptions{
		Location:       loc,
		AppStoragePath: appStorage,
	})
	roots := []SourceRoot{
		{Kind: "agy_cli", Label: "CLI", Path: cliBrain},
	}
	resolver.Refresh(roots, nil)

	desktopTranscript := filepath.Join(baseDir, "antigravity", "brain", "conv-d", ".system_generated", "logs", "transcript.jsonl")

	// 1. 09:00（早于 CLI 日志）-> 回退到 app_storage.json 的 desktopuser@example.com
	if got := resolver.ResolveAccount("agy_desktop", desktopTranscript, time.Date(2026, 12, 22, 9, 0, 0, 0, loc)); got != "desktopuser@example.com" {
		t.Fatalf("desktop fallback 09:00 want desktopuser@example.com, got %q", got)
	}

	// 2. 10:30（同时间段有 CLI 登录日志且早于桌面切号时间 12:00）-> 优先匹配时间线 cli@example.com
	if got := resolver.ResolveAccount("agy_desktop", desktopTranscript, time.Date(2026, 12, 22, 10, 30, 0, 0, loc)); got != "cli@example.com" {
		t.Fatalf("desktop timeline match 10:30 want cli@example.com, got %q", got)
	}

	// 3. 12:30（桌面端 app_storage.json 在 12:00 切号为 desktopuser@example.com）-> 感知桌面端最新登录
	if got := resolver.ResolveAccount("agy_desktop", desktopTranscript, time.Date(2026, 12, 22, 12, 30, 0, 0, loc)); got != "desktopuser@example.com" {
		t.Fatalf("desktop switched 12:30 want desktopuser@example.com, got %q", got)
	}

	// 4. 运行期模拟桌面端切换新账号，Refresh 应实时感知
	if err := os.WriteFile(appStorage, []byte(`{"agy.onboarding.lastLoginUsername":"switched@koraalab.com"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t2 := time.Date(2026, 12, 22, 16, 0, 0, 0, loc)
	_ = os.Chtimes(appStorage, t2, t2)
	resolver.Refresh(roots, nil)

	if cur := resolver.CurrentAccount(); cur.Email != "switched@koraalab.com" || cur.Source != "desktop_app_storage" {
		t.Fatalf("runtime desktop switch not detected: %+v", cur)
	}
}

func TestMatchesBoundAccountsAndMasking(t *testing.T) {
	bound := ParseBoundAccounts(" Ultra@Gmail.com , admin@koraalab.com, ultra@gmail.com ")
	if len(bound) != 2 || bound[0] != "ultra@gmail.com" || bound[1] != "admin@koraalab.com" {
		t.Fatalf("unexpected parsed bound accounts: %+v", bound)
	}

	// 无绑定时全部放行（含空邮箱）
	if !MatchesBoundAccounts("", nil, true) || !MatchesBoundAccounts("anyone@gmail.com", nil, true) {
		t.Fatalf("empty bound list must allow all accounts")
	}

	// 严格模式：匹配邮箱放行，其他邮箱拒绝，空邮箱（未识别孤儿）拒绝
	if !MatchesBoundAccounts("ADMIN@KORAALAB.COM", bound, true) {
		t.Fatalf("case-insensitive bound email should match")
	}
	if MatchesBoundAccounts("personal@gmail.com", bound, true) {
		t.Fatalf("non-bound email must be rejected")
	}
	if MatchesBoundAccounts("", bound, true) {
		t.Fatalf("strict mode must reject empty/unidentified email")
	}

	// 宽松模式：其他邮箱仍拒绝，空邮箱放行
	if MatchesBoundAccounts("personal@gmail.com", bound, false) {
		t.Fatalf("loose mode must still reject explicit non-bound email")
	}
	if !MatchesBoundAccounts("", bound, false) {
		t.Fatalf("loose mode should allow unidentified empty email")
	}

	// 脱敏检查
	if got := MaskEmail("admin@koraalab.com"); got != "ad***@koraalab.com" {
		t.Fatalf("unexpected mask: %q", got)
	}
}
