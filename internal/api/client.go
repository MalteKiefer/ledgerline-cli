// Package api is a thin, typed client for the Ledgerline mobile/CLI API
// (the /api/v1 surface shared with the Android app). It handles transport
// security, bearer authentication, and decoding the server's JSON error shape.
package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultTimeout bounds a single request. Pairing polls are short; uploads set
// their own longer timeouts.
const DefaultTimeout = 30 * time.Second

// Retry policy for rate-limited and temporarily-unavailable responses (429 plus
// the 502/503/504 gateway statuses) and transient transport failures. A parallel
// bulk upload is bursty and periodically overloads the server or its reverse
// proxy; the client backs off (honouring Retry-After) and retries rather than
// failing the whole run.
const (
	maxRetries     = 8
	retryBaseDelay = 500 * time.Millisecond
	retryMaxDelay  = 30 * time.Second
)

// CertPinner records and verifies a server's certificate public-key hash across
// connections (trust-on-first-use). Check is given the leaf certificate's
// SubjectPublicKeyInfo SHA-256 and returns an error to abort the connection on a
// pin mismatch.
type CertPinner interface {
	Check(host string, spkiSHA256 []byte) error
}

// Client talks to one Ledgerline server. It is safe for sequential use; create
// one per command invocation.
type Client struct {
	baseURL    *url.URL
	token      string
	httpClient *http.Client
	pinner     CertPinner
}

// Option customises a Client.
type Option func(*Client)

// WithToken authenticates requests with the given Sanctum bearer.
func WithToken(token string) Option {
	return func(c *Client) { c.token = token }
}

// WithHTTPClient overrides the underlying HTTP client (used by tests). It also
// disables certificate pinning, since the caller supplies its own transport.
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.httpClient = h }
}

// WithCertPinner enables TOFU certificate pinning against p for https, non-
// loopback servers.
func WithCertPinner(p CertPinner) Option {
	return func(c *Client) { c.pinner = p }
}

// New builds a client for baseURL. The URL must be absolute and use https,
// except for loopback hosts where http is allowed to ease local development.
func New(baseURL string, opts ...Option) (*Client, error) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, errors.New("invalid server URL")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("server URL must not include credentials, query parameters or fragments")
	}
	if u.Hostname() == "" {
		return nil, fmt.Errorf("server URL must include a host, e.g. https://ledger.example.com")
	}
	if err := validateScheme(u); err != nil {
		return nil, err
	}
	u.Path = strings.TrimRight(u.Path, "/")

	c := &Client{baseURL: u}
	for _, opt := range opts {
		opt(c)
	}
	if c.httpClient == nil {
		c.httpClient = hardenedClient()
		// Pin the certificate for real (https, non-loopback) servers only.
		if c.pinner != nil && u.Scheme == "https" && !isLoopback(u.Hostname()) {
			installPinning(c.httpClient, u.Host, c.pinner)
		}
	}
	// The API is single origin and has no redirect endpoints. Do not follow
	// redirects with credentials or POST bodies, even with a custom client.
	transportClient := *c.httpClient
	transportClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.httpClient = &transportClient
	return c, nil
}

// installPinning adds a VerifyConnection hook that checks the leaf certificate's
// public-key hash against the pinner. It runs in addition to normal CA chain
// verification (InsecureSkipVerify stays false), so it only ever tightens trust.
func installPinning(hc *http.Client, host string, p CertPinner) {
	tr, ok := hc.Transport.(*http.Transport)
	if !ok || tr.TLSClientConfig == nil {
		return
	}
	tr.TLSClientConfig.VerifyConnection = func(cs tls.ConnectionState) error {
		if len(cs.PeerCertificates) == 0 {
			return errors.New("tls: server presented no certificate")
		}
		sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
		return p.Check(host, sum[:])
	}
}

