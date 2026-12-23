package rules

// The decisions of a deploy: installing JunkMaxxer on another device (internal/deploy). The other
// end of the cable may be damaged, slow, unplugged or hostile, and the device may lose power at
// any moment, so what to do next is decided here, by functions proved in Lean, and not in the code
// that moves the bytes.

// Chunks is how many chunks of c bytes cover size bytes. Lean: JunkMaxxer.Transfer.chunks.
func Chunks(size, c int64) int64 {
	if size <= 0 || c <= 0 {
		return 0
	}
	return (size + c - 1) / c
}

// ChunkLen is the length of chunk i: c, except for the last one, and 0 past the end.
// Lean: JunkMaxxer.Transfer.chunkLen.
func ChunkLen(size, c, i int64) int64 { return min(c, max(0, size-i*c)) }

// ChunkOK decides whether an arriving chunk is written to disk: it exists, it has the right
// length, and its hash is the one the manifest promised. Lean: JunkMaxxer.Transfer.chunkOK.
func ChunkOK(size, c, i, length int64, hashOK bool) bool {
	return i >= 0 && i < Chunks(size, c) && length == ChunkLen(size, c, i) && hashOK
}

// Retry counts connections in a row that brought nothing; reaching limit means giving up. One that
// brought anything resets the count. Lean: JunkMaxxer.Transfer.retry.
func Retry(fails int64, progressed bool, limit int64) int64 {
	if progressed {
		return 0
	}
	return min(fails+1, limit)
}

// Actions of InstallNext. Each is a single rename, delete or marker file.
const (
	InstDone       = 0 // nothing left to do
	InstDropPrev   = 1 // delete prev
	InstMark       = 2 // set the trial marker
	InstCurToPrev  = 3
	InstStagedIn   = 4 // staged becomes cur
	InstPrevToCur  = 5
	InstUnmark     = 6 // clear the trial marker
	InstCurAside   = 7 // move cur out of the way
	InstCheckWorks = 8 // in place: check that it works, then confirm or undo
)

// InstallNext is the next action of an install (fwd) or of undoing whatever is not confirmed (a
// rollback, and the recovery after a crash), from which files exist. A device that has a working
// binary has one after every single action. Lean: JunkMaxxer.Install.next.
func InstallNext(fwd, cur, prev, staged, trial bool) int64 {
	switch {
	case fwd && staged && trial && cur && prev:
		return InstCurAside
	case fwd && staged && trial && cur:
		return InstCurToPrev
	case fwd && staged && trial:
		return InstStagedIn
	case fwd && staged && prev && cur:
		return InstDropPrev
	case fwd && staged && prev:
		return InstPrevToCur
	case fwd && staged:
		return InstMark
	case fwd && trial:
		return InstCheckWorks
	case fwd:
		return InstDone
	case prev && !cur:
		return InstPrevToCur
	case prev && trial:
		return InstCurAside
	case trial:
		return InstUnmark
	}
	return InstDone
}

// States and events of SessionNext, as the receiving device sees the conversation.
const (
	SessConnected = 0
	SessProved    = 1 // the other side knows the pairing code
	SessManifest  = 2 // a manifest was accepted
	SessComplete  = 3 // the whole file is here and its hash is right
	SessInstalled = 4
	SessClosed    = 5

	EvProof     = 1
	EvBadProof  = 2
	EvManifest  = 3
	EvChunk     = 4
	EvComplete  = 5
	EvInstalled = 6
)

// SessionNext is the state after an event; anything out of order closes the conversation for good.
// Lean: JunkMaxxer.Session.next.
func SessionNext(state, event int64) int64 {
	switch {
	case state == SessConnected && event == EvProof:
		return SessProved
	case state == SessProved && event == EvManifest:
		return SessManifest
	case state == SessManifest && event == EvChunk:
		return SessManifest
	case state == SessManifest && event == EvComplete:
		return SessComplete
	case state == SessComplete && event == EvInstalled:
		return SessInstalled
	}
	return SessClosed
}
