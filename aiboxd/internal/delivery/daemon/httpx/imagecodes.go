package httpx

// Image-map error codes. Each names a different mistake with a different fix, so
// they are not collapsed into one: an unknown managed name is a client asking
// for a name the table does not serve, an unsupported architecture is a host
// capability limit, and an invalid reference is a malformed string.
//
// They live beside the code/status table because StatusForCode is what turns
// each into a 400; the image map that raises them is a separate package.
const (
	CodeUnknownImage         = "unknown_image"
	CodeUnsupportedImageArch = "unsupported_image_arch"
	CodeInvalidImage         = "invalid_image"
)
