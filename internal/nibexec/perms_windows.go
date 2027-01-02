//go:build windows

package nibexec

import (
	"fmt"
	"os"
)

func checkPrivateSocketDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("nib-executor: inspect socket directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("nib-executor: socket parent %s is not a directory", dir)
	}
	return nil
}
