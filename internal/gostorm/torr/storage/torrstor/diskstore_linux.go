package torrstor

import (
	"os"
	"syscall"
)

// allocated returns the bytes actually allocated to a (sparse) file.
func allocated(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Blocks * 512
	}
	return fi.Size()
}
