package server

import (
	"net/url"
	"strings"
)

// OriginAllowed implements the RELAY_ALLOWED_ORIGINS whitelist. An empty
// whitelist preserves the old permissive behaviour and is logged as a warning
// at startup. "*" is accepted explicitly but discouraged.
func OriginAllowed(origin string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	if origin == "" {
		// Non-browser clients (CLI, tests) send no Origin. Allow them; the
		// ticket requirement is the actual access control.
		return true
	}
	norm := normalizeOrigin(origin)
	for _, a := range allowed {
		if a == "*" || normalizeOrigin(a) == norm {
			return true
		}
	}
	return false
}

func normalizeOrigin(origin string) string {
	origin = strings.TrimSpace(strings.TrimSuffix(origin, "/"))
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return strings.ToLower(origin)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	return scheme + "://" + host
}
