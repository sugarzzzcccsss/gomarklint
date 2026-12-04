package rule_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shinagawa-web/gomarklint/v3/internal/preprocess"
	"github.com/shinagawa-web/gomarklint/v3/internal/rule"
)

func setupTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			w.WriteHeader(http.StatusOK)
		case "/fail":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
}

// Helper function to convert markdown string to lines and offset
func toLines(markdown string) ([]string, int) {
	return strings.Split(markdown, "\n"), 0
}

func TestCheckExternalLinks_BasicSuccessFailure(t *testing.T) {
	ts := setupTestServer(t)

	markdown := `[ok](https://example.com/ok)
[fail](https://example.com/fail)
`

	file := "mock.md"
	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks(file, preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 1 {
		t.Fatalf("expected 1 error, got %d", len(results))
	}

	got := results[0]
	if !strings.Contains(got.Message, "https://example.com/fail") {
		t.Errorf("unexpected error message: %s", got.Message)
	}
	if got.Line != 2 {
		t.Errorf("expected line number 2, got %d", got.Line)
	}
	if got.File != file {
		t.Errorf("expected file '%s', got %s", file, got.File)
	}
}

func TestCheckExternalLinks_SkipPattern(t *testing.T) {
	var mu sync.Mutex
	var requestedHosts []string
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestedHosts = append(requestedHosts, r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))

	markdown := `
[skip this](http://localhost/skip)
[check this](https://example.com/404)
`
	skip := []*regexp.Regexp{
		regexp.MustCompile(`localhost`),
	}

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, skip, 2, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 1 {
		t.Fatalf("expected 1 error (only non-localhost link should be checked), got %d", len(results))
	}
	if !strings.Contains(results[0].Message, "example.com") {
		t.Errorf("expected error for example.com link, got: %v", results[0])
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requestedHosts) != 1 || requestedHosts[0] != "example.com" {
		t.Errorf("expected only example.com to be requested, got %v", requestedHosts)
	}
}

func TestCheckExternalLinks_IgnoreCodeBlocks(t *testing.T) {
	ts := setupTestServer(t)

	markdown := "```\n[code link](https://example.com/in-code)\n```\n[real link](https://example.com/fail)\n"

	skip := []*regexp.Regexp{}

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, skip, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())
	if len(results) != 1 {
		t.Fatalf("expected 1 error (code block link should be ignored), got %d", len(results))
	}
	if !strings.Contains(results[0].Message, "/fail") {
		t.Errorf("expected error for real link, got: %v", results[0])
	}
	if results[0].Line != 4 {
		t.Errorf("expected line 4 for real link, got: %d", results[0].Line)
	}
}

func TestCheckExternalLinks_ParallelCheck(t *testing.T) {
	ts := setupTestServer(t)

	// Create markdown with multiple failing links with different URLs
	// to avoid deduplication in parser
	markdown := `Line 1 [link1](https://example.com/fail1)
Line 2 OK text
Line 3 [link3](https://example.com/fail3)
Line 4 OK text
Line 5 [link5](https://example.com/fail5)
Line 6 [link6](https://example.com/fail6)
Line 7 OK text
Line 8 [link8](https://example.com/fail8)
`

	skip := []*regexp.Regexp{}
	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, skip, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 5 {
		t.Fatalf("expected 5 errors, got %d", len(results))
	}

	// Verify all expected lines have errors (order doesn't matter)
	expectedLines := map[int]bool{1: true, 3: true, 5: true, 6: true, 8: true}
	for _, result := range results {
		if !expectedLines[result.Line] {
			t.Errorf("unexpected error at line %d", result.Line)
		}
		delete(expectedLines, result.Line)
	}
	if len(expectedLines) > 0 {
		t.Errorf("missing errors at lines: %v", expectedLines)
	}
}

