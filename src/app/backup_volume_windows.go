//go:build windows

package app

import "golang.org/x/sys/windows"

func backupVolumeCapacity(path string) (uint64, error) {
	capacity, _, err := backupVolumeStats(path)
	return capacity, err
}

func backupVolumeStats(path string) (uint64, uint64, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	var freeForCaller, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(name, &freeForCaller, &total, &totalFree); err != nil {
		return 0, 0, err
	}
	return total, freeForCaller, nil
}
