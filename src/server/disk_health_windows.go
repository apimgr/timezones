//go:build windows

package server

import "golang.org/x/sys/windows"

func diskFreeBytes(path string) (uint64, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var freeForCaller, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(name, &freeForCaller, &total, &totalFree); err != nil {
		return 0, err
	}
	return freeForCaller, nil
}
