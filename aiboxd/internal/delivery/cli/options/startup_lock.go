package options

// LockFileName is the file whose exclusive flock means "this daemon owns this
// chroot base". It lives INSIDE the base because that is the resource it
// protects: two daemons pointed at one <ChrootBase> would each see the other's
// jails as litter, and each sweep would be racing the other's boots.
//
// It is exported because both the startup sweep (internal/delivery/cli/backend) and the
// read-only `status` (internal/delivery/cli/statuscmd) name it, and neither may import the
// other.
const LockFileName = ".aiboxd.lock"
