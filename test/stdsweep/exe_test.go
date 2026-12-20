package stdsweep

import "runtime"

// exeSuffix is the executable suffix of the host (".exe" on Windows).
var exeSuffix = map[bool]string{true: ".exe"}[runtime.GOOS == "windows"]
