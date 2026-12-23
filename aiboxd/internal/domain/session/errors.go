package session

import "aiboxd/internal/domain/session/model"

// ErrInvalidRecord is returned when a session record fails validation: an empty
// id, an unknown status, or no sandbox id. Callers check it with errors.Is.
var ErrInvalidRecord = model.ErrInvalidRecord