// hardenedClient builds the default TLS 1.3 client.
func hardenedClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS13}
	return &http.Client{
		Timeout:   DefaultTimeout,
		Transport: transport,
	}
}

// BaseURL returns the normalised server URL the client targets.
func (c *Client) BaseURL() string { return c.baseURL.String() }

// validateScheme enforces https for non-loopback hosts, matching the app's
// transport posture (it refuses cleartext in production).
func validateScheme(u *url.URL) error {
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && isLoopback(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("server URL must use https (got %q)", u.Scheme)
}

// isLoopback reports whether host is a local address for which http is tolerated
// (the literal "localhost", or any IP in the loopback ranges 127.0.0.0/8 / ::1).
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// APIError is a structured error decoded from a non-2xx JSON response. It
// exposes the HTTP status so callers can branch on 410 (expired code), 429
// (rate limited), 401 (bad/revoked token), etc.
type APIError struct {
	StatusCode int
	Message    string
	Code       string // top-level {"error": "..."} code (e.g. version_conflict, quota)
	Fields     map[string][]string
	RetryAfter time.Duration
	// Version is the server's current row version on a 409 version_conflict body
	// (Code == "version_conflict"); the caller should re-fetch, merge and retry
	// with this version. Zero when not applicable.
	Version int
	// TwoFactor is true when the login endpoint answered {two_factor:true},
	// meaning the account has a confirmed second factor and the request carried
	// no valid TOTP or recovery code. That body has no message of its own, so
	// without this flag the caller could not tell it from bad credentials.
	TwoFactor bool
}

// Error implements error.
func (e *APIError) Error() string {
	// A gateway error may echo a credential or submitted value.
	return fmt.Sprintf("server error %d", e.StatusCode)
}

// Status returns the HTTP status code, or 0 if err is not an *APIError.
func Status(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}

// request performs an HTTP request, JSON-encoding body (if any) and decoding a
// 2xx JSON response into out (if any). Non-2xx responses become *APIError.
func (c *Client) request(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(buf)
	}

	var bodyBytes []byte
	if reader != nil {
		bodyBytes, _ = io.ReadAll(reader)
	}
	resp, err := c.retriableDo(ctx, func() (*http.Request, error) {
		var r io.Reader
		if bodyBytes != nil {
			r = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.endpoint(path), r)
		if err != nil {
			return nil, err
		}
		c.setHeaders(req, body != nil)
		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, store := out.(*SealedStore); store {
		// Allow the 64 MiB root plus JSON string escaping.
		return readJSON(resp, out, 128<<20)
	}
	return readJSON(resp, out, 8<<20)
}

// retriableDo runs requests built by newReq, retrying with backoff (honouring
// Retry-After) on a rate-limited/overloaded status (429/502/503/504) and on a
// transient transport failure (timeouts, connection resets), so a bursty
// parallel upload rides out a struggling gateway instead of failing the run.
// newReq must produce a fresh request each call so its body can be replayed. It
// returns the first 2xx response with its body still open for the caller to read.
func (c *Client) retriableDo(ctx context.Context, newReq func() (*http.Request, error)) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := newReq()
		if err != nil {
			return nil, err
		}
		// A lost response must not create another upload session or blob.
		single := req.Method == http.MethodPost && (strings.HasSuffix(req.URL.Path, "/upload/init") || strings.HasSuffix(req.URL.Path, "/upload"))
		resp, err := c.httpClient.Do(req)
		if err != nil {
			// Transport-level failure (no HTTP response). Retry a transient one
			// unless the caller's context is already done.
			if !single && attempt < maxRetries && ctx.Err() == nil && isTransientNetErr(err) {
				if werr := sleepBackoff(ctx, &APIError{}, attempt); werr != nil {
					return nil, werr
				}
				continue
			}
			return nil, err
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		apiErr := decodeError(resp)
		resp.Body.Close()
		var ae *APIError
		if single || attempt >= maxRetries || !errors.As(apiErr, &ae) || !retryable(ae.StatusCode) {
			return nil, apiErr
		}
		if werr := sleepBackoff(ctx, ae, attempt); werr != nil {
			return nil, werr
		}
	}
}

// readJSON decodes a bounded 2xx JSON body into out (a no-op when out is nil or
// the body is empty).
func readJSON(resp *http.Response, out any, limit int64) error {
	if out == nil {
		return nil
	}
	data, err := readBounded(resp.Body, limit)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// retryable reports whether a status code is worth retrying after a wait: rate
// limiting plus the gateway/overload statuses a reverse proxy returns when the
// backend is momentarily unavailable.
func retryable(status int) bool {
	switch status {
	case http.StatusTooManyRequests, // 429
		http.StatusBadGateway,         // 502
		http.StatusServiceUnavailable, // 503
		http.StatusGatewayTimeout:     // 504
		return true
	}
	return false
}

// isTransientNetErr reports whether a transport error is worth retrying: request
// timeouts (the server was too slow to answer) and connection-level failures
// (reset/refused/EOF) that a struggling gateway produces under load.
func isTransientNetErr(err error) bool {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return true
	}
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// sleepBackoff waits before the next attempt: the server's Retry-After if given,
// otherwise an exponential delay, both capped and jittered to avoid a thundering
// herd of parallel workers retrying in lockstep. It returns early if ctx ends.
func sleepBackoff(ctx context.Context, e *APIError, attempt int) error {
	delay := e.RetryAfter
	if delay <= 0 {
		delay = retryBaseDelay << attempt
	}
	if delay > retryMaxDelay {
		delay = retryMaxDelay
	}
	// Full jitter over [delay/2, delay]. math/rand is deliberate: this only
	// de-correlates retry timing across workers and is not security-sensitive.
	half := delay / 2
	delay = half + time.Duration(rand.Int63n(int64(half)+1)) //#nosec G404 -- non-crypto jitter

	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// endpoint joins the base URL with a request path.
func (c *Client) endpoint(path string) string { return c.baseURL.String() + path }

// applyAuth sets the headers common to every request: JSON accept, the XHR
// marker (so Laravel answers with JSON, never an HTML redirect), the bearer, and
// a UA carrying the version for server-side diagnostics. It does not set a
// Content-Type, so multipart callers can set their own.
func (c *Client) applyAuth(req *http.Request) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	// A version-less UA to the server: the exact build is client-side metadata
	// that would only help fingerprint the user. (The GitHub update check, which
	// is not the server, still sends the version.)
	req.Header.Set("User-Agent", "ledgerline-cli")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// setHeaders applies the common headers plus a JSON Content-Type when a body is
// present.
func (c *Client) setHeaders(req *http.Request, hasBody bool) {
	c.applyAuth(req)
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
}

// decodeError turns a non-2xx response into an *APIError, best-effort parsing
// Laravel's {message, errors} envelope and the Retry-After header.
func decodeError(resp *http.Response) error {
	apiErr := &APIError{StatusCode: resp.StatusCode}

	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if secs, err := time.ParseDuration(ra + "s"); err == nil {
			apiErr.RetryAfter = secs
		}
	}

	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var envelope struct {
		Message   string              `json:"message"`
		Error     string              `json:"error"`
		Errors    map[string][]string `json:"errors"`
		Version   int                 `json:"version"`
		TwoFactor bool                `json:"two_factor"`
		Status    string              `json:"status"`
	}
	if err := json.Unmarshal(data, &envelope); err == nil {
		apiErr.Message = envelope.Message
		apiErr.Code = envelope.Error
		apiErr.Fields = envelope.Errors
		apiErr.TwoFactor = envelope.TwoFactor
		if apiErr.Code == "" {
			apiErr.Code = envelope.Status // e.g. {"status":"verify-email"}
		}
		apiErr.Version = envelope.Version
	}
	return apiErr
}
