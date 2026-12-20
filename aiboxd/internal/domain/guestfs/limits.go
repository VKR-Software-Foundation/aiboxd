package guestfs

import (
	"errors"
	"fmt"
)

// The size bounds a write is measured against, and the one error each of them
// raises.
//
// They are exported because the adapter's tests and the conformance driver both
// state the numbers, and a bound quoted in two places that could drift is the
// exact defect this file is documentation FOR: the payload limit was once sized
// against the ttrpc frame alone, so every chunk over 64 KiB failed execve with
// E2BIG while the tests stayed green.

// MaxBody is a sanity cap on the COMPRESSED body, and it is NOT the bound that
// protects the daemon.
//
// The SDK has already read the whole tarball into memory before sending it
// (write-file-archive.js consumes the FileWriter's readable), so the body is one
// upload rather than a stream. Capping it bounds the bytes the handler pulls off
// the socket.
//
// It cannot protect the heap. gzip's ratio is unbounded — a few hundred KiB of it
// expands to hundreds of GiB of zeroes — so a limit on the compressed stream says
// nothing about what the decoder produces. That is what MaxTotal and MaxEntry
// bound, applied while DECOMPRESSING: the daemon previously read each entry with
// an unbounded io.ReadAll from the gzip reader and could be OOM-killed by one
// request, taking every sandbox with it.
const MaxBody = 256 << 20 // 256 MiB of gzip

// MaxTotal is the most DECOMPRESSED tar bytes one request may produce, counted
// across every entry and every header.
const MaxTotal = 256 << 20 // 256 MiB

// MaxEntry is the most contiguous data one tar entry may carry, i.e. the largest
// single allocation this package will make for a file's content. It is the
// per-allocation bound; MaxTotal is the aggregate one. Both are needed: a total
// bound alone still permits one 256 MiB ReadAll, and a per-entry bound alone
// permits unlimited entries.
const MaxEntry = 64 << 20 // 64 MiB

// ErrTooLarge reports that the archive's decompressed size exceeded MaxTotal or
// MaxEntry.
//
// It is a distinct error so the handler answers it with a typed 4xx: the request
// is a client error (an archive the caller must not send), not a server fault, and
// the caller needs to be told that rather than receiving a 500 that suggests
// retrying.
var ErrTooLarge = errors.New("archive expands past the size this endpoint accepts")

// ErrUnwritableName reports an entry whose name the container cannot express.
var ErrUnwritableName = errors.New("entry name is not a path")

// PathEscapesBaseError names the entry that left the base. It is a distinct type
// so the handler can answer with a code of its own rather than folding a security
// refusal into a generic 400.
type PathEscapesBaseError struct {
	Entry string
}

func (e *PathEscapesBaseError) Error() string {
	return fmt.Sprintf("entry %q escapes the base directory", e.Entry)
}
