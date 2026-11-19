//go:build !windows

package folders

// volumes is the filesystem root.
func volumes() []string { return []string{"/"} }

// Remote is false off Windows: there is no drive letter to classify, and a slow mount is
// bounded by the Gate instead.
func Remote(string) bool { return false }
