package govern

import _ "unsafe"

//go:linkname plantedMissing nowhere.missing
func plantedMissing()

func init() { plantedMissing() }
