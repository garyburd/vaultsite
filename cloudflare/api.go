package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const apiURL = "https://api.cloudflare.com/client/v4"

// api calls Cloudflare's API for one account.
type api struct {
	url     string
	account string
	token   string
	client  *http.Client
	// wait pauses before a retry.
	wait func(context.Context, time.Duration) error
}

func newAPI(url, account, token string) *api {
	// Uploads can be slow, so limit only the wait for a response to them.
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 2 * time.Minute
	return &api{
		url:     url,
		account: account,
		token:   token,
		client:  &http.Client{Transport: transport},
		wait: func(ctx context.Context, d time.Duration) error {
			select {
			case <-time.After(d):
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
}

// apiError is an error response.
type apiError struct {
	status int
	errors []apiMessage
}

type apiMessage struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	// Chain holds the causes of the message.
	Chain []apiMessage `json:"error_chain"`
}

func (m apiMessage) String() string {
	s := fmt.Sprintf("%s (code %d)", m.Message, m.Code)
	for _, c := range m.Chain {
		s += ": " + c.String()
	}
	return s
}

func (e *apiError) Error() string {
	var parts []string
	for _, m := range e.errors {
		parts = append(parts, m.String())
	}
	if len(parts) == 0 {
		parts = append(parts, http.StatusText(e.status))
	}
	return fmt.Sprintf("Cloudflare API: %s (HTTP status %d)", strings.Join(parts, "; "), e.status)
}

// needs adds the permission that a request needs to err if Cloudflare refused
// the request. err may be nil.
func needs(err error, permission string) error {
	if hasStatus(err, http.StatusForbidden) {
		return fmt.Errorf("%w; check that the API token has %s", err, permission)
	}
	return err
}

// hasStatus reports whether err is a response with an HTTP status.
func hasStatus(err error, status int) bool {
	e, ok := errors.AsType[*apiError](err)
	return ok && e.status == status
}

// request is an API request. The body is kept for retries.
type request struct {
	method string
	// path follows the API's URL. "{account}" stands for the account ID.
	path        string
	contentType string
	body        []byte
	// token overrides the API token.
	token string
}

// maxAttempts is the most times do sends a request.
const maxAttempts = 5

// do sends req and decodes the result into out, which may be nil. It retries
// requests that fail in ways that may not last.
func (a *api) do(ctx context.Context, req request, out any) error {
	for attempt := 1; ; attempt++ {
		err := a.try(ctx, req, out)
		if err == nil || ctx.Err() != nil || attempt == maxAttempts || !temporary(err) {
			return err
		}
		if err := a.wait(ctx, time.Second<<(attempt-1)); err != nil {
			return err
		}
	}
}

// permanentError marks a local request or response-decoding failure that
// retrying will not fix.
type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

func temporary(err error) bool {
	if _, ok := errors.AsType[permanentError](err); ok {
		return false
	}
	e, ok := errors.AsType[*apiError](err)
	// An error without a response came from the network.
	return !ok || e.status == http.StatusTooManyRequests || e.status >= 500
}

func (a *api) try(ctx context.Context, req request, out any) error {
	r, err := http.NewRequestWithContext(ctx, req.method, a.url+strings.Replace(req.path, "{account}", a.account, 1), bytes.NewReader(req.body))
	if err != nil {
		return permanentError{err}
	}
	token := a.token
	if req.token != "" {
		token = req.token
	}
	r.Header.Set("Authorization", "Bearer "+token)
	if req.contentType != "" {
		r.Header.Set("Content-Type", req.contentType)
	}
	resp, err := a.client.Do(r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	var envelope struct {
		Success bool            `json:"success"`
		Errors  []apiMessage    `json:"errors"`
		Result  json.RawMessage `json:"result"`
	}
	// Proxies may send errors that are not JSON; the status describes those.
	decodeErr := json.Unmarshal(data, &envelope)
	if resp.StatusCode >= 300 || decodeErr == nil && !envelope.Success {
		return &apiError{status: resp.StatusCode, errors: envelope.Errors}
	}
	if decodeErr == nil && out != nil && len(envelope.Result) > 0 {
		decodeErr = json.Unmarshal(envelope.Result, out)
	}
	if decodeErr != nil {
		return permanentError{fmt.Errorf("Cloudflare API: reading the response to %s %s: %w", req.method, req.path, decodeErr)}
	}
	return nil
}

// sendJSON sends body, which may be nil, as JSON.
func (a *api) sendJSON(ctx context.Context, method, path string, body, out any) error {
	req := request{method: method, path: path}
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		req.body, req.contentType = data, "application/json"
	}
	return a.do(ctx, req, out)
}

// tokenID checks the API token and returns its ID.
func (a *api) tokenID(ctx context.Context) (string, error) {
	var token struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	err := a.sendJSON(ctx, "GET", "/user/tokens/verify", nil, &token)
	if hasStatus(err, http.StatusBadRequest) {
		// Cloudflare did not recognize a token.
		return "", fmt.Errorf("%w; copy the whole token, without quotes or spaces", err)
	}
	if err != nil && !temporary(err) {
		// The token may belong to the account instead of a user.
		err = a.sendJSON(ctx, "GET", "/accounts/{account}/tokens/verify", nil, &token)
	}
	switch {
	case err != nil:
		return "", err
	case token.Status != "active":
		return "", fmt.Errorf("the API token is %s", token.Status)
	case token.ID == "":
		return "", errors.New("Cloudflare did not return the API token's ID")
	}
	return token.ID, nil
}
