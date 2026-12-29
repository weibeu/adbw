// Command adbw connects Android phones to adb over Wi-Fi.
package main

import (
	"os"
	"runtime/debug"

	"github.com/weibeu/adbw/internal/adbw"
)

// version is set at build time: -ldflags "-X main.version=…".
var version = "dev"

func main() {
	if version == "dev" { // go install …@v1.2.3 records the version itself
		if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			version = bi.Main.Version
		}
	}
	os.Exit(adbw.Main(os.Args[1:], version))
}
