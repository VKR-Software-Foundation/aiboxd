package shared

import (
	"encoding/json"
	"net/http"
)

// WriteNDJSON writes one record and flushes it. One Write for the record keeps a
// line atomic; the flush is what makes it visible before the command ends.
func WriteNDJSON(w http.ResponseWriter, f http.Flusher, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := w.Write(line); err != nil {
		return err
	}
	f.Flush()
	return nil
}
