package main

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
	"unicode"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// maxListingBytes bounds the file list, which is a few hundred bytes a file.
	maxListingBytes = 32 << 20
	// maxPageBytes bounds one page read. Larger pages are catalogued from the file list alone and never written.
	maxPageBytes    = 1 << 20
	maxErrorMessage = 300
	requestTimeout  = 60 * time.Second
	// agentLabel credits the plugin's writes in SilverBullet's history, through its X-Agent header.
	agentLabel = "Marmot"
)

var (
	// errStale is returned when the page changed after the tool looked at it.
	errStale = errors.New("the page changed since it was read; read it again and retry")
	// errTooLarge is returned for a response past its bound.
	errTooLarge = errors.New("too large")
)

// fileMeta is one entry of SilverBullet's GET /.fs listing. Times are milliseconds since the Unix epoch.
type fileMeta struct {
	Name         string `json:"name"`
	Created      int64  `json:"created"`
	LastModified int64  `json:"lastModified"`
	ContentType  string `json:"contentType"`
	Size         int64  `json:"size"`
	Perm         string `json:"perm"`
}

// pageState is what a read saw of a page, for a write to check against.
type pageState struct {
	exists bool
	// etag is SilverBullet's "sha256:<hash>" ETag, or "" from a server that sends none.
	etag string
	// lastModified is X-Last-Modified in milliseconds, or 0 when the server sends none.
	lastModified int64
	content      string
}

// client talks to SilverBullet's file API under <url>/.fs.
type client struct {
	base  *url.URL
	token string
	http  *http.Client
}

func newClient(ctx context.Context, c *Config) (*client, error) {
	base, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil {
		return nil, fmt.Errorf("url %q: %w", c.URL, err)
	}
	hc := pluginsdk.HTTPClient(ctx)
	hc.Timeout = requestTimeout
	// SilverBullet sends a request without a valid session to its sign-in page. Following that would only fetch a web page, so a redirect is reported instead.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{base: base, token: c.Token, http: hc}, nil
}

func (c *client) fsURL(p string) string {
	if p == "" {
		return c.base.JoinPath(".fs").String()
	}
	return c.base.JoinPath(append([]string{".fs"}, strings.Split(p, "/")...)...).String()
}

func (c *client) do(ctx context.Context, method, p string, body []byte, header http.Header) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.fsURL(p), reader)
	if err != nil {
		return nil, err
	}
	for k, v := range header {
		req.Header[k] = v
	}
	// SilverBullet tells its API apart from a browser loading a page by this header.
	req.Header.Set("X-Sync-Mode", "true")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reaching SilverBullet at %s: %w", c.base.Redacted(), err)
	}
	return resp, nil
}

// list returns every file in the space.
func (c *client) list(ctx context.Context) ([]fileMeta, error) {
	resp, err := c.do(ctx, http.MethodGet, "", nil, http.Header{"Accept": {"application/json"}})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if err := c.check(resp, "listing the space's files"); err != nil {
		return nil, err
	}
	data, err := readBounded(resp.Body, maxListingBytes)
	if err != nil {
		return nil, fmt.Errorf("reading the file list from %s: %w (over %d MiB)", c.base.Redacted(), err, maxListingBytes>>20)
	}
	var files []fileMeta
	if err := json.Unmarshal(data, &files); err != nil {
		if bytes.HasPrefix(bytes.TrimSpace(data), []byte("<")) {
			return nil, fmt.Errorf("%s answered the file list with a web page: check the URL is the address of the SilverBullet server itself", c.base.Redacted())
		}
		return nil, fmt.Errorf("reading the file list from %s: %w", c.base.Redacted(), err)
	}
	return files, nil
}

// read fetches one page. A page that does not exist is no error: the state says so.
func (c *client) read(ctx context.Context, p string) (*pageState, error) {
	resp, err := c.do(ctx, http.MethodGet, p, nil, http.Header{"Accept": {"application/octet-stream"}})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return &pageState{}, nil
	}
	if err := c.check(resp, "reading "+p); err != nil {
		return nil, err
	}
	data, err := readBounded(resp.Body, maxPageBytes)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w (over %d KiB)", p, err, maxPageBytes>>10)
	}
	state := &pageState{exists: true, etag: resp.Header.Get("ETag"), content: string(data)}
	if ms, err := strconv.ParseInt(resp.Header.Get("X-Last-Modified"), 10, 64); err == nil {
		state.lastModified = ms
	}
	return state, nil
}

// write puts a page, only if it is still as the read saw it: with If-Match on the ETag the read returned, or If-None-Match for a page that did not exist.
func (c *client) write(ctx context.Context, p, content string, seen *pageState) error {
	header := http.Header{
		"Content-Type": {"text/markdown; charset=utf-8"},
		"X-Source":     {"external"},
		"X-Agent":      {agentLabel},
	}
	switch {
	case !seen.exists:
		header.Set("If-None-Match", "*")
	case seen.etag != "":
		header.Set("If-Match", seen.etag)
	}
	resp, err := c.do(ctx, http.MethodPut, p, []byte(content), header)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusPreconditionFailed {
		return fmt.Errorf("writing %s: %w", p, errStale)
	}
	return c.check(resp, "writing "+p)
}

// check turns a response outside 2xx into an error that says what to do about it.
func (c *client) check(resp *http.Response, what string) error {
	code := resp.StatusCode
	if code >= 200 && code < 300 {
		return nil
	}
	signIn := code == http.StatusUnauthorized || (code >= 300 && code < 400)
	switch {
	case signIn && c.token == "":
		return &httpError{code, fmt.Sprintf("%s: SilverBullet at %s asks for sign-in (%s); create an API token in the SilverBullet dashboard and set it as the plugin's API token", what, c.base.Redacted(), resp.Status)}
	case signIn:
		return &httpError{code, fmt.Sprintf("%s: SilverBullet at %s refused the API token (%s); check the token is current in the SilverBullet dashboard", what, c.base.Redacted(), resp.Status)}
	case code == http.StatusForbidden:
		return &httpError{code, fmt.Sprintf("%s: SilverBullet at %s refused it (%s); the token's account may not have access to this space, or the space may be read-only", what, c.base.Redacted(), resp.Status)}
	case code == http.StatusNotFound:
		return &httpError{code, fmt.Sprintf("%s: %s has no SilverBullet file API (%s); check the URL is the address of the SilverBullet server", what, c.base.Redacted(), resp.Status)}
	}
	msg, _ := readBounded(resp.Body, 4<<10)
	text := strings.Join(strings.FieldsFunc(string(msg), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	text, _ = capBytes(text, maxErrorMessage)
	return &httpError{code, strings.TrimSpace(fmt.Sprintf("%s: SilverBullet at %s answered %s %s", what, c.base.Redacted(), resp.Status, text))}
}

// httpError is a SilverBullet response outside 2xx. Its text never holds the token.
type httpError struct {
	status int
	msg    string
}

func (e *httpError) Error() string { return e.msg }

// readBounded reads at most limit bytes, and fails rather than truncating a longer body.
func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errTooLarge
	}
	return data, nil
}
