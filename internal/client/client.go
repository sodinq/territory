// Package client is the HTTP client of the territory API, shared by trctl and
// any other program that needs to talk to a control plane.
package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sodinq/territory/api/v1alpha1"
)

const DefaultEndpoint = "https://127.0.0.1:9443"
const DefaultTimeout = 30 * time.Second

type Config struct {
	Endpoint   string
	CACertFile string
	CertFile   string
	KeyFile    string
	Insecure   bool
	Timeout    time.Duration
}

type Client struct {
	base string
	http *http.Client
}

func New(cfg Config) (*Client, error) {
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = DefaultEndpoint
	}
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return nil, fmt.Errorf("client: endpoint %q: %w", endpoint, err)
	}
	if parsed.Host == "" {
		return nil, fmt.Errorf("client: endpoint %q has no host", endpoint)
	}

	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	tlsConfig, err := buildTLS(cfg)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		TLSClientConfig:   tlsConfig,
		ForceAttemptHTTP2: true,
	}
	return &Client{
		base: strings.TrimRight(endpoint, "/"),
		http: &http.Client{Transport: transport, Timeout: timeout},
	}, nil
}

func buildTLS(cfg Config) (*tls.Config, error) {
	out := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: cfg.Insecure}
	if cfg.CACertFile != "" {
		pem, err := os.ReadFile(cfg.CACertFile)
		if err != nil {
			return nil, fmt.Errorf("client: read CA %s: %w", cfg.CACertFile, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("client: CA %s contains no certificates", cfg.CACertFile)
		}
		out.RootCAs = pool
	}
	if cfg.CertFile != "" || cfg.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("client: load client certificate: %w", err)
		}
		out.Certificates = []tls.Certificate{cert}
	}
	return out, nil
}

type StatusError struct {
	Code    int
	Reason  string
	Message string
}

func (e *StatusError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("api error (%d): %s", e.Code, e.Message)
	}
	return fmt.Sprintf("api error (%d %s): %s", e.Code, e.Reason, e.Message)
}

func IsNotFound(err error) bool {
	var statusErr *StatusError
	return errors.As(err, &statusErr) && statusErr.Code == http.StatusNotFound
}

type statusBody struct {
	Message string `json:"message"`
	Reason  string `json:"reason"`
	Code    int    `json:"code"`
}

type List struct {
	Kind       string `json:"kind"`
	APIVersion string `json:"apiVersion"`
	Metadata   struct {
		ResourceVersion int64 `json:"resourceVersion"`
	} `json:"metadata"`
	Items []json.RawMessage `json:"items"`
}

type Event struct {
	Type   string          `json:"type"`
	Object json.RawMessage `json:"object"`
}

func pathFor(kind, name, subresource string) (string, error) {
	info, err := v1alpha1.LookupKind(kind)
	if err != nil {
		return "", err
	}
	path := "/apis/" + v1alpha1.GroupName + "/" + v1alpha1.Version + "/" + info.Plural
	if name != "" {
		path += "/" + url.PathEscape(name)
	}
	if subresource != "" {
		path += "/" + subresource
	}
	return path, nil
}

func (c *Client) Get(ctx context.Context, kind, name string) (json.RawMessage, error) {
	path, err := pathFor(kind, name, "")
	if err != nil {
		return nil, err
	}
	body, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(body), nil
}

func (c *Client) List(ctx context.Context, kind, selector string) (*List, error) {
	query := url.Values{}
	if selector != "" {
		query.Set("labelSelector", selector)
	}
	return c.ListQuery(ctx, kind, query)
}

// ListQuery lists a kind with raw query parameters, e.g. events filtered by
// involvedObject.
func (c *Client) ListQuery(ctx context.Context, kind string, query url.Values) (*List, error) {
	path, err := pathFor(kind, "", "")
	if err != nil {
		return nil, err
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	body, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var list List
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("client: decode list: %w", err)
	}
	return &list, nil
}