func TestCheckExternalLinks_Deduplication(t *testing.T) {
	requestCount := 0
	customTs := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.WriteHeader(http.StatusNotFound)
	}))

	urlCache := &sync.Map{}
	markdown := "[link](https://example.com/fail)"
	lines, offset := toLines(markdown)

	// First call - should trigger HTTP request
	_, _ = rule.CheckExternalLinks("file1.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, urlCache, 0, 0, customTs.Client())
	// Second call - should use cache
	_, _ = rule.CheckExternalLinks("file2.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, urlCache, 0, 0, customTs.Client())

	if requestCount != 1 {
		t.Errorf("expected only 1 HTTP request due to caching, but got %d", requestCount)
	}
}

func TestCheckExternalLinks_MultipleOccurrences(t *testing.T) {
	ts := setupTestServer(t)

	markdown := "[fail](https://example.com/fail)\n[fail again](https://example.com/fail)"

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	// Should report errors for each occurrence
	if len(results) != 2 {
		t.Fatalf("expected 2 errors for repeated link, got %d", len(results))
	}
	// Verify both lines have errors (order may vary due to parallel processing)
	expectedLines := map[int]bool{1: true, 2: true}
	for _, res := range results {
		if !expectedLines[res.Line] {
			t.Errorf("unexpected error on line %d", res.Line)
		}
		delete(expectedLines, res.Line)
	}
	if len(expectedLines) > 0 {
		t.Errorf("missing errors at lines: %v", expectedLines)
	}
}

func TestCheckExternalLinks_AllLinksSucceed(t *testing.T) {
	ts := setupTestServer(t)

	markdown := `[link1](https://example.com/ok)
[link2](https://example.com/ok)
[link3](https://example.com/ok)`

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 0 {
		t.Errorf("expected 0 errors for all successful links, got %d", len(results))
	}
}

func TestCheckExternalLinks_HTTPStatusBoundary(t *testing.T) {
	boundaryTs := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/399":
			w.WriteHeader(399)
		case "/400":
			w.WriteHeader(400)
		}
	}))

	markdown := "[success](https://example.com/399)\n[fail](https://example.com/400)"
	fileName := "boundary.md"

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks(fileName, preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, boundaryTs.Client())

	if len(results) != 1 {
		t.Fatalf("expected 1 error (only 400), got %d", len(results))
	}

	got := results[0]
	if got.Line != 2 {
		t.Errorf("expected error at line 2 (400 status), got line %d", got.Line)
	}
	if got.File != fileName {
		t.Errorf("expected file %q, got %q", fileName, got.File)
	}
	if !strings.Contains(got.Message, "https://example.com/400") {
		t.Errorf("message %q does not contain URL %q", got.Message, "https://example.com/400")
	}
}

func TestCheckExternalLinks_MultipleSkipPatterns(t *testing.T) {
	var mu sync.Mutex
	var requestedHosts []string
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestedHosts = append(requestedHosts, r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))

	markdown := `
[localhost](http://localhost/skip)
[example](http://example.com/skip)
[test](http://test.internal/skip)
[check](https://check.test/404)
`
	fileName := "skip.md"
	skip := []*regexp.Regexp{
		regexp.MustCompile(`localhost`),
		regexp.MustCompile(`example\.com`),
		regexp.MustCompile(`\.internal`),
	}

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks(fileName, preprocess.Scan(lines), offset, skip, 2, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 1 {
		t.Fatalf("expected 1 error (only check.test), got %d", len(results))
	}

	got := results[0]
	if got.Line != 5 {
		t.Errorf("expected error at line 5 (check.test), got line %d", got.Line)
	}
	if got.File != fileName {
		t.Errorf("expected file %q, got %q", fileName, got.File)
	}
	if !strings.Contains(got.Message, "check.test") {
		t.Errorf("message %q does not contain 'check.test'", got.Message)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requestedHosts) != 1 || requestedHosts[0] != "check.test" {
		t.Errorf("expected only check.test to be requested, got %v", requestedHosts)
	}
}

func TestCheckExternalLinks_NetworkError(t *testing.T) {
	// Use an invalid/unreachable URL that will cause network error
	markdown := "[unreachable](http://invalid.test.localhost.invalid:9999/path)"
	fileName := "network.md"
	unreachableURL := "http://invalid.test.localhost.invalid:9999/path"

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks(fileName, preprocess.Scan(lines), offset, []*regexp.Regexp{}, 1, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, nil)

	if len(results) != 1 {
		t.Fatalf("expected 1 error for network failure, got %d", len(results))
	}

	got := results[0]
	if got.Line != 1 {
		t.Errorf("expected error at line 1, got line %d", got.Line)
	}
	if got.File != fileName {
		t.Errorf("expected file %q, got %q", fileName, got.File)
	}
	if !strings.Contains(got.Message, unreachableURL) {
		t.Errorf("message %q does not contain URL %q", got.Message, unreachableURL)
	}
}

