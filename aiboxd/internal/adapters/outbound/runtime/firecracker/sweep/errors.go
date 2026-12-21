package sweep

import "aiboxd/internal/adapters/outbound/runtime/firecracker/config"

// ErrPidFileMissing is re-exported for the decision table's tests and for a
// caller of this package; it is the same value config defines.
var ErrPidFileMissing = config.ErrPidFileMissing

// SerialLogName is the console file this adapter writes, aliased from config so
// the ownership proof names it without a second copy of the literal.
const SerialLogName = config.SerialLogName