func (c *Client) Create(ctx context.Context, kind string, body []byte) (json.RawMessage, error) {
	path, err := pathFor(kind, "", "")
	if err != nil {
		return nil, err
	}
	out, err := c.do(ctx, http.MethodPost, path, body)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

func (c *Client) Update(ctx context.Context, kind, name string, body []byte) (json.RawMessage, error) {
	path, err := pathFor(kind, name, "")
	if err != nil {
		return nil, err
	}
	out, err := c.do(ctx, http.MethodPut, path, body)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

func (c *Client) Delete(ctx context.Context, kind, name string, revision int64) error {
	path, err := pathFor(kind, name, "")
	if err != nil {
		return err
	}
	if revision != 0 {
		path += fmt.Sprintf("?resourceVersion=%d", revision)
	}
	_, err = c.do(ctx, http.MethodDelete, path, nil)
	return err
}

func (c *Client) Watch(ctx context.Context, kind, section string, afterRevision int64) (<-chan Event, error) {
	path, err := pathFor(kind, "", "")
	if err != nil {
		return nil, err
	}
	query := url.Values{"watch": []string{"true"}}
	if section != "" && section != "object" {
		query.Set("section", section)
	}
	if afterRevision > 0 {
		query.Set("resourceVersion", fmt.Sprint(afterRevision))
	}

	watchCtx, cancel := context.WithCancel(ctx)
	request, err := http.NewRequestWithContext(watchCtx, http.MethodGet, c.base+path+"?"+query.Encode(), nil)
	if err != nil {
		cancel()
		return nil, err
	}
	// A watch is a long-lived stream: it must not inherit the unary
	// request timeout.
	streaming := &http.Client{Transport: c.http.Transport}
	response, err := streaming.Do(request)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("client: watch %s: %w", kind, err)
	}
	if response.StatusCode != http.StatusOK {
		defer response.Body.Close()
		cancel()
		return nil, decodeError(response)
	}

	events := make(chan Event, 16)
	go func() {
		defer close(events)
		defer cancel()
		defer response.Body.Close()
		decoder := json.NewDecoder(bufio.NewReader(response.Body))
		for {
			var event Event
			if err := decoder.Decode(&event); err != nil {
				if !errors.Is(err, io.EOF) {
					return
				}
				return
			}
			select {
			case events <- event:
			case <-watchCtx.Done():
				return
			}
		}
	}()
	return events, nil
}

// JoinRequest redeems a bootstrap token for a client certificate.
type JoinRequest struct {
	Token    string            `json:"token"`
	NodeName string            `json:"nodeName"`
	Labels   map[string]string `json:"labels,omitempty"`
	Region   string            `json:"region,omitempty"`
	Zone     string            `json:"zone,omitempty"`
}

// JoinResponse is the credential a joined node keeps.
type JoinResponse struct {
	NodeName    string `json:"nodeName"`
	CACert      string `json:"caCert"`
	Certificate string `json:"certificate"`
	Key         string `json:"key"`
}

// Join exchanges a token for a certificate. The caller has no identity yet, so
// this is the only endpoint used before mTLS is configured.
func (c *Client) Join(ctx context.Context, request JoinRequest) (*JoinResponse, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	payload, err := c.do(ctx, http.MethodPost, "/bootstrap/join", body)
	if err != nil {
		return nil, err
	}
	var response JoinResponse
	if err := json.Unmarshal(payload, &response); err != nil {
		return nil, fmt.Errorf("client: decode join response: %w", err)
	}
	return &response, nil
}

func (c *Client) Version(ctx context.Context) (json.RawMessage, error) {
	body, err := c.do(ctx, http.MethodGet, "/version", nil)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(body), nil
}

func (c *Client) Ready(ctx context.Context) (json.RawMessage, error) {
	body, err := c.do(ctx, http.MethodGet, "/readyz", nil)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(body), nil
}

func (c *Client) Discovery(ctx context.Context) (json.RawMessage, error) {
	body, err := c.do(ctx, http.MethodGet, "/apis/"+v1alpha1.GroupName+"/"+v1alpha1.Version, nil)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(body), nil
}

func (c *Client) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Accept", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("client: %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, decodeError(response)
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err != nil {
		return nil, fmt.Errorf("client: read response: %w", err)
	}
	return payload, nil
}

func decodeError(response *http.Response) error {
	statusErr := &StatusError{Code: response.StatusCode}
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err == nil {
		var body statusBody
		if json.Unmarshal(payload, &body) == nil {
			statusErr.Reason = body.Reason
			statusErr.Message = body.Message
		}
	}
	if statusErr.Message == "" {
		statusErr.Message = http.StatusText(response.StatusCode)
	}
	return statusErr
}
