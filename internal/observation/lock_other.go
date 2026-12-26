//go:build !darwin && !linux && !windows

package observation

import "errors"

func lock(string, bool) (func(), error) {
	return nil, errors.New("observation is unsupported on this platform")
}
