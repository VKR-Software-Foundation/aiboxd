package sandbox

import (
	"net"
	"net/http"
	"strconv"
	"strings"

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
// is the complete per-port address scheme://host:port derived from the request's
// host and transport, replacing any port the request Host already carries.
func routesFor(r *http.Request, sandboxID string, ports []int) []dto.RouteDTO {
	out := make([]dto.RouteDTO, 0, len(ports))
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	host := hostWithoutPort(r.Host)
	for _, p := range ports {
		out = append(out, dto.RouteDTO{
			URL:       scheme + "://" + net.JoinHostPort(host, strconv.Itoa(p)),
			Subdomain: sandboxID + "-" + strconv.Itoa(p),
			DHCPort:   p,
		})
	}
	return out
}

// hostWithoutPort returns the host part of a request Host, dropping any port it
// already carries and unwrapping an IPv6 literal's brackets so JoinHostPort can
// add the declared port back exactly once.
func hostWithoutPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		return strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	return host
}
