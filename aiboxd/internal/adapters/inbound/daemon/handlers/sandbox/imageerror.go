package sandbox

import (
	"errors"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
)

// imageResolveError maps the image map's transport-neutral refusal to the wire
// error the dispatcher renders. The code table stays at the HTTP edge; views
// names only what was refused.
func imageResolveError(err error) error {
	var imgErr *views.ImageError
	if !errors.As(err, &imgErr) {
		return err
	}
	code := httpx.CodeBadRequest
	switch imgErr.Kind {
	case views.UnknownImage:
		code = httpx.CodeUnknownImage
	case views.UnsupportedImageArch:
		code = httpx.CodeUnsupportedImageArch
	case views.InvalidImage:
		code = httpx.CodeInvalidImage
	}
	return httpx.Errorf(code, "%s", imgErr.Message)
}
