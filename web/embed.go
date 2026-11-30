package web

import _ "embed"

//go:embed index.html
var IndexHTML string

// FaviconSVG 是站点图标：服务端直接对外提供，cmd/site 生成静态站点时也复用它。
//
//go:embed favicon.svg
var FaviconSVG []byte
