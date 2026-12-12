package gover

import (
	"regexp"
	"runtime"
)

// Min is the oldest language version QLX supports.
const Min = "1.27"

var versionRe = regexp.MustCompile(`go([0-9]+)\.([0-9]+)`)

// Directive returns the go directive for a scratch module: the running
// toolchain's major.minor, never older than Min unless the toolchain itself is
// older (so a developer on an older toolchain still gets a buildable module).
func Directive() string {
	return directiveFor(runtime.Version())
}

// directiveFor is Directive over an explicit version string, for tests:
// a devel toolchain reports "devel go1.28-..." (or "go1.28-devel_..."),
// neither of which may leak into a go.mod as "go devel" or similar.
func directiveFor(v string) string {
	m := versionRe.FindStringSubmatch(v)
	if m == nil {
		return Min
	}
	return m[1] + "." + m[2]
}
