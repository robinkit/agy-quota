package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/agy-quota/agy-quota/internal/guard"
	"github.com/agy-quota/agy-quota/internal/notify"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/agy-quota/agy-quota/internal/agent"
	"github.com/agy-quota/agy-quota/internal/autostart"
	"github.com/agy-quota/agy-quota/internal/config"
	"github.com/agy-quota/agy-quota/internal/scanner"
	"github.com/agy-quota/agy-quota/internal/server"
	"github.com/agy-quota/agy-quota/internal/storage"
	"github.com/agy-quota/agy-quota/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}

	sub := strings.ToLower(strings.TrimSpace(os.Args[1]))
	switch sub {
	case "serve":
		runServe(os.Args[2:])
	case "init":
		runInit(os.Args[2:])
	case "agent":
		runAgent(os.Args[2:])
	case "status":
		runStatus(os.Args[2:])
	case "sync-official":
		runSyncOfficial(os.Args[2:])
	case "autostart":
		runAutostart(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("agy-quota %s (commit=%s, build=%s)\n", version.Version, version.Commit, version.BuildTime)
	case "-h", "--help", "help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "未知子命令: %s\n\n", sub)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Println(`agy-quota - 开源 Antigravity (AGY) 拼车额度透明记账与官方余量按需校准工具

用法:
  agy-quota init          [选项]   快速生成极简 3 参数客户端配置文件（域名、拼车码、邮箱）
  agy-quota agent         [选项]   启动纯后台只读采集器（默认 0 CLI 调用，纯读本地日志，零本地端口占用）
  agy-quota sync-official [选项]   手动单次只读同步官方 agy usage --json 剩余比例并立刻退出（不常驻轮询）
  agy-quota status        [选项]   只读查看当前配置、绑定状态、本机识别邮箱与本地同步统计
  agy-quota autostart <install|uninstall|status> [选项]  管理跨平台开机自启
  agy-quota serve         [选项]   启动团队拼车服务端与云端 Web 看板（默认 127.0.0.1:8096）
  agy-quota version                查看构建版本信息

常用示例:
  agy-quota init --server https://quota.example.com --code AGY-XXXX-XXXX-XXXX --email your-email@gmail.com
  agy-quota agent
  agy-quota sync-official
  agy-quota status
  agy-quota autostart install
  agy-quota serve --addr 127.0.0.1:8096 --db ./data/agy-quota.db`)
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	defaultAddr := envOrDefault("AGY_QUOTA_ADDR", "127.0.0.1:8096")
	defaultDB := envOrDefault("AGY_QUOTA_DB", "./agy-quota.db")

	addr := fs.String("addr", defaultAddr, "HTTP 监听地址（也可用环境变量 AGY_QUOTA_ADDR）")
	dbPath := fs.String("db", defaultDB, "SQLite 数据库路径（也可用环境变量 AGY_QUOTA_DB）")
	_ = fs.Parse(args)

	store, err := storage.OpenServerStore(*dbPath)
	if err != nil {
		log.Fatalf("初始化服务端数据库失败: %v", err)
	}
	defer store.Close()

	envOwnerKey := os.Getenv("AGY_QUOTA_OWNER_KEY")
	boot, err := store.EnsureBootstrap(envOwnerKey)
	if err != nil {
		log.Fatalf("初始化默认数据失败: %v", err)
	}

	if boot.GeneratedOwnerKey != "" || boot.DefaultCarpoolCode != "" {
		fmt.Println("==================================================================")
		fmt.Println("  [首次启动] 已完成拼车服务端初始化（数据库仅存 SHA-256 哈希）")
		if boot.GeneratedOwnerKey != "" {
			fmt.Printf("  站长口令 AGY_QUOTA_OWNER_KEY（仅此一次打印，请妥善保存）:\n\n    %s\n\n", boot.GeneratedOwnerKey)
		}
		if boot.DefaultCarpoolCode != "" {
			cpName := "默认拼车车队"
			if boot.DefaultCarpool != nil {
				cpName = boot.DefaultCarpool.Name
			}
			fmt.Printf("  默认拼车车队「%s」拼车码（不限人数，仅此一次打印，发给同车队友即可上车）:\n\n    %s\n\n", cpName, boot.DefaultCarpoolCode)
		}
		fmt.Println("  提示：首位用拼车码上车的成员自动成为车主；站长可凭站长口令创建新车队或管理所有车队。")
		fmt.Println("==================================================================")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	loc := guard.DefaultLocation()
	eng := guard.New(store, loc, nil)
	notifier := notify.New(store, eng, loc)
	eng.SetDispatcher(notifier)
	notifier.Start(ctx)

	// 后台每 60 秒执行一次全车队风控告警评估
	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				eng.CheckAllCarpools()
			}
		}
	}()

	srvHandler := server.NewWithOptions(store, server.Options{
		TrustProxy: envOrDefault("AGY_QUOTA_TRUST_PROXY", "127.0.0.1,::1"),
		Engine:     eng,
		Notifier:   notifier,
	})
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srvHandler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		log.Println("收到退出信号，正在优雅关闭服务端...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("agy-quota 服务端已启动 (%s)，数据库: %s，访问地址: http://%s", version.Version, *dbPath, *addr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("服务端监听失败: %v", err)
	}
}

func runInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	cfgPath := fs.String("config", "", "指定生成的配置文件路径（留空默认写入程序同目录 agy-quota.json，不可写时退回 ~/.agy-quota/config.json）")
	serverURL := fs.String("server", config.TemplateServerURL, "远端服务端域名或 URL（如 https://quota.example.com 或 quota.example.com）")
	code := fs.String("code", "", "拼车码（必填，如 AGY-XXXX-XXXX-XXXX）")
	email := fs.String("email", "", "你的 Google 邮箱（必填，如 your-email@gmail.com）")
	_ = fs.Parse(args)

	normServer := config.NormalizeServerURL(*serverURL)
	normCode := config.NormalizeCarpoolCode(*code)
	normEmail := scanner.NormalizeEmail(*email)

	if normServer == "" {
		fmt.Fprintln(os.Stderr, "错误：请提供有效的 --server 服务端地址")
		os.Exit(1)
	}
	if normCode == "" {
		fmt.Fprintln(os.Stderr, "错误：请通过 --code 提供拼车码（例如 --code AGY-XXXX-XXXX-XXXX）")
		os.Exit(1)
	}
	if !scanner.IsValidEmail(normEmail) {
		fmt.Fprintln(os.Stderr, "错误：请通过 --email 提供有效的 Google 邮箱（例如 --email alice@gmail.com）")
		os.Exit(1)
	}

	targetPath := strings.TrimSpace(*cfgPath)
	if targetPath == "" {
		res := config.ResolveAgentConfigPath("")
		if res.Exists {
			targetPath = res.Path
		} else {
			exeDir := currentExeDir()
			if exeDir != "" {
				candidate := filepath.Join(exeDir, config.ConfigFileName)
				if err := config.SaveMinimalAgentConfig(candidate, normServer, normCode, normEmail); err == nil {
					printInitSuccess(candidate, normServer, normCode, normEmail)
					return
				}
			}
			targetPath = config.DefaultAgentConfigPath()
		}
	}

	if err := config.SaveMinimalAgentConfig(targetPath, normServer, normCode, normEmail); err != nil {
		log.Fatalf("写入配置文件失败（%s）: %v", targetPath, err)
	}
	printInitSuccess(targetPath, normServer, normCode, normEmail)
}

func printInitSuccess(path, serverURL, code, email string) {
	fmt.Println("已生成极简 3 参数配置文件：")
	fmt.Printf("  配置文件: %s\n", path)
	fmt.Printf("  服务端:   %s\n", serverURL)
	fmt.Printf("  拼车码:   %s\n", config.MaskCarpoolCode(code))
	fmt.Printf("  邮箱:     %s\n\n", email)
	fmt.Println("下一步：")
	fmt.Println("  1. 运行 agy-quota agent 启动后台静默同步（零本地端口占用）")
	fmt.Println("  2. 运行 agy-quota status 随时排查配置、绑定与同步统计")
	fmt.Println("  3. 运行 agy-quota autostart install 配置开机自动静默运行")
}

func runAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	cfgFlag := fs.String("config", "", "配置文件路径（默认按优先级查找：--config > AGY_QUOTA_CONFIG > 程序同目录 agy-quota.json > 当前目录 > ~/.agy-quota/config.json）")
	statePath := fs.String("state", config.DefaultAgentStatePath(), "内部运行态凭据文件路径（默认 ~/.agy-quota/state.json）")
	dbPath := fs.String("db", config.DefaultAgentDBPath(), "本地 SQLite 缓存数据库路径（默认 ~/.agy-quota/local.db）")
	logPath := fs.String("log", config.DefaultAgentLogPath(), "后台日志文件路径（默认 ~/.agy-quota/agent.log，支持单文件轮转）")
	serverURL := fs.String("server", "", "远端服务端地址（可选，覆盖配置文件）")
	code := fs.String("code", "", "拼车码（可选，覆盖配置文件）")
	email := fs.String("email", "", "成员 Google 邮箱（可选，覆盖配置文件）")
	token := fs.String("token", "", "旧版个人设备 Token（可选，兼容模式）")
	paused := fs.Bool("paused", false, "以暂停上报（个人号模式）启动")
	noDefaultRoots := fs.Bool("no-default-roots", false, "不扫描默认 AGY/Orca 目录（仅扫描 --extra-dir 或配置中的 extra_dirs）")
	extraDir := fs.String("extra-dir", "", "追加自定义扫描目录（多个目录可用逗号分隔）")
	boundAccounts := fs.String("bound-accounts", "", "本地指定绑定的 Google 邮箱（逗号分隔，启用本机覆盖过滤）")
	strictMatch := fs.Bool("strict-account-match", true, "账号过滤严格模式（仅与 --bound-accounts 配合或纯本地模式使用）")
	_ = fs.Parse(args)

	res := config.ResolveAgentConfigPath(*cfgFlag)
	cliHasThreeParam := strings.TrimSpace(*serverURL) != "" && strings.TrimSpace(*code) != "" && strings.TrimSpace(*email) != ""
	cliHasLegacy := strings.TrimSpace(*serverURL) != "" && strings.TrimSpace(*token) != ""

	// 首次运行且未发现任何配置文件（且未通过 CLI 传入远端参数）：自动生成极简 3 参数模板并友好退出。
	if !res.Exists && !cliHasThreeParam && !cliHasLegacy {
		var writtenPath string
		var genErr error
		if res.Source == "flag" || res.Source == "env" {
			genErr = config.SaveMinimalAgentConfig(res.Path, config.TemplateServerURL, config.TemplateCarpoolCode, config.TemplateEmail)
			writtenPath = res.Path
		} else {
			writtenPath, genErr = config.WriteTemplateConfig(currentExeDir(), config.DefaultAgentConfigPath())
		}
		if genErr != nil {
			log.Fatalf("首次运行未找到配置文件，且自动生成模板失败: %v", genErr)
		}
		printFirstRunTemplateGuide(writtenPath, true)
		os.Exit(0)
	}

	cfg, err := config.LoadAgentConfig(res.Path)
	if err != nil {
		log.Fatalf("读取配置文件失败（%s）: %v", res.Path, err)
	}

	var extraDirsOverride []string
	if strings.TrimSpace(*extraDir) != "" {
		for _, d := range strings.Split(*extraDir, ",") {
			d = strings.TrimSpace(d)
			if d != "" {
				extraDirsOverride = append(extraDirsOverride, d)
			}
		}
	}
	if strings.TrimSpace(*serverURL) != "" {
		cfg.ServerURL = *serverURL
	}
	if strings.TrimSpace(*code) != "" {
		cfg.CarpoolCode = *code
	}
	if strings.TrimSpace(*email) != "" {
		cfg.Email = *email
	}
	if strings.TrimSpace(*token) != "" {
		cfg.Token = *token
	}
	if *paused {
		cfg.Paused = true
	}
	if len(extraDirsOverride) > 0 {
		cfg.ExtraDirs = append(cfg.ExtraDirs, extraDirsOverride...)
	}
	if strings.TrimSpace(*boundAccounts) != "" {
		cfg.LocalBoundAccounts = scanner.ParseBoundAccounts(*boundAccounts)
		v := *strictMatch
		cfg.LocalStrictAccountMatch = &v
		cfg.UseLocalAccountOverride = true
	}
	cfg.Normalize()

	// 若用户尚未修改首次生成的占位模板，友好提示后退出，避免用占位符反复请求服务端。
	if cfg.IsPlaceholderTemplate() {
		printFirstRunTemplateGuide(res.Path, false)
		os.Exit(0)
	}

	logger, logCloser, logErr := agent.NewAgentLogger(*logPath, true)
	if logErr != nil {
		fmt.Fprintf(os.Stderr, "[提示] 打开日志文件 %s 失败（%v），将仅输出到标准输出\n", *logPath, logErr)
	}
	if logCloser != nil {
		defer logCloser.Close()
	}

	store, err := storage.OpenAgentStore(*dbPath)
	if err != nil {
		logger.Fatalf("打开本地缓存数据库失败: %v", err)
	}
	defer store.Close()

	var roots []scanner.SourceRoot
	if *noDefaultRoots {
		roots = []scanner.SourceRoot{}
	} else {
		roots = scanner.DefaultSourceRoots()
	}

	effectiveCfgPath := ""
	if res.Exists {
		effectiveCfgPath = res.Path
	}
	ag := agent.New(cfg, store, agent.Options{
		ConfigPath:          effectiveCfgPath,
		StatePath:           *statePath,
		DBPath:              *dbPath,
		DefaultRoots:        roots,
		Logger:              logger,
		OverrideServerURL:   *serverURL,
		OverrideCarpoolCode: *code,
		OverrideEmail:       *email,
		OverrideToken:       *token,
		OverridePaused:      *paused,
		OverrideExtraDirs:   extraDirsOverride,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	modeDesc := "纯本地离线模式（未配置服务端）"
	switch {
	case cfg.IsThreeParamMode():
		if cfg.Paused {
			modeDesc = fmt.Sprintf("3参数模式 -> %s（邮箱：%s，拼车码：%s，当前暂停上报）", cfg.ServerURL, cfg.Email, config.MaskCarpoolCode(cfg.CarpoolCode))
		} else {
			modeDesc = fmt.Sprintf("3参数模式 -> %s（邮箱：%s，拼车码：%s）", cfg.ServerURL, cfg.Email, config.MaskCarpoolCode(cfg.CarpoolCode))
		}
	case cfg.IsLegacyTokenMode():
		modeDesc = fmt.Sprintf("旧版 Token 兼容模式 -> %s", cfg.ServerURL)
	}

	logger.Printf("agy-quota 采集器已启动 (%s)，纯后台静默模式（零本地端口占用）", version.Version)
	if effectiveCfgPath != "" {
		logger.Printf("配置文件: %s（来源：%s）", effectiveCfgPath, formatConfigSource(res.Source))
	}
	logger.Printf("运行模式: %s", modeDesc)
	logger.Printf("日志文件: %s（看板请直接访问云端网页，终端排障请运行 agy-quota status）", *logPath)

	ag.StartBackground(ctx)
	<-ctx.Done()
	logger.Println("收到退出信号，采集器已安全退出。")
}

func printFirstRunTemplateGuide(path string, newlyCreated bool) {
	fmt.Println("==================================================================")
	if newlyCreated {
		fmt.Println("  [首次运行] 已自动生成极简 3 参数配置文件模板：")
	} else {
		fmt.Println("  [待填写配置] 检测到配置文件仍为初始占位模板：")
	}
	fmt.Printf("\n    %s\n\n", path)
	fmt.Println("  请编辑上述文件，填入你的服务端域名、拼车码和 Google 邮箱：")
	fmt.Println(`
  {
    "server_url": "https://quota.example.com",
    "carpool_code": "AGY-XXXX-XXXX-XXXX",
    "email": "your-email@gmail.com"
  }`)
	fmt.Println("\n  或直接运行命令行一键初始化：")
	fmt.Println("    agy-quota init --server https://quota.example.com --code AGY-XXXX-XXXX-XXXX --email your-email@gmail.com")
	fmt.Println("\n  填写完成后重新运行 agy-quota agent 即可后台静默同步（不占用任何本地端口）。")
	fmt.Println("  额度看板请直接访问云端网页，随时可用 agy-quota status 查看本机状态。")
	fmt.Println("==================================================================")
}

func runStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	cfgFlag := fs.String("config", "", "指定配置文件路径（留空按默认优先级查找）")
	statePath := fs.String("state", config.DefaultAgentStatePath(), "内部运行态凭据文件路径")
	dbPath := fs.String("db", config.DefaultAgentDBPath(), "本地 SQLite 缓存数据库路径")
	noDefaultRoots := fs.Bool("no-default-roots", false, "不扫描默认 AGY/Orca 目录")
	extraDir := fs.String("extra-dir", "", "追加自定义扫描目录（逗号分隔）")
	_ = fs.Parse(args)

	res := config.ResolveAgentConfigPath(*cfgFlag)
	var cfg *config.AgentConfig
	if res.Exists {
		var err error
		cfg, err = config.LoadAgentConfig(res.Path)
		if err != nil {
			log.Fatalf("解析配置文件失败（%s）: %v", res.Path, err)
		}
	} else {
		cfg = config.DefaultAgentConfig()
	}
	if strings.TrimSpace(*extraDir) != "" {
		for _, d := range strings.Split(*extraDir, ",") {
			d = strings.TrimSpace(d)
			if d != "" {
				cfg.ExtraDirs = append(cfg.ExtraDirs, d)
			}
		}
		cfg.Normalize()
	}

	st, err := config.LoadAgentState(*statePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[警告] 读取内部状态文件失败（%s）: %v\n", *statePath, err)
		st = &config.AgentState{}
	}

	// 只读排查：仅当本地数据库文件已存在时才打开，避免 status 命令产生空数据库副作用。
	var store *storage.AgentStore
	if info, statErr := os.Stat(*dbPath); statErr == nil && !info.IsDir() {
		opened, openErr := storage.OpenAgentStore(*dbPath)
		if openErr != nil {
			fmt.Fprintf(os.Stderr, "[警告] 打开本地缓存数据库失败（%s）: %v\n", *dbPath, openErr)
		} else {
			store = opened
			defer store.Close()
		}
	}

	var roots []scanner.SourceRoot
	if *noDefaultRoots {
		roots = []scanner.SourceRoot{}
	} else {
		roots = scanner.DefaultSourceRoots()
	}

	rep := agent.InspectStatus(res, cfg, st, store, agent.Options{
		ConfigPath:   res.Path,
		StatePath:    *statePath,
		DBPath:       *dbPath,
		DefaultRoots: roots,
	})

	fmt.Printf("agy-quota 客户端诊断 (%s)\n", version.Version)
	fmt.Println("------------------------------------------------------------------")
	if rep.ConfigExists {
		fmt.Printf("配置文件:   %s（来源：%s）\n", rep.ConfigPath, formatConfigSource(rep.ConfigSource))
	} else {
		fmt.Printf("配置文件:   未找到（首次运行 agy-quota agent 将自动生成至 %s）\n", rep.ConfigPath)
	}
	fmt.Printf("运行模式:   %s\n", formatAgentMode(rep.Mode))
	if rep.ServerURL != "" {
		fmt.Printf("服务端地址: %s\n", rep.ServerURL)
	} else {
		fmt.Println("服务端地址: （未配置）")
	}
	if rep.CarpoolCodeMasked != "" {
		fmt.Printf("拼车码:     %s（脱敏展示）\n", rep.CarpoolCodeMasked)
	}
	if rep.ConfigEmail != "" {
		fmt.Printf("配置邮箱:   %s\n", rep.ConfigEmail)
	} else {
		fmt.Println("配置邮箱:   （未配置）")
	}
	if rep.Paused {
		fmt.Println("上报开关:   已暂停（个人号模式）")
	}

	fmt.Println("------------------------------------------------------------------")
	fmt.Printf("绑定状态:   %s\n", formatBindingStatus(rep.BindingStatus))
	if rep.CarpoolName != "" {
		fmt.Printf("所属车队:   %s\n", rep.CarpoolName)
	}
	if rep.MemberName != "" {
		fmt.Printf("成员备注:   %s\n", rep.MemberName)
	}
	if rep.TokenMasked != "" {
		fmt.Printf("设备凭据:   %s（独立存放于 %s）\n", rep.TokenMasked, rep.StatePath)
	}
	if rep.BoundAt != "" {
		fmt.Printf("绑定时间:   %s\n", rep.BoundAt)
	}

	fmt.Println("------------------------------------------------------------------")
	if rep.DetectedEmail != "" {
		fmt.Printf("本机 AGY 邮箱: %s（来源：%s）\n", rep.DetectedEmail, rep.DetectedSource)
	} else {
		fmt.Println("本机 AGY 邮箱: 未检测到（请确认 Antigravity / Orca 已登录）")
	}
	fmt.Printf("邮箱匹配:      %s（严格过滤：%v）\n", formatMatchStatus(rep.AccountMatchStatus), rep.EffectiveStrict)
	if rep.AgyCLIPath != "" {
		fmt.Printf("agy CLI 路径:  %s\n", rep.AgyCLIPath)
	} else {
		fmt.Println("agy CLI 路径:  未发现（不影响常规本地日志上报；需要对齐官方剩余%时可在网页手动填入）")
	}
	if rep.SyncOfficialQuotaEnabled {
		if rep.LastOfficialQuotaStatus != "" {
			fmt.Printf("官方配额同步:  已显式开启（≥30m 低频，有新用量时触发）· %s（时间：%s）\n", rep.LastOfficialQuotaDetail, rep.LastOfficialQuotaAt)
		} else {
			fmt.Println("官方配额同步:  已显式开启（≥30m 低频，仅在首次或有新用量时触发，尚无记录）")
		}
	} else {
		if rep.LastOfficialQuotaStatus != "" {
			fmt.Printf("官方配额同步:  默认关闭（0 自动 CLI 调用；按需可网页手填或执行 agy-quota sync-official）· 上次：%s（%s）\n", rep.LastOfficialQuotaDetail, rep.LastOfficialQuotaAt)
		} else {
			fmt.Println("官方配额同步:  默认关闭（0 自动 CLI 调用；按需可网页手填或执行 agy-quota sync-official）")
		}
	}

	fmt.Println("------------------------------------------------------------------")
	fmt.Printf("本地缓存库: %s\n", rep.DBPath)
	fmt.Printf("用量记录:   总计 %d 笔 | 已计入 %d | 已同步 %d | 待同步 %d | 账号过滤跳过 %d | 暂停跳过 %d\n",
		rep.SyncStats.TotalUsage,
		rep.SyncStats.IncludedUsage,
		rep.SyncStats.SyncedUsage,
		rep.SyncStats.PendingUsage,
		rep.SyncStats.AccountFilteredUsage,
		rep.SyncStats.SkippedUsage,
	)

	autoSt := autostart.Query()
	autoText := "未安装"
	if autoSt.Installed {
		autoText = "已安装（" + autoSt.Method + "）"
	}
	fmt.Printf("开机自启:   %s\n", autoText)
}

func runSyncOfficial(args []string) {
	fs := flag.NewFlagSet("sync-official", flag.ExitOnError)
	cfgFlag := fs.String("config", "", "指定配置文件路径（留空按默认优先级自动发现）")
	statePath := fs.String("state", config.DefaultAgentStatePath(), "内部运行态凭据文件路径")
	dbPath := fs.String("db", config.DefaultAgentDBPath(), "本地 SQLite 缓存数据库路径")
	logPath := fs.String("log", config.DefaultAgentLogPath(), "日志文件路径")
	noDefaultRoots := fs.Bool("no-default-roots", false, "不扫描默认 AGY/Orca 目录")
	extraDir := fs.String("extra-dir", "", "追加自定义扫描目录（逗号分隔）")
	_ = fs.Parse(args)

	res := config.ResolveAgentConfigPath(*cfgFlag)
	if !res.Exists {
		log.Fatalf("未找到配置文件（%s），请先运行 agy-quota init 或创建 agy-quota.json", res.Path)
	}
	cfg, err := config.LoadAgentConfig(res.Path)
	if err != nil {
		log.Fatalf("解析配置文件失败（%s）: %v", res.Path, err)
	}
	if cfg.IsPlaceholderTemplate() {
		log.Fatalf("配置文件仍为默认占位模板，请先填入真实 server_url / carpool_code / email")
	}

	var extraDirs []string
	if strings.TrimSpace(*extraDir) != "" {
		for _, d := range strings.Split(*extraDir, ",") {
			d = strings.TrimSpace(d)
			if d != "" {
				extraDirs = append(extraDirs, d)
			}
		}
	}

	store, err := storage.OpenAgentStore(*dbPath)
	if err != nil {
		log.Fatalf("初始化本地缓存数据库失败: %v", err)
	}
	defer store.Close()

	var roots []scanner.SourceRoot
	if *noDefaultRoots {
		roots = []scanner.SourceRoot{}
	}

	logger, logCloser, _ := agent.NewAgentLogger(*logPath, false)
	if logCloser != nil {
		defer logCloser.Close()
	}

	ag := agent.New(cfg, store, agent.Options{
		ConfigPath:        res.Path,
		StatePath:         *statePath,
		DBPath:            *dbPath,
		DefaultRoots:      roots,
		Logger:            logger,
		OverrideExtraDirs: extraDirs,
	})

	fmt.Printf("正在执行单次只读官方配额同步（agy usage --json，最长等待 %ds）...\n", int(scanner.DefaultOfficialQuotaTimeout.Seconds()))
	ctx, cancel := context.WithTimeout(context.Background(), scanner.DefaultOfficialQuotaTimeout+15*time.Second)
	defer cancel()

	syncRes, err := ag.SyncOfficialOnce(ctx)
	if err != nil {
		fmt.Fprintf(os.Stderr, "同步失败: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("同步成功（agy 路径: %s）！已上报 %d 个配额桶（服务端更新 %d 个）：\n", syncRes.AgyCLIPath, len(syncRes.Records), syncRes.ServerUpdated)
	for _, r := range syncRes.Records {
		resetInfo := "未设定（满额待启）"
		if r.ResetTime != "" {
			resetInfo = r.ResetTime
		}
		fmt.Printf("  - %-14s 剩余 %6.2f%%  重置时间: %s\n", r.BucketID, r.RemainingFraction*100.0, resetInfo)
	}
}

func runAutostart(args []string) {
	if len(args) == 0 {
		fmt.Println("用法: agy-quota autostart <install|uninstall|status> [--config <path>] [--db <path>]")
		os.Exit(1)
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("autostart", flag.ExitOnError)
	cfgPath := fs.String("config", "", "指定配置文件路径（留空按默认优先级自动发现）")
	dbPath := fs.String("db", "", "指定本地数据库路径（留空使用默认）")
	_ = fs.Parse(args[1:])

	exe, err := os.Executable()
	if err != nil {
		log.Fatalf("获取当前可执行文件路径失败: %v", err)
	}
	exe, _ = filepath.Abs(exe)

	opts := autostart.Options{
		ExecutablePath: exe,
		ConfigPath:     *cfgPath,
		DBPath:         *dbPath,
	}

	switch action {
	case "install":
		if err := autostart.Install(opts); err != nil {
			log.Fatalf("安装开机自启失败: %v", err)
		}
		st := autostart.Query()
		fmt.Printf("已成功安装开机自启（方式: %s，可执行文件: %s）\n", st.Method, exe)
		if st.Detail != "" {
			fmt.Printf("详情: %s\n", st.Detail)
		}
	case "uninstall":
		if err := autostart.Uninstall(); err != nil {
			log.Fatalf("卸载开机自启失败: %v", err)
		}
		fmt.Println("已卸载开机自启。")
	case "status":
		st := autostart.Query()
		stateText := "未安装"
		if st.Installed {
			stateText = "已安装"
		}
		fmt.Printf("平台: %s\n方式: %s\n状态: %s\n详情: %s\n", st.Platform, st.Method, stateText, st.Detail)
	default:
		fmt.Fprintf(os.Stderr, "未知 autostart 动作: %s（仅支持 install / uninstall / status）\n", action)
		os.Exit(1)
	}
}

func currentExeDir() string {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return ""
	}
	if abs, err := filepath.Abs(exe); err == nil {
		return filepath.Dir(abs)
	}
	return filepath.Dir(exe)
}

func formatConfigSource(src string) string {
	switch src {
	case "flag":
		return "命令行 --config"
	case "env":
		return "环境变量 AGY_QUOTA_CONFIG"
	case "exe_dir":
		return "程序同目录 agy-quota.json"
	case "cwd":
		return "当前目录 agy-quota.json"
	case "user_home":
		return "用户目录 ~/.agy-quota/config.json"
	default:
		return "未找到"
	}
}

func formatAgentMode(mode string) string {
	switch mode {
	case "three_param":
		return "极简 3 参数模式（推荐）"
	case "legacy_token":
		return "旧版 Token 兼容模式（建议简化为 3 参数配置）"
	case "template_unfilled":
		return "待填写（当前仍为初始模板占位值）"
	default:
		return "纯本地模式（未配置服务端）"
	}
}

func formatBindingStatus(st string) string {
	switch st {
	case "bound":
		return "已绑定且与当前配置一致"
	case "needs_rebind":
		return "配置已变更，下次运行 agy-quota agent 时将自动重新绑定"
	case "legacy_token":
		return "旧版 Token 直接认证"
	default:
		return "未绑定（启动 agy-quota agent 后自动换取设备凭据）"
	}
}

func formatMatchStatus(st string) string {
	switch st {
	case "matched":
		return "匹配（当前 AGY 账号将被计入并同步）"
	case "mismatched":
		return "不匹配（当前 AGY 账号记录将被自动过滤跳过，绝不上传）"
	case "unknown":
		return "未识别本机账号（严格模式下将跳过未知账号记录）"
	default:
		return "未启用账号过滤"
	}
}

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
