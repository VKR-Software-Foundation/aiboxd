package kernel

// snapshotLockPrefix namespaces a snapshot id in the lock table both slices share.
//
// The colon is what makes it safe, and it is load-bearing: sandbox and snapshot
// ids are both SnapshotIDCharset ([A-Za-z0-9.-]), so a BARE snapshot id could
// name a sandbox — two operations would serialize on one lock while each believed
// it was alone. ':' is in neither alphabet, so a key of this form can never be a
// sandbox id.
const snapshotLockPrefix = "snapshot:"

// SnapshotLockKey is the lock key a snapshot id is serialized under.
//
// It is HERE, not in either slice, because both slices must produce the SAME key
// from the same id: a create-from-snapshot holds it while it restores the
// snapshot's disk, and a delete or a reap holds it while it runs RemoveAll over
// that disk and marks the record deleted. Two independent concatenations would
// compile, read identically, and silently split the lock domain — a create could
// restore from a tree a concurrent reap is deleting, leaving a stored sandbox
// whose currentSnapshotId names a reclaimed disk.
//
// The rule belongs with the lock table, which lives in internal/domain/sandbox, so
// it cannot live there: internal/domain/snapshot/model imports internal/domain/sandbox,
// and a sandbox-side owner would make the snapshot slice's use the import cycle.
func SnapshotLockKey(snapshotID string) string { return snapshotLockPrefix + snapshotID }
