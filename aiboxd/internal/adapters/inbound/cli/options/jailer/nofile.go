package jailer

import "aiboxd/internal/adapters/outbound/host/install"

// JailerNoFile is the jailer's descriptor budget.
func JailerNoFile(configured, ceiling, hostHard uint64) uint64 {
	return install.NoFile(configured, ceiling, hostHard)
}

// CheckJailerNoFile refuses a jailer limit above what the daemon itself may hold.
func CheckJailerNoFile(jailer, hostHard uint64, jailerFlag, ceilingFlag string) error {
	return install.CheckNoFile(jailer, hostHard, jailerFlag, ceilingFlag)
}
