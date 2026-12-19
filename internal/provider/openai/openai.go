// Package openai implements the generic OpenAI-compatible chat completions
// transport. Providers such as Private AI Gateway use this transport directly.
package openai

import (
	"time"

	"github.com/joe-p/model-proxy/internal/provider/openaicompat"
)

// Provider is an OpenAI-compatible chat completions provider.
type Provider = openaicompat.Provider

func New(name, baseURL, apiKey string, dialTimeout, responseHeaderTimeout time.Duration, imagesPath string, headerSets ...map[string]string) (*Provider, error) {
	var headers map[string]string
	if len(headerSets) > 0 {
		for _, set := range headerSets {
			if headers == nil {
				headers = make(map[string]string, len(set))
			}
			for key, value := range set {
				headers[key] = value
			}
		}
	}
	return openaicompat.New(openaicompat.Options{
		Name:                  name,
		BaseURL:               baseURL,
		APIKey:                apiKey,
		DialTimeout:           dialTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		ImagesPath:            imagesPath,
		Headers:               headers,
	})
}
