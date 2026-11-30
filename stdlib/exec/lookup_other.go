//go:build !unix && !windows

package exec

import (
	"fmt"
	"os"
	"runtime"
)

// lookupProcess cannot tell a running process from a missing one on this platform, so it refuses rather than
// answer a guess.
func lookupProcess(pid int) (*os.Process, error) {
	return nil, fmt.Errorf("finding a process is not supported on %s", runtime.GOOS)
}