func TestCheckExternalLinks_DifferentHTTPStatusCodes(t *testing.T) {
	statusTs := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/404":
			w.WriteHeader(404)
		case "/500":
			w.WriteHeader(500)
		case "/503":
			w.WriteHeader(503)
		}
	}))

	markdown := "[not-found](https://example.com/404)\n[server-error](https://example.com/500)\n[unavailable](https://example.com/503)"
	fileName := "test.md"
	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks(fileName, preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, statusTs.Client())

	if len(results) != 3 {
		t.Fatalf("expected 3 errors, got %d", len(results))
	}

	sort.Slice(results, func(i, j int) bool {
		return results[i].Line < results[j].Line
	})

	expected := []struct {
		line int
		url  string
	}{
		{1, "https://example.com/404"},
		{2, "https://example.com/500"},
		{3, "https://example.com/503"},
	}

	for i, exp := range expected {
		got := results[i]
		if got.Line != exp.line {
			t.Errorf("Result[%d]: expected line %d, got %d", i, exp.line, got.Line)
		}
		if !strings.Contains(got.Message, exp.url) {
			t.Errorf("Result[%d]: message %q does not contain URL %q", i, got.Message, exp.url)
		}
	}
}

func TestCheckExternalLinks_RetrySuccess(t *testing.T) {
	requestCount := 0
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		if requestCount == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	markdown := "[retry-link](https://example.com/retry)"

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("retry.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 0 {
		t.Errorf("expected 0 errors due to successful retry, but got %d", len(results))
	}

	if requestCount != 2 {
		t.Errorf("expected exactly 2 requests (1 fail + 1 retry), but got %d", requestCount)
	}
}

func TestCheckExternalLinks_NoRetryFor404(t *testing.T) {
	requestCount := 0
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.WriteHeader(http.StatusNotFound)
	}))

	markdown := "[not-found](https://example.com/404)"

	lines, offset := toLines(markdown)
	_, _ = rule.CheckExternalLinks("404.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	// For 404, there should be no retry; it should give up after a single request
	if requestCount != 1 {
		t.Errorf("expected only 1 request for 404 (no retry), but got %d", requestCount)
	}
}

func TestCheckExternalLinks_ConcurrencyLimit(t *testing.T) {
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	var links []string
	for i := range 100 {
		links = append(links, fmt.Sprintf("[L%d](https://example.com/%d)", i, i))
	}
	markdown := strings.Join(links, "\n")

	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("heavy.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 5, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 0 {
		t.Errorf("expected 0 errors, got %d", len(results))
	}
}

func TestCheckExternalLinks_CacheErrorState(t *testing.T) {
	// Test that network errors are cached and reported consistently across multiple calls
	markdown := "[unreachable](http://invalid.test.localhost.invalid:9999/path)"
	fileName := "cache-error.md"
	urlCache := &sync.Map{}

	// First call - should trigger network error
	lines, offset := toLines(markdown)
	results1, _ := rule.CheckExternalLinks(fileName, preprocess.Scan(lines), offset, []*regexp.Regexp{}, 1, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, urlCache, 0, 0, nil)

	if len(results1) != 1 {
		t.Fatalf("first call: expected 1 error for network failure, got %d", len(results1))
	}

	// Second call with same cache - should use cached error and report the same error
	results2, _ := rule.CheckExternalLinks(fileName, preprocess.Scan(lines), offset, []*regexp.Regexp{}, 1, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, urlCache, 0, 0, nil)

	if len(results2) != 1 {
		t.Fatalf("second call: expected 1 error from cache, got %d", len(results2))
	}

	// Verify both calls produce the same error
	if results1[0].Message != results2[0].Message {
		t.Errorf("error messages differ: first=%q, second=%q", results1[0].Message, results2[0].Message)
	}
}

