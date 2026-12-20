package kernel

// ExitCode is the status an in-guest process exited with. It is a value object
// only in the weak sense that the platform's range is 0..255; the zero value
// means "exited 0", which is why the use case returns a result struct rather
// than a bare code.
type ExitCode int

// Succeeded reports a zero exit status.
func (c ExitCode) Succeeded() bool { return c == 0 }
