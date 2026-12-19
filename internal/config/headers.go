package config

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// reservedProviderHeaders are request headers the proxy owns or updates per
// request. Allowing configuration to set them would break upstream
// authentication, content negotiation, or request routing.
var reservedProviderHeaders = map[string]struct{}{
	"accept":              {},
	"authorization":       {},
	"connection":          {},
	"content-length":      {},
	"content-type":        {},
	"host":                {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"te":                  {},
	"trailer":             {},
	"transfer-encoding":   {},
	"upgrade":             {},
	"x-request-id":        {},
}

// normalizeProviderHeaders validates configured provider request headers and
// returns them canonicalized. Header names are kept in sorted order only for
// deterministic error reporting; maps are unordered in Go.
func normalizeProviderHeaders(value map[string]string, field string) (map[string]string, error) {
	if len(value) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	headers := make(map[string]string, len(value))
	for _, key := range keys {
		name := strings.TrimSpace(key)
		if name == "" {
			return nil, fmt.Errorf("%s: header name must not be empty", field)
		}
		if err := validateHeaderName(name); err != nil {
			return nil, fmt.Errorf("%s: header %q: %w", field, name, err)
		}
		if _, reserved := reservedProviderHeaders[strings.ToLower(name)]; reserved {
			return nil, fmt.Errorf("%s: header %q is managed by the proxy and may not be set", field, name)
		}
		headerValue := strings.TrimSpace(value[key])
		if err := validateHeaderValue(headerValue); err != nil {
			return nil, fmt.Errorf("%s: header %q: %w", field, name, err)
		}
		headers[http.CanonicalHeaderKey(name)] = headerValue
	}
	return headers, nil
}

func validateHeaderName(name string) error {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		}
		return fmt.Errorf("invalid header name")
	}
	return nil
}

func validateHeaderValue(value string) error {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c == '\t' || c >= 0x20 && c != 0x7f {
			continue
		}
		return fmt.Errorf("contains an invalid control character")
	}
	return nil
}
