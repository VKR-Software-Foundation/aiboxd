package dto

// The command-stream records: the NDJSON lines a waiting command emits and the
// in-band terminal error, plus the slice-side failure value they are rendered
// from.
//
// They are request/response SHAPES and live beside the DTOs for that reason; the
// adapter's record-keeping (which DTO a slice record was minted from, and how a
// ledger refusal becomes a wire pair) stays in the handler package, because that
// is the decision the split keeps out of the shapes.

// LogDTO is the wire {stream,data} record: LogLineBase plus the stream literal
// (validators.js:165-167). data is a STRING, never base64: the validator declares
// z.string() and api-client.js:276 counts it with .length, so base64 would be
// accepted as text and shown encoded to the caller.
type LogDTO struct {
	Stream string `json:"stream"`
	Data   string `json:"data"`
}

// LogErrorDTO is the in-band terminal error record, in the pinned SDK's exact
// shape (validators.js:168-179):
//
//	const LogError = z.object({
//		stream: z.literal("error"),
//		data: z.object({ code: z.string(), message: z.string() })
//	});
//
// It is NOT the API error envelope {"error":{...}}. api-client.js:273-274 runs
// every stream record through LogLine.parse and throws
// new StreamError(parsed.data.code, parsed.data.message, sessionId) when
// stream === "error"; the envelope fails that union and the SDK throws a ZodError
// instead, losing both the code and the message and skipping its recovery path.
// data is an OBJECT here, unlike LogDTO's string.
type LogErrorDTO struct {
	Stream string        `json:"stream"`
	Data   LogErrorEntry `json:"data"`
}

// LogErrorEntry is LogError's data object. Both fields are REQUIRED strings.
type LogErrorEntry struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
