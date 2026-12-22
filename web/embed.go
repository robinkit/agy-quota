package web

import "embed"

// StaticFiles 通过 embed.FS 将全部前端 HTML/CSS/JS 打进单二进制文件。
//
//go:embed static/*
var StaticFiles embed.FS
