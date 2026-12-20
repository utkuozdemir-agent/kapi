package ctl

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/api"
)

const apiBasePath = "/api/v1"

// NormalizeAPIBaseURL appends /api/v1 to raw while preserving any reverse-proxy path prefix.
func NormalizeAPIBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("admin URL must not be empty")
	}

	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("parse admin URL %q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("admin URL scheme must be http or https (got %q)", u.Scheme)
	}
	if u.Host == "" {
		return "", fmt.Errorf("admin URL %q is missing host", raw)
	}

	p := strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(p, apiBasePath) {
		p += apiBasePath
	}
	u.Path = p
	u.RawQuery = ""
	u.Fragment = ""

	return u.String(), nil
}

// NewClient constructs a generated Control API client pointed at adminURL.
func NewClient(
	adminURL string,
	timeout time.Duration,
	headers []string,
	httpClient *http.Client,
) (*api.ClientWithResponses, error) {
	baseURL, err := NormalizeAPIBaseURL(adminURL)
	if err != nil {
		return nil, err
	}

	parsedHeaders := make(http.Header)
	for _, raw := range headers {
		k, v, ok := strings.Cut(raw, ":")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid header %q (expected 'Key: Value')", raw)
		}
		parsedHeaders.Add(k, strings.TrimSpace(v))
	}

	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	opts := []api.ClientOption{api.WithHTTPClient(httpClient)}
	if len(parsedHeaders) > 0 {
		opts = append(opts, api.WithRequestEditorFn(func(_ context.Context, req *http.Request) error {
			for k, vals := range parsedHeaders {
				for _, v := range vals {
					req.Header.Add(k, v)
				}
			}

			return nil
		}))
	}

	return api.NewClientWithResponses(baseURL, opts...)
}
