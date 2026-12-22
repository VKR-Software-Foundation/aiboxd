package wire

// ErrorEnvelope is the daemon's one error body: nested under "error". A flat
// {code,message} would decode as empty and lose both.
type ErrorEnvelope struct {
	Error ErrorEntry `json:"error"`
}

// ErrorEntry is the {code,message} object two places on the wire carry: the
// daemon's terminal stream record (the SDK's LogError.data) and the older
// {"error":{...}} envelope's body. It is used through a pointer so an absent key
// decodes to nil rather than the zero struct, or every log line's string data
// would be "an error".
type ErrorEntry struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
