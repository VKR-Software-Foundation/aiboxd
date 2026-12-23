package sandbox

import (
	"net/http"
	"strconv"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	domainsandbox "aiboxd/internal/domain/sandbox"
)

// parsePorts validates a requested port declaration. Nil means "the field was
// absent"; a non-nil empty slice is an explicit clear.
func parsePorts(raw *[]int) ([]int, error) {
	if raw == nil {
		return nil, nil
	}
	if err := domainsandbox.ValidatePorts(*raw); err != nil {
		return nil, httpx.Errorf(httpx.CodeBadRequest, "ports: %v", err)
	}
	return *raw, nil
}

// routesFor builds the wire route array for sandboxID's declared ports. The url
// is derived from the request's own host and transport, the same way
// interactiveURL derives the WebSocket endpoint.
func routesFor(r *http.Request, sandboxID string, ports []int) []dto.RouteDTO {
	out := make([]dto.RouteDTO, 0, len(ports))
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	for _, p := range ports {
		out = append(out, dto.RouteDTO{
			URL:       scheme + "://" + r.Host,
			Subdomain: sandboxID + "-" + strconv.Itoa(p),
			DHCPort:   p,
		})
	}
	return out
}
