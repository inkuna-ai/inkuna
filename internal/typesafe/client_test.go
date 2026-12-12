package typesafe

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testKey = "ts-secret-key-0123456789"

// fakeAPI is a TLS server answering every request with handler, and the
// client that trusts it.
func fakeAPI(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	client, err := NewWithBaseURL(testKey, server.URL, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	// Retries wait no time in tests; the waits asked for are recorded.
	client.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return client
}

func staffingRequest() Request {
	return Request{
		Model: DefaultModel,
		State: map[string]any{"task": "Fix the login redirect", "kind": "bugfix"},
		Questions: map[string]Question{
			"agent": Choice{
				Instructions: map[string]any{"question": "Which agent should implement this stage?"},
				Options:      []Option{{Name: "implementer", Description: "Writes code"}, {Name: "reviewer", Description: map[string]any{"what": "Reads diffs"}}, {Name: "docs"}},
			},
			"complexity": Score{Instructions: "How complex is the stage?", Levels: []any{"trivial", "moderate", "hard"}},
			"skill":      Noul{Instructions: "Does the stage need the sqlite-migrations skill?", True: "it changes the schema", False: nil},
			"plain":      Noul{Instructions: "Is the task a bug fix?"},
		},
	}
}

func TestEvaluateSendsTypedQuestionsAndDecodesAnswers(t *testing.T) {
	var body map[string]json.RawMessage
	client := fakeAPI(t, func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/systemone" {
			t.Errorf("request %s %s", request.Method, request.URL.Path)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer "+testKey {
			t.Errorf("Authorization = %q", got)
		}
		if got := request.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		contents, _ := io.ReadAll(request.Body)
		if err := json.Unmarshal(contents, &body); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(writer, `{"model":"jev-1.14.0","usage":{"input_tokens":357,"output_tokens":38},"answers":{
			"agent":{"type":"choice","choice":"implementer","confidence":0.88,"probabilities":{"implementer":0.91,"reviewer":0.05,"docs":0.04}},
			"complexity":{"type":"score","score":1.4,"confidence":0.7,"legend":{"0":"trivial","1":"moderate","2":"hard"},"probabilities":{"0":0.1,"1":0.4,"2":0.5}},
			"skill":{"type":"noul","noul":0.12},
			"plain":{"type":"noul","noul":0.97}}}`)
	})
	response, err := client.Evaluate(context.Background(), staffingRequest())
	if err != nil {
		t.Fatal(err)
	}

	var model string
	_ = json.Unmarshal(body["model"], &model)
	if model != DefaultModel {
		t.Errorf("model sent = %q", model)
	}
	if got := string(body["state"]); got != `{"kind":"bugfix","task":"Fix the login redirect"}` {
		t.Errorf("state = %s", got)
	}
	var questions map[string]json.RawMessage
	_ = json.Unmarshal(body["questions"], &questions)
	for name, want := range map[string]string{
		// Options keep the caller's order; a nil description is sent as null.
		"agent":      `{"type":"choice","instructions":{"question":"Which agent should implement this stage?"},"criteria":{"implementer":"Writes code","reviewer":{"what":"Reads diffs"},"docs":null}}`,
		"complexity": `{"type":"score","instructions":"How complex is the stage?","criteria":["trivial","moderate","hard"]}`,
		"skill":      `{"type":"noul","instructions":"Does the stage need the sqlite-migrations skill?","criteria":{"true":"it changes the schema","false":null}}`,
		"plain":      `{"type":"noul","instructions":"Is the task a bug fix?"}`,
	} {
		if got := string(questions[name]); got != want {
			t.Errorf("question %s:\n got %s\nwant %s", name, got, want)
		}
	}

	if response.Model != "jev-1.14.0" || response.Usage != (Usage{InputTokens: 357, OutputTokens: 38}) {
		t.Errorf("model %q usage %+v", response.Model, response.Usage)
	}
	if agent := response.Answers["agent"]; agent.Type != TypeChoice || agent.Choice != "implementer" || agent.Confidence != 0.88 || agent.Probabilities["reviewer"] != 0.05 {
		t.Errorf("agent answer %+v", agent)
	}
	if complexity := response.Answers["complexity"]; complexity.Type != TypeScore || complexity.Score != 1.4 || complexity.Confidence != 0.7 || complexity.Probabilities["2"] != 0.5 {
		t.Errorf("complexity answer %+v", complexity)
	}
	if skill := response.Answers["skill"]; skill.Type != TypeNoul || skill.Noul != 0.12 || skill.Confidence != 0 {
		t.Errorf("skill answer %+v", skill)
	}
}

