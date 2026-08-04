package daemon

import (
	"os"
	"runtime"
)

func daemonPATH() string      { return os.Getenv("PATH") }
func runtimePlatform() string { return runtime.GOOS + "/" + runtime.GOARCH }
