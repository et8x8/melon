// yesand は、Orca ベースの AI エージェント駆動開発 CLI。
package main

import (
	"os"

	"github.com/et8x8/melon/internal/cli"
)

func main() {
	os.Exit(cli.NewApp().Execute(os.Args[1:]))
}
