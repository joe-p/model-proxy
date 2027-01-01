// Package stencil is an alias for the omp pass (Stencil Cloud) provider.
package stencil

import (
	"time"

	"github.com/joe-p/model-proxy/internal/provider/omppass"
)

// Provider is the omp pass provider type.
type Provider = omppass.Provider

const (
	// DefaultBaseURL is the OpenAI-compatible root of Stencil Cloud.
	DefaultBaseURL = omppass.DefaultBaseURL
	// DefaultUserAgent identifies model-proxy.
	DefaultUserAgent = omppass.DefaultUserAgent
	// ClientHeader is the Stencil Cloud client attribution header.
	ClientHeader = omppass.ClientHeader
	// DefaultClientHeader is the default value of ClientHeader.
	DefaultClientHeader = omppass.DefaultClientHeader
)

// New returns an omp pass provider. See omppass.New.
func New(name, baseURL, apiKey string, dialTimeout, responseHeaderTimeout time.Duration, imagesPath string, extraHeaders ...map[string]string) (*Provider, error) {
	return omppass.New(name, baseURL, apiKey, dialTimeout, responseHeaderTimeout, imagesPath, extraHeaders...)
}
