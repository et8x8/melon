// Package templates は、yesand init で運用定義ディレクトリへ展開する標準雛形を埋め込む。
package templates

import "embed"

// Init は運用定義ディレクトリの雛形（init/ 配下を、そのままの相対パスで展開する）。
//
//go:embed all:init
var Init embed.FS

// InitRoot は Init の中の雛形のルート。
const InitRoot = "init"
