//go:build unix

package exec

import (
	"errors"
	"os"
	"syscall"
)

// lookupProcess answers the process with that pid, or nil when there is none. os.FindProcess always succeeds on
// Unix, so existence is probed with signal 0: no error or EPERM (it exists, it is not ours) is found; ESRCH, or a
// process Go already knows to be done (a pidfd that could not be opened), is not found.
func lookupProcess(pid int) (*os.Process, error) {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return nil, err
	}
	err = proc.Signal(syscall.Signal(0))
	switch {
	case err == nil, errors.Is(err, syscall.EPERM):
		return proc, nil
	case errors.Is(err, os.ErrProcessDone), errors.Is(err, syscall.ESRCH):
		_ = proc.Release()
		return nil, nil
	default:
		_ = proc.Release()
		return nil, err
	}
}
