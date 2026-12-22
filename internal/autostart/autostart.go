package autostart

// Status 描述当前平台开机自启的安装状态。
type Status struct {
	Platform  string `json:"platform"`
	Method    string `json:"method"`
	Installed bool   `json:"installed"`
	Detail    string `json:"detail"`
}

// Options 指定开机自启启动参数。
type Options struct {
	ExecutablePath string
	ConfigPath     string
	DBPath         string
	ListenAddr     string
}

// BuildAgentArgs 生成开机自启执行的 agent 子命令参数。
func BuildAgentArgs(opts Options) []string {
	args := []string{"agent"}
	if opts.ListenAddr != "" {
		args = append(args, "--listen", opts.ListenAddr)
	}
	if opts.ConfigPath != "" {
		args = append(args, "--config", opts.ConfigPath)
	}
	if opts.DBPath != "" {
		args = append(args, "--db", opts.DBPath)
	}
	return args
}
