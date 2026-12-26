package observation

import "errors"

// ErrLocked means that another program holds the lock.
var ErrLocked = errors.New("another program holds the lock")

// Lock takes the lock in dataDir for one program only. It does not wait.
func Lock(dataDir string) (func(), error) { return lock(dataDir, false) }

// LockShared takes the lock together with others that share it, and keeps out Lock.
func LockShared(dataDir string) (func(), error) { return lock(dataDir, true) }
