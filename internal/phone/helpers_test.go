package phone

import "os"

func mkdir(dir string) error                   { return os.Mkdir(dir, 0700) }
func chmod(dir string, mode os.FileMode) error { return os.Chmod(dir, mode) }
