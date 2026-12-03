// Package typesafe is a client for TypeSafe's evaluation API, which answers
// typed questions with Jev, a judgment model that returns numbers rather than
// text. It knows the wire format and the API's limits; the orchestrator
// depends on its own interface over it.
package typesafe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// Endpoint is TypeSafe's API. It is fixed, not configured: the key goes
	// only here, so a configuration file cannot send it anywhere else.
	Endpoint = "https://api.typesafe.ai"
	// EnvAPIKey names the key, resolved from the environment and then the
	// keychain like any secret, without being declared under secrets.
	EnvAPIKey = "TYPESAFE_API_KEY"
	// DefaultModel is a pinned version rather than the moving jev-latest
	// alias, so a plan's staffing does not change under it when TypeSafe
	// releases a model.
	DefaultModel = "jev-1.14.0"
)

// Byte budgets under TypeSafe's context limits of 32k tokens for the state
// with any one question and 64k for the state with every question. They
// assume two bytes a token, well under what JSON and English text average,
// so a request that fits never meets the limit. One that does not fit is an
// error: cutting planning data silently would change the answers.
const (
	MaxQuestionBytes = 64_000
	MaxRequestBytes  = 128_000
)

const (
	defaultAttempts       = 3
	defaultAttemptTimeout = 30 * time.Second
	firstBackoff          = 500 * time.Millisecond
	// maxRetryWait bounds a wait when the caller set no deadline, so a long
	// Retry-After cannot hold planning up.
	maxRetryWait = 30 * time.Second
	// maxResponseBytes is far above any answer to a planning request.
	maxResponseBytes = 4 << 20
)

// Client calls TypeSafe's API with one key.
type Client struct {
	base           string
	key            string
	httpClient     *http.Client
	attempts       int
	attemptTimeout time.Duration
	now            func() time.Time
	sleep          func(context.Context, time.Duration) error
}

// New returns a client for TypeSafe's API.
func New(key string, httpClient *http.Client) (*Client, error) {
	return NewWithBaseURL(key, Endpoint, httpClient)
}

// NewWithBaseURL returns a client for an https base URL; tests pass a TLS
// test server's. Plain http is refused because the key travels in a header.
func NewWithBaseURL(key, base string, httpClient *http.Client) (*Client, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, errors.New(EnvAPIKey + " is not set")
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Host == "" {
		return nil, errors.New("a TypeSafe base URL with a host is required")
	}
	if parsed.Scheme != "https" {
		return nil, fmt.Errorf("TypeSafe base URL must use https, not %q", parsed.Scheme)
	}
	if httpClient == nil {
		return nil, errors.New("http client is required")
	}
	return &Client{
		base: strings.TrimRight(parsed.String(), "/"), key: key, httpClient: httpClient,
		attempts: defaultAttempts, attemptTimeout: defaultAttemptTimeout, now: time.Now, sleep: sleep,
	}, nil
}

// Request is one evaluation: a shared state and named questions about it.
// The names are the caller's; Jev never sees them, and answers come back
// under them.
type Request struct {
	Model     string
	State     any
	Questions map[string]Question
}

// Response holds Jev's answers by question name, the versioned model that
// answered (which differs from an alias sent in the request), and the tokens
// the call was billed for.
type Response struct {
	Model   string
	Answers map[string]Answer
	Usage   Usage
}

// Usage is a call's tokens. TypeSafe bills input tokens only.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
}

// Model is one model the key may use.
type Model struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	ReleaseDate string `json:"release_date"`
}

// Evaluate asks Jev every question of the request in one call.
func (client *Client) Evaluate(ctx context.Context, request Request) (Response, error) {
	response, err := client.evaluate(ctx, request)
	if err != nil {
		// Answers are the server's text too, so every error is redacted, not
		// only the transport's.
		return Response{}, client.redact(err)
	}
	return response, nil
}

