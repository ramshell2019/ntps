package web

import "embed"

// FS 是内置的 Web 管理界面资源。全部本地化，不依赖外网 CDN。
//
//go:embed index.html app.js style.css
var FS embed.FS
