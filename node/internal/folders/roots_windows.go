package folders

import (
	"path/filepath"

	"golang.org/x/sys/windows"
)

// volumes lists the local drive roots from the drive bitmask, without touching any drive:
// fixed, removable, optical and RAM drives. Network drives are left out.
func volumes() []string {
	var out []string
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	for i := range 26 {
		if mask&(1<<i) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		if local(root) {
			out = append(out, root)
		}
	}
	return out
}

// local reports whether the drive root is a local drive. An unknown or missing drive counts
// as not local.
func local(root string) bool {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	switch windows.GetDriveType(p) {
	case windows.DRIVE_FIXED, windows.DRIVE_REMOVABLE, windows.DRIVE_CDROM, windows.DRIVE_RAMDISK:
		return true
	}
	return false
}

// Remote reports whether dir lies on a drive that is not local: a mapped network drive, or a
// drive of unknown type. dir is a drive-letter path cleaned by projects.Clean.
func Remote(dir string) bool {
	v := filepath.VolumeName(dir)
	if len(v) != 2 || v[1] != ':' {
		return true
	}
	return !local(v + `\`)
}
