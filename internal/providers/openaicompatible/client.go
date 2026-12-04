package openaicompatible

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

	"example.org/auguard/internal/providers"
	"github.com/google/jsonschema-go/jsonschema"
)

const (
	maxBodyBytes   = 1 << 20
	keyLimit       = 4096
	requestTimeout = 5 * time.Second
	retryDelay     = 100 * time.Millisecond
)

var (
	ErrConfig      = errors.New("invalid provider configuration")
	ErrCredentials = errors.New("missing or invalid provider credentials")
	ErrTransport   = errors.New("provider transport error")
	ErrBodyLimit   = errors.New("provider response exceeds 1 MiB")
)

type HTTPStatusError struct {
	Status int
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("provider returned HTTP %d", e.Status)
}

type Config struct {
	Endpoint           string
	AllowedHosts       []string
	Model              string
	KeyFile            string
	SupportsStructured bool
	Structured         bool
	Tools              []providers.ToolSpec
}

type Client struct {
	endpoint        string
	model           string
	apiKey          string
	http            *http.Client
	schemas         *providers.ToolSchemas
	structuredFinal *jsonschema.Resolved
}

func New(config Config) (*Client, error) {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	transport := &http.Transport{
		Protocols:              protocols,
		DialContext:            (&net.Dialer{Timeout: requestTimeout, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:    requestTimeout,
		IdleConnTimeout:        90 * time.Second,
		MaxIdleConnsPerHost:    2,
		MaxResponseHeaderBytes: 64 << 10,
	}
	return newClient(config, transport)
}

// Tests inject a loopback transport while exercising the same endpoint checks.
func newClient(config Config, transport http.RoundTripper) (*Client, error) {
	endpoint, err := url.Parse(config.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
		endpoint.User != nil || endpoint.Opaque != "" || endpoint.RawQuery != "" ||
		endpoint.ForceQuery || strings.Contains(config.Endpoint, "#") ||
		(endpoint.Port() != "" && endpoint.Port() != "443") ||
		!slices.Contains(config.AllowedHosts, strings.ToLower(endpoint.Hostname())) ||
		len(config.Model) > 256 || strings.TrimSpace(config.Model) == "" ||
		(config.Structured && !config.SupportsStructured) {
		return nil, ErrConfig
	}
	schemas, err := providers.RegisterToolSchemas(config.Tools)
	if err != nil {
		return nil, err
	}
	var final *jsonschema.Resolved
	if config.Structured {
		final, err = providers.CompileObjectSchema([]byte(finalSchema))
		if err != nil {
			return nil, ErrConfig
		}
	}
	key, err := readKey(config.KeyFile)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return &Client{endpoint: endpoint.String(), model: config.Model, apiKey: key,
		http: client, schemas: schemas, structuredFinal: final}, nil
}

func readKey(path string) (string, error) {
	key := os.Getenv("AU_GUARD_API_KEY")
	if path != "" {
		data, err := readKeyFile(path)
		if err != nil {
			return "", ErrCredentials
		}
		key = string(data)
	}
	key = strings.TrimSpace(key)
	if key == "" || len(key) > keyLimit {
		return "", ErrCredentials
	}
	for _, c := range key {
		if c < 0x21 || c > 0x7e {
			return "", ErrCredentials
		}
	}
	return key, nil
}

func readKeyFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || info.Size() > keyLimit {
		return nil, ErrCredentials
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, ErrCredentials
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || opened.Mode().Perm() != 0600 || !os.SameFile(info, opened) {
		return nil, ErrCredentials
	}
	data, err := io.ReadAll(io.LimitReader(file, keyLimit+1))
	if err != nil || len(data) > keyLimit {
		return nil, ErrCredentials
	}
	return data, nil
}

func (c *Client) Complete(ctx context.Context, request providers.Request) (providers.Response, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return providers.Response{}, err
	}
	body, offered, err := c.encodeRequest(request)
	if err != nil {
		return providers.Response{}, err
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return providers.Response{}, err
		}
		result, retry, err := c.doOnce(ctx, body, offered)
		if ctx.Err() != nil {
			return providers.Response{}, ctx.Err()
		}
		if !retry || attempt == 1 {
			return result, err
		}
		timer := time.NewTimer(retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return providers.Response{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func (c *Client) doOnce(ctx context.Context, body []byte, offered map[string]bool) (providers.Response, bool, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return providers.Response{}, false, ErrConfig
	}
	// A replay of this POST is controlled exclusively by Complete.
	request.GetBody = nil
	request.Header.Set("Authorization", "Bearer "+c.apiKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return providers.Response{}, temporaryTransport(err), ErrTransport
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		code := response.StatusCode
		return providers.Response{}, code == 429 || (code >= 500 && code <= 599), &HTTPStatusError{Status: code}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBodyBytes+1))
	if err != nil {
		return providers.Response{}, temporaryTransport(err), ErrTransport
	}
	if len(data) > maxBodyBytes {
		return providers.Response{}, false, ErrBodyLimit
	}
	result, err := c.decodeResponse(data, offered)
	return result, false, err
}

func temporaryTransport(err error) bool {
	var network net.Error
	return (errors.As(err, &network) && network.Timeout()) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNREFUSED)
}

var _ providers.Model = (*Client)(nil)
