//go:build windows

package paths

import "syscall"

func isElevated() bool {
	procedure := syscall.NewLazyDLL("shell32.dll").NewProc("IsUserAnAdmin")
	result, _, _ := procedure.Call()
	return result != 0
}