func (client *Client) evaluate(ctx context.Context, request Request) (Response, error) {
	body, questions, err := encode(request)
	if err != nil {
		return Response{}, err
	}
	var wire struct {
		Model   string                `json:"model"`
		Answers map[string]wireAnswer `json:"answers"`
		Usage   Usage                 `json:"usage"`
	}
	if err := client.do(ctx, http.MethodPost, "/v1/systemone", body, &wire); err != nil {
		return Response{}, err
	}
	if strings.TrimSpace(wire.Model) == "" {
		return Response{}, errors.New("TypeSafe answered without naming its model")
	}
	response := Response{Model: wire.Model, Usage: wire.Usage, Answers: make(map[string]Answer, len(questions))}
	for name, question := range questions {
		answered, ok := wire.Answers[name]
		if !ok {
			return Response{}, fmt.Errorf("TypeSafe did not answer question %q", name)
		}
		answer, err := answered.answer(question)
		if err != nil {
			return Response{}, fmt.Errorf("TypeSafe answer to %q: %w", name, err)
		}
		response.Answers[name] = answer
	}
	return response, nil
}

// Models lists the models the key may use. It costs nothing, so it is how a
// key is checked.
func (client *Client) Models(ctx context.Context) ([]Model, error) {
	var wire struct {
		Models []Model `json:"models"`
	}
	if err := client.do(ctx, http.MethodGet, "/v1/models", nil, &wire); err != nil {
		return nil, err
	}
	return wire.Models, nil
}

// encode checks a request against the API's limits and the byte budgets and
// returns its body, with its questions as values, which is how answers are
// checked against them.
func encode(request Request) ([]byte, map[string]Question, error) {
	if strings.TrimSpace(request.Model) == "" {
		return nil, nil, errors.New("a TypeSafe request needs a model")
	}
	if len(request.Questions) == 0 {
		return nil, nil, errors.New("a TypeSafe request needs a question")
	}
	if request.State == nil {
		return nil, nil, errors.New("a TypeSafe request needs a state")
	}
	state, err := json.Marshal(request.State)
	if err != nil {
		return nil, nil, fmt.Errorf("encode state: %w", err)
	}
	encodedQuestions := make(map[string]json.RawMessage, len(request.Questions))
	questions := make(map[string]Question, len(request.Questions))
	total := len(state)
	for name, given := range request.Questions {
		if strings.TrimSpace(name) == "" {
			return nil, nil, errors.New("every TypeSafe question needs a name")
		}
		question, err := concrete(given)
		if err != nil {
			return nil, nil, fmt.Errorf("question %q: %w", name, err)
		}
		if err := question.check(); err != nil {
			return nil, nil, fmt.Errorf("question %q: %w", name, err)
		}
		encoded, err := json.Marshal(question)
		if err != nil {
			return nil, nil, fmt.Errorf("encode question %q: %w", name, err)
		}
		if size := len(state) + len(encoded); size > MaxQuestionBytes {
			return nil, nil, fmt.Errorf("question %q with the state is %d bytes, over the %d-byte budget for one question", name, size, MaxQuestionBytes)
		}
		encodedQuestions[name], questions[name] = encoded, question
		total += len(encoded)
	}
	if total > MaxRequestBytes {
		return nil, nil, fmt.Errorf("the request is %d bytes, over the %d-byte budget for one request", total, MaxRequestBytes)
	}
	encodedBody, err := json.Marshal(struct {
		Model     string                     `json:"model"`
		State     json.RawMessage            `json:"state"`
		Questions map[string]json.RawMessage `json:"questions"`
	}{request.Model, state, encodedQuestions})
	if err != nil {
		return nil, nil, fmt.Errorf("encode request: %w", err)
	}
	return encodedBody, questions, nil
}

// ErrUnauthorized matches an APIError for a key TypeSafe rejected.
var ErrUnauthorized = errors.New("TypeSafe rejected the API key")

// APIError is an answer of TypeSafe's other than success.
type APIError struct {
	Status int
	// Message is what TypeSafe said, when it said something readable: a
	// validation error's fields and problems, or an error's message and code.
	Message string
	// RetryAfter is how long TypeSafe asked the caller to wait, if it did.
	RetryAfter time.Duration
}

func (failure *APIError) Error() string {
	text := fmt.Sprintf("TypeSafe returned HTTP %d", failure.Status)
	if failure.Status == http.StatusUnauthorized {
		text = "TypeSafe rejected the API key (HTTP 401)"
	}
	if failure.Message != "" {
		text += ": " + failure.Message
	}
	return text
}

func (failure *APIError) Is(target error) bool {
	return target == ErrUnauthorized && failure.Status == http.StatusUnauthorized
}

