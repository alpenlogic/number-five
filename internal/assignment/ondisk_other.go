//go:build !darwin

package assignment

// onDisk returns dir as the volume spells it, which here is as given.
func onDisk(dir string) (string, error) { return dir, nil }