func TestCheckExternalLinks_CacheInvalidType(t *testing.T) {
	// Test that when cache contains an unexpected type, it re-checks the URL
	ts := setupTestServer(t)

	markdown := "[link](https://example.com/fail)"
	fileName := "invalid-cache.md"
	urlCache := &sync.Map{}

	// Pre-populate cache with invalid type (string instead of cacheResult)
	testURL := "https://example.com/fail"
	urlCache.Store(testURL, "invalid type")

	// Call CheckExternalLinks - should detect invalid cache type and re-check
	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks(fileName, preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, urlCache, 0, 0, ts.Client())

	// Should still get error because URL returns 404
	if len(results) != 1 {
		t.Fatalf("expected 1 error after re-checking invalid cache, got %d", len(results))
	}

	// Verify that cache was updated with correct type
	if cached, ok := urlCache.Load(testURL); ok {
		// Just verify something is stored - we can't access the private type from test
		if cached == nil {
			t.Error("cache entry is nil after re-check")
		}
		// The fact that it didn't panic and produced correct results proves it worked
	} else {
		t.Error("cache entry was not found after re-check")
	}
}

func TestExtractExternalLinksWithLineNumbers(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []rule.ExtractedLink
	}{
		{
			name: "inline link",
			input: `
This is a [link](https://example.com/page).
`,
			expected: []rule.ExtractedLink{
				{URL: "https://example.com/page", Line: 2},
			},
		},
		{
			name: "image link",
			input: `
Here is an image: ![logo](https://example.com/logo.png)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://example.com/logo.png", Line: 2},
			},
		},
		{
			name: "bare url",
			input: `
Check this out: https://example.com/docs
`,
			expected: []rule.ExtractedLink{
				{URL: "https://example.com/docs", Line: 2},
			},
		},
		{
			name: "duplicates (returns all occurrences)",
			input: `
[Link1](https://dup.com)
[Link2](https://dup.com)
https://dup.com
`,
			expected: []rule.ExtractedLink{
				{URL: "https://dup.com", Line: 2},
				{URL: "https://dup.com", Line: 3},
				{URL: "https://dup.com", Line: 4},
			},
		},
		{
			name: "non-http links ignored",
			input: `
[Local](/relative/path)
[FTP](ftp://example.com)
`,
			expected: nil,
		},
		{
			name: "mixed valid and invalid",
			input: `
Here's something: [Valid](https://valid.com)
Here's something: [Local](/not-checked)
https://also.valid.com
`,
			expected: []rule.ExtractedLink{
				{URL: "https://valid.com", Line: 2},
				{URL: "https://also.valid.com", Line: 4},
			},
		},
		{
			name: "same URL in same line (inline and bare) - deduplicated",
			input: `
Check [this](https://example.com) and also https://example.com
`,
			expected: []rule.ExtractedLink{
				{URL: "https://example.com", Line: 2},
			},
		},
		{
			name: "multiple different URLs in same line",
			input: `
See [link1](https://first.com) and [link2](https://second.com)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://first.com", Line: 2},
				{URL: "https://second.com", Line: 2},
			},
		},
		{
			name: "http and https",
			input: `
[Secure](https://secure.example.com)
[Insecure](http://insecure.example.com)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://secure.example.com", Line: 2},
				{URL: "http://insecure.example.com", Line: 3},
			},
		},
		{
			name:     "empty input",
			input:    ``,
			expected: nil,
		},
		{
			name: "only whitespace",
			input: `

   

`,
			expected: nil,
		},
		{
			name: "image and inline link with same URL in same line",
			input: `
![image](https://example.com/img.png) and [link](https://example.com/img.png)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://example.com/img.png", Line: 2},
			},
		},
		{
			name: "inline link with parentheses in URL (DOI style)",
			input: `
[DOI](https://doi.org/10.1016/0026-0495(67)90027-3)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://doi.org/10.1016/0026-0495(67)90027-3", Line: 2},
			},
		},
		{
			name: "bare URL with parentheses (DOI style)",
			input: `
https://doi.org/10.1016/0026-0495(67)90027-3
`,
			expected: []rule.ExtractedLink{
				{URL: "https://doi.org/10.1016/0026-0495(67)90027-3", Line: 2},
			},
		},
		{
			name: "image link with parentheses in URL",
			input: `
![fig](https://example.com/image(v2).png)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://example.com/image(v2).png", Line: 2},
			},
		},
		{
			name: "unmatched closing paren terminates bare URL",
			input: `
See (https://example.com/page) for details.
`,
			expected: []rule.ExtractedLink{
				{URL: "https://example.com/page", Line: 2},
			},
		},
		{
			name: "inline link with IPv6 host",
			input: `
[local](https://[::1]/path)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://[::1]/path", Line: 2},
			},
		},
		{
			name: "image link with IPv6 host",
			input: `
![img](https://[::1]/image.png)
`,
			expected: []rule.ExtractedLink{
				{URL: "https://[::1]/image.png", Line: 2},
			},
		},
		{
			name: "scheme-only URL is not extracted",
			input: `
[broken](https://)
`,
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := strings.Split(tt.input, "\n")
			offset := 0
			got := rule.ExtractExternalLinksWithLineNumbers(preprocess.Scan(lines), offset)

			// Sort to ensure order-independent comparison
			// Sort by URL first, then by Line to ensure stable ordering
			sort.Slice(got, func(i, j int) bool {
				if got[i].URL == got[j].URL {
					return got[i].Line < got[j].Line
				}
				return got[i].URL < got[j].URL
			})
			sort.Slice(tt.expected, func(i, j int) bool {
				if tt.expected[i].URL == tt.expected[j].URL {
					return tt.expected[i].Line < tt.expected[j].Line
				}
				return tt.expected[i].URL < tt.expected[j].URL
			})

			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("got = %#v, want = %#v", got, tt.expected)
			}
		})
	}
}

func TestCheckExternalLinks_GETFallback(t *testing.T) {
	// Server that closes HEAD connections to force a transport error,
	// then responds 200 to GET — exercises the HEAD→GET fallback in performCheck.
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			hj, ok := w.(http.Hijacker)
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	markdown := "[link](https://example.com/page)\n"
	lines, offset := toLines(markdown)
	results, count := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 10, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 0 {
		t.Errorf("expected no errors (GET fallback should succeed), got: %v", results)
	}
	if count != 1 {
		t.Errorf("expected 1 link checked, got %d", count)
	}
}

func TestCheckExternalLinks_GETFallback_On405(t *testing.T) {
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	markdown := "[link](https://example.com/page)\n"
	lines, offset := toLines(markdown)
	results, count := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 0, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 0 {
		t.Errorf("expected no errors (GET fallback on 405 should succeed), got: %v", results)
	}
	if count != 1 {
		t.Errorf("expected 1 link checked, got %d", count)
	}
}

func TestCheckExternalLinks_GETFallback_On403(t *testing.T) {
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))

	markdown := "[link](https://example.com/page)\n"
	lines, offset := toLines(markdown)
	results, count := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 0, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 0 {
		t.Errorf("expected no errors (GET fallback on 403 should succeed), got: %v", results)
	}
	if count != 1 {
		t.Errorf("expected 1 link checked, got %d", count)
	}
}

func TestCheckExternalLinks_NoGETFallback_On404(t *testing.T) {
	var mu sync.Mutex
	var methods []string
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, r.Method)
		mu.Unlock()
		w.WriteHeader(http.StatusNotFound)
	}))

	markdown := "[link](https://example.com/page)\n"
	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("mock.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 0, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	mu.Lock()
	defer mu.Unlock()
	if len(results) != 1 {
		t.Errorf("expected 1 error for 404, got: %v", results)
	}
	if len(methods) != 1 || methods[0] != http.MethodHead {
		t.Errorf("expected only HEAD request for 404 (no GET fallback), got: %v", methods)
	}
}

func TestCheckExternalLinks_429NotFlagged(t *testing.T) {
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))

	markdown := "[rate-limited](https://example.com/429)"
	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("test.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 0, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 0 {
		t.Errorf("expected no violations for 429 (rate limiting), got %d: %v", len(results), results)
	}
}

func TestCheckExternalLinks_AllowedStatuses(t *testing.T) {
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/403":
			w.WriteHeader(http.StatusForbidden)
		case "/500":
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))

	// 403 is in allowedStatuses → no violation; 500 is not → violation
	markdown := "[forbidden](https://example.com/403)\n[server-error](https://example.com/500)"
	lines, offset := toLines(markdown)
	results, _ := rule.CheckExternalLinks("test.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 0, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, []int{403}, &sync.Map{}, 0, 0, ts.Client())

	if len(results) != 1 {
		t.Fatalf("expected 1 violation (500 only), got %d: %v", len(results), results)
	}
	if !strings.Contains(results[0].Message, "/500") {
		t.Errorf("expected violation for /500, got: %s", results[0].Message)
	}
}

func TestCheckExternalLinks_ConfigurableMaxConcurrency(t *testing.T) {
	var mu sync.Mutex
	concurrent := 0
	maxSeen := 0

	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		concurrent++
		if concurrent > maxSeen {
			maxSeen = concurrent
		}
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		mu.Lock()
		concurrent--
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))

	var links []string
	for i := range 10 {
		links = append(links, fmt.Sprintf("[L%d](https://example.com/%d)", i, i))
	}
	lines, offset := toLines(strings.Join(links, "\n"))

	_, _ = rule.CheckExternalLinks("heavy.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 5, 0, 2, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if maxSeen > 2 {
		t.Errorf("expected max concurrency of 2, but saw %d concurrent requests", maxSeen)
	}
}

func TestCheckExternalLinks_ConfigurableMaxRetries(t *testing.T) {
	requestCount := 0
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))

	markdown := "[retry-link](https://example.com/retry)"
	lines, offset := toLines(markdown)

	_, _ = rule.CheckExternalLinks("retry.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 5, 0, rule.DefaultMaxConcurrency, 0, nil, &sync.Map{}, 0, 0, ts.Client())

	if requestCount != 1 {
		t.Errorf("maxRetries=0: expected 1 request, got %d", requestCount)
	}
}

func TestPerformCheck_UserAgentHeader(t *testing.T) {
	var gotUA string
	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusOK)
	}))

	markdown := "[link](https://example.com/page)"
	lines, offset := toLines(markdown)
	_, _ = rule.CheckExternalLinks("test.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 10, 0, rule.DefaultMaxConcurrency, rule.DefaultMaxRetries, nil, &sync.Map{}, 0, 0, ts.Client())

	if !strings.Contains(gotUA, "gomarklint") {
		t.Errorf("expected User-Agent to contain 'gomarklint', got %q", gotUA)
	}
}

func TestCheckExternalLinks_PerHostConcurrencyLimit(t *testing.T) {
	var mu sync.Mutex
	concurrent := 0
	maxSeen := 0

	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		concurrent++
		if concurrent > maxSeen {
			maxSeen = concurrent
		}
		mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		mu.Lock()
		concurrent--
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))

	var links []string
	for i := range 8 {
		links = append(links, fmt.Sprintf("[L%d](https://example.com/%d)", i, i))
	}
	lines, offset := toLines(strings.Join(links, "\n"))

	// global concurrency=8, per-host=2 → max simultaneous to same host should be ≤ 2
	_, _ = rule.CheckExternalLinks("heavy.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 5, 0, 8, rule.DefaultMaxRetries, nil, &sync.Map{}, 2, 0, ts.Client())

	if maxSeen > 2 {
		t.Errorf("expected per-host concurrency ≤ 2, but saw %d concurrent requests", maxSeen)
	}
}

func TestCheckExternalLinks_PerHostIntervalMs(t *testing.T) {
	var mu sync.Mutex
	var requestTimes []time.Time

	ts := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requestTimes = append(requestTimes, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))

	var links []string
	for i := range 3 {
		links = append(links, fmt.Sprintf("[L%d](http://example.com/%d)", i, i))
	}
	lines, offset := toLines(strings.Join(links, "\n"))

	intervalMs := 1000
	// perHostConcurrency=1 to serialize requests; interval=1000ms (minimum valid value)
	_, _ = rule.CheckExternalLinks("interval.md", preprocess.Scan(lines), offset, []*regexp.Regexp{}, 5, 0, 10, rule.DefaultMaxRetries, nil, &sync.Map{}, 1, intervalMs, ts.Client())

	mu.Lock()
	times := requestTimes
	mu.Unlock()

	if len(times) < 2 {
		return
	}
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap < time.Duration(intervalMs-100)*time.Millisecond {
			t.Errorf("expected ≥ %dms between requests, got %v", intervalMs, gap)
		}
	}
}
