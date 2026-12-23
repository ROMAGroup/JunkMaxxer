package rules

// The decisions of working on another device (internal/remote). They are made on that device.

// RemoteMay decides whether the paired computer may work here: JunkMaxxer is on, somebody at this
// device allowed it, and the computer asking is the one that was allowed.
// Lean: JunkMaxxer.Remote.may.
func RemoteMay(master, granted, samePair bool) bool { return master && granted && samePair }

// WriteOK decides whether a file is written (or a write undone): only if it still is what the
// writer last saw, which may be that there was none. Lean: JunkMaxxer.Remote.writeOK.
func WriteOK(there, expectNone, same bool) bool {
	if there {
		return !expectNone && same
	}
	return expectNone
}

// RemotePause is how many seconds a device waits before it looks for its computer again, idle
// seconds after the last work. Lean: JunkMaxxer.Remote.pause.
func RemotePause(idle int64) int64 {
	if idle < 120 {
		return 1
	}
	return 10
}