// retryable says whether a status is worth asking again: rate limits, 529
// (overloaded), and server errors. Anything else would fail the same way.
func retryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

func (client *Client) do(ctx context.Context, method, path string, body []byte, target any) error {
	for attempt := 1; ; attempt++ {
		status, header, contents, err := client.attempt(ctx, method, path, body)
		if err != nil {
			return client.redact(err)
		}
		if status >= 200 && status < 300 {
			if err := json.Unmarshal(contents, target); err != nil {
				return fmt.Errorf("decode TypeSafe response: %w", err)
			}
			return nil
		}
		failure := &APIError{Status: status, Message: message(contents), RetryAfter: retryAfter(header.Get("Retry-After"), client.now())}
		if !retryable(status) || attempt >= client.attempts {
			return client.redact(failure)
		}
		wait := failure.RetryAfter
		if wait == 0 {
			wait = firstBackoff << (attempt - 1)
		}
		// A wait the caller's deadline cannot cover would end in a cancelled
		// context; failing now leaves the planner that time for its fallback.
		if deadline, ok := ctx.Deadline(); (ok && client.now().Add(wait).After(deadline)) || wait > maxRetryWait {
			return client.redact(failure)
		}
		if err := client.sleep(ctx, wait); err != nil {
			return fmt.Errorf("wait to retry TypeSafe: %w", err)
		}
	}
}

func (client *Client) attempt(ctx context.Context, method, path string, body []byte) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, client.attemptTimeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, client.base+path, reader)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("build TypeSafe request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+client.key)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Inkuna/1")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.httpClient.Do(request)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("call TypeSafe: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	contents, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("read TypeSafe response: %w", err)
	}
	return response.StatusCode, response.Header, contents, nil
}

// redact keeps the key out of an error even if a server or proxy echoed it.
func (client *Client) redact(err error) error {
	if !strings.Contains(err.Error(), client.key) {
		return err
	}
	return redacted{err: err, text: strings.ReplaceAll(err.Error(), client.key, "[redacted]")}
}

type redacted struct {
	err  error
	text string
}

func (failure redacted) Error() string { return failure.text }
func (failure redacted) Unwrap() error { return failure.err }

// message reads what an error body says. TypeSafe documents only the 422
// shape, a detail list of fields and problems; the others are read the same
// common ways, and an unreadable body is shown short.
func message(contents []byte) string {
	var body struct {
		Detail  json.RawMessage `json:"detail"`
		Message string          `json:"message"`
		Code    string          `json:"code"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(contents, &body) != nil {
		return shorten(strings.TrimSpace(string(contents)))
	}
	var problems []struct {
		Loc []any  `json:"loc"`
		Msg string `json:"msg"`
	}
	var text string
	if json.Unmarshal(body.Detail, &problems) == nil && len(problems) > 0 {
		parts := make([]string, 0, len(problems))
		for _, problem := range problems {
			location := make([]string, 0, len(problem.Loc))
			for _, part := range problem.Loc {
				location = append(location, fmt.Sprint(part))
			}
			parts = append(parts, strings.Join(location, ".")+": "+problem.Msg)
		}
		return shorten(strings.Join(parts, "; "))
	}
	if json.Unmarshal(body.Detail, &text) == nil && text != "" {
		return shorten(text)
	}
	var nested struct {
		Message string `json:"message"`
		Code    string `json:"code"`
		Type    string `json:"type"`
	}
	if json.Unmarshal(body.Error, &text) == nil && text != "" {
		body.Message = text
	} else if json.Unmarshal(body.Error, &nested) == nil {
		body.Message = firstOf(body.Message, nested.Message)
		body.Code = firstOf(body.Code, nested.Code, nested.Type)
	}
	switch {
	case body.Message != "" && body.Code != "":
		return shorten(body.Message + " (" + body.Code + ")")
	case body.Message != "" || body.Code != "":
		return shorten(body.Message + body.Code)
	}
	return shorten(strings.TrimSpace(string(contents)))
}

func firstOf(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func shorten(text string) string {
	const limit = 300
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "…"
}

// retryAfter reads a Retry-After header: seconds, or an HTTP date.
func retryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.Sub(now)
	}
	return 0
}

func sleep(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
