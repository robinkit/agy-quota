package version

// 构建版本信息，支持在发布脚本中通过 -ldflags 注入。
var (
	Version   = "0.5.1"
	Commit    = "dev"
	BuildTime = "unknown"
)
