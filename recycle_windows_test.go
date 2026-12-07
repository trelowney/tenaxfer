package main

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The Recycle Bin switched off for the drive ("Don't move files to the Recycle Bin") → not offered; back on → offered.
func TestRecycleBinOn(t *testing.T) {
	dir := t.TempDir()
	if !recycleBinOn(dir) {
		t.Skip("the Recycle Bin is already off on this machine's temp drive")
	}
	vol := make([]uint16, 300)
	p, _ := windows.UTF16PtrFromString(dir)
	if err := windows.GetVolumePathName(p, &vol[0], 300); err != nil {
		t.Fatal(err)
	}
	name := make([]uint16, 64)
	if err := windows.GetVolumeNameForVolumeMountPoint(&vol[0], &name[0], 64); err != nil {
		t.Fatal(err)
	}
	v := windows.UTF16ToString(name)
	guid := v[strings.Index(v, "{") : strings.Index(v, "}")+1]
	kp := `Software\Microsoft\Windows\CurrentVersion\Explorer\BitBucket\Volume\` + guid
	k, existed, err := registry.CreateKey(registry.CURRENT_USER, kp, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	old, _, oldErr := k.GetIntegerValue("NukeOnDelete")
	t.Cleanup(func() {
		if oldErr == nil {
			k.SetDWordValue("NukeOnDelete", uint32(old))
		} else {
			k.DeleteValue("NukeOnDelete")
		}
		k.Close()
		if !existed {
			registry.DeleteKey(registry.CURRENT_USER, kp)
		}
	})
	if err := k.SetDWordValue("NukeOnDelete", 1); err != nil {
		t.Fatal(err)
	}
	if recycleBinOn(dir) {
		t.Fatal("the bin is off for the drive but still offered")
	}
	k.SetDWordValue("NukeOnDelete", 0)
	if !recycleBinOn(dir) {
		t.Fatal("the bin is back on but not offered")
	}
	if recycleBinOn(`\\server\share\x`) {
		t.Fatal("a network path has no Recycle Bin")
	}
}
