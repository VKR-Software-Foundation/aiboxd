package kernel

// BackendReal is the backend name that selects the host adapters; every other
// value is the fake. It is stated in the kernel leaf so options/model and
// composition/wiring share one spelling without options importing wiring.
const (
	BackendReal = "real"
	BackendFake = "fake"
)