// An answer Go cannot trust is an error, never a zero value read as an
// answer.
func TestEvaluateRejectsAnswersThatDoNotFitTheQuestion(t *testing.T) {
	for name, answers := range map[string]string{
		"missing answer":     `{"agent":{"type":"choice","choice":"implementer","confidence":0.9}}`,
		"wrong type":         `{"agent":{"type":"score","score":1,"confidence":0.9}}`,
		"unknown option":     `{"agent":{"type":"choice","choice":"orchestrator","confidence":0.9}}`,
		"missing confidence": `{"agent":{"type":"choice","choice":"implementer"}}`,
		"bad confidence":     `{"agent":{"type":"choice","choice":"implementer","confidence":1.5}}`,
		"bad probability":    `{"agent":{"type":"choice","choice":"implementer","confidence":0.9,"probabilities":{"implementer":1.2,"reviewer":-0.2}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			client := fakeAPI(t, func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(writer, `{"model":"jev-1.14.0","usage":{"input_tokens":1,"output_tokens":1},"answers":`+answers+`}`)
			})
			request := Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"agent": Choice{Options: []Option{{Name: "implementer"}, {Name: "reviewer"}}}, "fix": Noul{}}}
			if name != "missing answer" {
				delete(request.Questions, "fix")
			}
			if _, err := client.Evaluate(context.Background(), request); err == nil {
				t.Fatal("answer accepted")
			}
		})
	}
	for name, answer := range map[string]string{
		"score above the levels": `{"type":"score","score":3,"confidence":0.9}`,
		"noul above one":         `{"type":"noul","noul":1.2}`,
	} {
		t.Run(name, func(t *testing.T) {
			client := fakeAPI(t, func(writer http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(writer, `{"model":"jev-1.14.0","usage":{"input_tokens":1,"output_tokens":1},"answers":{"q":`+answer+`}}`)
			})
			question := Question(Noul{})
			if strings.Contains(name, "score") {
				question = Score{Levels: []any{"a", "b", "c"}}
			}
			if _, err := client.Evaluate(context.Background(), Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": question}}); err == nil {
				t.Fatal("answer accepted")
			}
		})
	}
}

func TestEvaluateChecksLimitsBeforeSending(t *testing.T) {
	var calls atomic.Int32
	client := fakeAPI(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	options := func(count int) []Option {
		values := make([]Option, count)
		for index := range values {
			values[index] = Option{Name: strings.Repeat("a", index+1)}
		}
		return values
	}
	big := strings.Repeat("x", MaxQuestionBytes)
	for name, test := range map[string]struct {
		request Request
		want    string
	}{
		"no model":         {Request{State: "s", Questions: map[string]Question{"q": Noul{}}}, "needs a model"},
		"no question":      {Request{Model: DefaultModel, State: "s"}, "needs a question"},
		"no state":         {Request{Model: DefaultModel, Questions: map[string]Question{"q": Noul{}}}, "needs a state"},
		"nil question":     {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": nil}}, "no question was given"},
		"nil pointer":      {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": (*Choice)(nil)}}, "no question was given"},
		"pointer limits":   {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": &Score{Levels: []any{"only"}}}}, "2 to 10 levels"},
		"no options":       {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": Choice{}}}, "1 to 255 options"},
		"256 options":      {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": Choice{Options: options(256)}}}, "not 256"},
		"duplicate option": {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": Choice{Options: []Option{{Name: "a"}, {Name: "a"}}}}}, "offered twice"},
		"one level":        {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": Score{Levels: []any{"only"}}}}, "2 to 10 levels"},
		"eleven levels":    {Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": Score{Levels: make([]any, 11)}}}, "not 11"},
		"oversized question": {
			Request{Model: DefaultModel, State: big, Questions: map[string]Question{"q": Noul{}}}, "budget for one question",
		},
		"oversized request": {
			Request{Model: DefaultModel, State: "s", Questions: map[string]Question{
				"a": Noul{Instructions: big[:MaxQuestionBytes/2]}, "b": Noul{Instructions: big[:MaxQuestionBytes/2]},
				"c": Noul{Instructions: big[:MaxQuestionBytes/2]}, "d": Noul{Instructions: big[:MaxQuestionBytes/2]},
				"e": Noul{Instructions: big[:MaxQuestionBytes/2]},
			}}, "budget for one request",
		},
	} {
		if _, err := client.Evaluate(context.Background(), test.request); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", name, err, test.want)
		}
	}
	if _, err := client.Evaluate(context.Background(), Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": Choice{Options: options(255)}}}); err == nil {
		t.Error("an empty fake answer was accepted")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("%d requests reached the API; only the one within the limits should", got)
	}
}

func TestErrorsAreReadAndNotRetriedUnlessTransient(t *testing.T) {
	for _, test := range []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusUnauthorized, `{"detail":"Invalid API key"}`, "TypeSafe rejected the API key (HTTP 401): Invalid API key"},
		{http.StatusUnprocessableEntity, `{"detail":[{"loc":["body","questions","q","criteria"],"msg":"List should have at most 10 items","type":"too_long"}]}`, "TypeSafe returned HTTP 422: body.questions.q.criteria: List should have at most 10 items"},
		{http.StatusBadRequest, `{"error":{"code":"max_tokens_exceeded","message":"Request is too long"}}`, "TypeSafe returned HTTP 400: Request is too long (max_tokens_exceeded)"},
		{http.StatusRequestEntityTooLarge, `payload too large`, "TypeSafe returned HTTP 413: payload too large"},
	} {
		var calls atomic.Int32
		client := fakeAPI(t, func(writer http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			writer.WriteHeader(test.status)
			_, _ = io.WriteString(writer, test.body)
		})
		_, err := client.Models(context.Background())
		if err == nil || err.Error() != test.want {
			t.Errorf("HTTP %d: error %v, want %q", test.status, err, test.want)
		}
		var failure *APIError
		if !errors.As(err, &failure) || failure.Status != test.status {
			t.Errorf("HTTP %d: not an APIError: %v", test.status, err)
		}
		if got := errors.Is(err, ErrUnauthorized); got != (test.status == http.StatusUnauthorized) {
			t.Errorf("HTTP %d: errors.Is(ErrUnauthorized) = %v", test.status, got)
		}
		if calls.Load() != 1 {
			t.Errorf("HTTP %d was asked %d times", test.status, calls.Load())
		}
	}
}

func TestTransientErrorsAreRetriedWithinBounds(t *testing.T) {
	t.Run("429 honours Retry-After", func(t *testing.T) {
		var calls atomic.Int32
		client := fakeAPI(t, func(writer http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				writer.Header().Set("Retry-After", "2")
				writer.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = io.WriteString(writer, `{"models":[{"name":"jev-latest","description":"General-purpose system one model.","release_date":"2026-09-15"}]}`)
		})
		var waits []time.Duration
		client.sleep = func(_ context.Context, wait time.Duration) error { waits = append(waits, wait); return nil }
		models, err := client.Models(context.Background())
		if err != nil || len(models) != 1 || models[0].Name != "jev-latest" || models[0].ReleaseDate != "2026-09-15" {
			t.Fatalf("models %+v, %v", models, err)
		}
		if len(waits) != 1 || waits[0] != 2*time.Second {
			t.Errorf("waits %v, want [2s]", waits)
		}
	})
	t.Run("529 and 5xx back off, then give up", func(t *testing.T) {
		var calls atomic.Int32
		client := fakeAPI(t, func(writer http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) == 1 {
				writer.WriteHeader(529)
				return
			}
			writer.WriteHeader(http.StatusBadGateway)
		})
		var waits []time.Duration
		client.sleep = func(_ context.Context, wait time.Duration) error { waits = append(waits, wait); return nil }
		_, err := client.Models(context.Background())
		var failure *APIError
		if !errors.As(err, &failure) || failure.Status != http.StatusBadGateway {
			t.Fatalf("error %v", err)
		}
		if calls.Load() != defaultAttempts || len(waits) != defaultAttempts-1 || waits[0] != firstBackoff || waits[1] != 2*firstBackoff {
			t.Errorf("%d calls, waits %v", calls.Load(), waits)
		}
	})
	t.Run("a wait past the deadline is not taken", func(t *testing.T) {
		var calls atomic.Int32
		client := fakeAPI(t, func(writer http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			writer.Header().Set("Retry-After", "60")
			writer.WriteHeader(http.StatusTooManyRequests)
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := client.Models(ctx)
		var failure *APIError
		if !errors.As(err, &failure) || failure.Status != http.StatusTooManyRequests || failure.RetryAfter != time.Minute || calls.Load() != 1 {
			t.Errorf("%d calls, error %v", calls.Load(), err)
		}
	})
}

func TestEachAttemptHasATimeoutAndCancellationStops(t *testing.T) {
	// The server never answers while the test runs. Had it answered when
	// the client gave up, its empty success could reach the client before
	// the client saw its own deadline, which then failed to decode it.
	release := make(chan struct{})
	client := fakeAPI(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	client.attemptTimeout = 50 * time.Millisecond
	if _, err := client.Models(context.Background()); err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timed-out attempt: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client.attemptTimeout = time.Minute
	if _, err := client.Models(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled call: %v", err)
	}
}

func TestBaseURLMustBeHTTPS(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	if _, err := NewWithBaseURL(testKey, server.URL, server.Client()); err == nil || !strings.Contains(err.Error(), "https") {
		t.Errorf("http base URL accepted: %v", err)
	}
	if _, err := New(" ", http.DefaultClient); err == nil || !strings.Contains(err.Error(), EnvAPIKey) {
		t.Errorf("empty key accepted: %v", err)
	}
	client, err := New(testKey, http.DefaultClient)
	if err != nil || client.base != Endpoint {
		t.Errorf("default client: %+v, %v", client, err)
	}
}

// The key never appears in an error, even when the server echoes it.
func TestTheKeyNeverAppearsInErrors(t *testing.T) {
	client := fakeAPI(t, func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(writer, `{"detail":"bad credentials: `+request.Header.Get("Authorization")+`"}`)
	})
	_, err := client.Models(context.Background())
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Fatalf("error leaks the key: %v", err)
	}
	if !errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("redacted error lost its meaning: %v", err)
	}
	unreachable, err := NewWithBaseURL(testKey, "https://127.0.0.1:1", http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unreachable.Models(context.Background()); err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("transport error: %v", err)
	}
}

func TestRetryAfterReadsSecondsAndDates(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	for value, want := range map[string]time.Duration{
		"":                              0,
		"3":                             3 * time.Second,
		"-1":                            0,
		"soon":                          0,
		"Wed, 02 Dec 2026 12:00:10 GMT": 10 * time.Second,
		"Wed, 02 Dec 2026 11:59:00 GMT": 0,
	} {
		if got := retryAfter(value, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", value, got, want)
		}
	}
}

// A pointer to a question is a Question too; its answer is checked like the
// value's, never passed through unchecked.
func TestPointerQuestionsAreAskedAndCheckedLikeValues(t *testing.T) {
	answers := `{"choice":{"type":"choice","choice":"implementer","confidence":0.9},"score":{"type":"score","score":1,"confidence":0.8},"noul":{"type":"noul","noul":0.4}}`
	client := fakeAPI(t, func(writer http.ResponseWriter, request *http.Request) {
		contents, _ := io.ReadAll(request.Body)
		if !strings.Contains(string(contents), `"choice":{"type":"choice"`) {
			t.Errorf("pointer question sent as %s", contents)
		}
		_, _ = io.WriteString(writer, `{"model":"jev-1.14.0","usage":{"input_tokens":1,"output_tokens":0},"answers":`+answers+`}`)
	})
	request := Request{Model: DefaultModel, State: "s", Questions: map[string]Question{
		"choice": &Choice{Options: []Option{{Name: "implementer"}}},
		"score":  &Score{Levels: []any{"low", "high"}},
		"noul":   &Noul{},
	}}
	response, err := client.Evaluate(context.Background(), request)
	if err != nil || response.Answers["choice"].Choice != "implementer" || response.Answers["score"].Score != 1 || response.Answers["noul"].Noul != 0.4 {
		t.Fatalf("response %+v, %v", response, err)
	}
	answers = `{"choice":{"type":"choice","choice":"someone else","confidence":0.9},"score":{"type":"score","score":1,"confidence":0.8},"noul":{"type":"noul","noul":0.4}}`
	if _, err := client.Evaluate(context.Background(), request); err == nil || !strings.Contains(err.Error(), "not one of the options") {
		t.Errorf("an unknown option for a pointer question: %v", err)
	}
}

// An invalid answer that echoes the key is an error without the key.
func TestAnswerErrorsAreRedacted(t *testing.T) {
	client := fakeAPI(t, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, `{"model":"jev-1.14.0","usage":{"input_tokens":1,"output_tokens":0},"answers":{"q":{"type":"choice","choice":"`+testKey+`","confidence":0.9}}}`)
	})
	_, err := client.Evaluate(context.Background(), Request{Model: DefaultModel, State: "s", Questions: map[string]Question{"q": Choice{Options: []Option{{Name: "a"}}}}})
	if err == nil || strings.Contains(err.Error(), testKey) || !strings.Contains(err.Error(), "[redacted]") {
		t.Errorf("error %v", err)
	}
}
