package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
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
	case "agent":
		runAgent(os.Args[2:])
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
	fmt.Println(`agy-quota - 开源 Antigravity (AGY) 拼车额度透明记账与限流校准工具

用法:
  agy-quota serve     [选项]   启动团队拼车服务端与 Web 看板（默认 127.0.0.1:8096）
  agy-quota agent     [选项]   启动本机只读采集器与本地看板（默认 127.0.0.1:17890）
  agy-quota autostart <install|uninstall|status> [选项]  管理跨平台开机自启
  agy-quota version            查看构建版本信息

常用示例:
  agy-quota serve --addr 127.0.0.1:8096 --db ./data/agy-quota.db
  agy-quota agent --listen 127.0.0.1:17890
  agy-quota autostart install`)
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

	srvHandler := server.New(store)
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srvHandler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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

func runAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultAgentConfigPath(), "本地配置文件路径")
	dbPath := fs.String("db", config.DefaultAgentDBPath(), "本地 SQLite 缓存数据库路径")
	listen := fs.String("listen", "", "本地 Web 页面监听地址（默认 127.0.0.1:17890）")
	serverURL := fs.String("server", "", "远端服务端 URL（可选，覆盖配置文件）")
	token := fs.String("token", "", "个人专属 Token（可选，覆盖配置文件）")
	paused := fs.Bool("paused", false, "以暂停上报（个人号模式）启动")
	noDefaultRoots := fs.Bool("no-default-roots", false, "不扫描默认 AGY/Orca 目录（仅扫描 --extra-dir 或配置中的 extra_dirs）")
	extraDir := fs.String("extra-dir", "", "追加自定义扫描目录（多个目录可用逗号分隔）")
	boundAccounts := fs.String("bound-accounts", "", "本地指定绑定的 Google 邮箱（逗号分隔，启用本机覆盖过滤）")
	strictMatch := fs.Bool("strict-account-match", true, "账号过滤严格模式（仅与 --bound-accounts 配合或纯本地模式使用）")
	_ = fs.Parse(args)

	cfg, err := config.LoadAgentConfig(*cfgPath)
	if err != nil {
		log.Fatalf("读取本地配置失败: %v", err)
	}
	if strings.TrimSpace(*listen) != "" {
		cfg.ListenAddr = strings.TrimSpace(*listen)
	}
	if strings.TrimSpace(*serverURL) != "" {
		cfg.ServerURL = strings.TrimRight(strings.TrimSpace(*serverURL), "/")
	}
	if strings.TrimSpace(*token) != "" {
		cfg.Token = strings.TrimSpace(*token)
	}
	if *paused {
		cfg.Paused = true
	}
	if strings.TrimSpace(*extraDir) != "" {
		for _, d := range strings.Split(*extraDir, ",") {
			d = strings.TrimSpace(d)
			if d != "" {
				cfg.ExtraDirs = append(cfg.ExtraDirs, d)
			}
		}
	}
	if strings.TrimSpace(*boundAccounts) != "" {
		cfg.LocalBoundAccounts = scanner.ParseBoundAccounts(*boundAccounts)
		v := *strictMatch
		cfg.LocalStrictAccountMatch = &v
		cfg.UseLocalAccountOverride = true
	}
	cfg.Normalize()

	store, err := storage.OpenAgentStore(*dbPath)
	if err != nil {
		log.Fatalf("打开本地缓存数据库失败: %v", err)
	}
	defer store.Close()

	var roots []scanner.SourceRoot
	if *noDefaultRoots {
		roots = []scanner.SourceRoot{}
	} else {
		roots = scanner.DefaultSourceRoots()
	}

	ag := agent.New(cfg, store, agent.Options{
		ConfigPath:   *cfgPath,
		DBPath:       *dbPath,
		DefaultRoots: roots,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ag.StartBackground(ctx)

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           ag,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		log.Println("收到退出信号，正在优雅关闭采集器...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	modeDesc := "纯本地模式（未绑定远端服务端）"
	if cfg.ServerURL != "" && cfg.Token != "" {
		if cfg.Paused {
			modeDesc = "已绑定远端（当前处于暂停上报 / 个人号模式）"
		} else {
			modeDesc = "已绑定远端 -> " + cfg.ServerURL
		}
	}
	log.Printf("agy-quota 采集器已启动 (%s)，%s，本地看板: http://%s", version.Version, modeDesc, cfg.ListenAddr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("采集器本地 Web 监听失败: %v", err)
	}
}

func runAutostart(args []string) {
	if len(args) == 0 {
		fmt.Println("用法: agy-quota autostart <install|uninstall|status> [--listen 127.0.0.1:17890]")
		os.Exit(1)
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("autostart", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:17890", "采集器本地监听地址")
	cfgPath := fs.String("config", "", "指定配置文件路径（留空使用默认）")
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
		ListenAddr:     *listen,
	}

	switch action {
	case "install":
		if err := autostart.Install(opts); err != nil {
			log.Fatalf("安装开机自启失败: %v", err)
		}
		fmt.Printf("已成功安装开机自启（可执行文件: %s）\n", exe)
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

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
