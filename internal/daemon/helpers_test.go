package daemon

import "os"

func writeRaw(path string, b []byte) error { return os.WriteFile(path, b, 0o600) }
