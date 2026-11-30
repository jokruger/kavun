//go:build windows

package exec

import (
	"errors"
	"os"
	"syscall"
)

// errorInvalidParameter is Windows' ERROR_INVALID_PARAMETER, which syscall does not name.
const errorInvalidParameter = syscall.Errno(87)

// lookupProcess answers the process with that pid, or nil when there is none. On Windows os.FindProcess opens the
// process, and a pid that names no process fails with ERROR_INVALID_PARAMETER.
func lookupProcess(pid int) (*os.Process, error) {
	proc, err := os.FindProcess(pid)
	if errors.Is(err, errorInvalidParameter) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return proc, nil
}
