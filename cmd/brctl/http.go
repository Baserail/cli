package main

import (
	"bytes"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type client struct {
	cfg  config
	http *http.Client

	retries int                 // extra attempts for safe requests; 0 means defaultRetries, -1 none
	sleep   func(time.Duration) // between attempts (tests make it instant)
}

const defaultRetries = 3

type apiError struct {
	Status int
	Detail string `json:"detail"`
	Errors []struct {
		Message  string `json:"message"`
		Location string `json:"location"`
	} `json:"errors"`
}

func (e *apiError) Error() string {
	msg := e.Detail
	for _, x := range e.Errors {
		msg += "\n  " + strings.TrimPrefix(x.Location, "body.") + ": " + x.Message
	}
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	return msg
}

func (c *client) do(method, path string, in, out any) error {
	if c.cfg.Token == "" {
		return &cliError{Code: exitAuth, Msg: "not logged in",
			Hint: "run brctl login and paste a token from the console (Account → API tokens), or set BASERAIL_TOKEN"}
	}
	return c.send(method, path, in, out, nil)
}

// retryablePosts are the POSTs that are safe to send twice: the creates the
// API deduplicates by Idempotency-Key, and those that only read.
var retryablePosts = []*regexp.Regexp{
	regexp.MustCompile(`^/api/v1/teams/[^/]+/(databases|buckets|invites)$`), // createDatabase, createBucket, inviteMember
	regexp.MustCompile(`^/api/v1/buckets/[^/]+/keys$`),                      // createBucketKey
	regexp.MustCompile(`^/api/v1/databases/[^/]+/(sql|explain)$`),           // read-only statements
	regexp.MustCompile(`^/api/v1/buckets/[^/]+/objects/url$`),               // a presigned link
}

// safeToRetry: sending the request twice does no more than sending it once.
func safeToRetry(method, path string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodDelete:
		return true
	case http.MethodPost:
		path, _, _ = strings.Cut(path, "?")
		for _, re := range retryablePosts {
			if re.MatchString(path) {
				return true
			}
		}
	}
	return false
}

// retryStatus: answers worth asking again for (busy or briefly down).
func retryStatus(code int) bool {
	return code == http.StatusTooManyRequests || code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

func newIdempotencyKey() string {
	b := make([]byte, 16)
	_, _ = crand.Read(b)
	return "brctl-" + hex.EncodeToString(b)
}

// backoff is the wait before attempt n+1: 0.5s, 1s, 2s... with jitter, at
// most 8s, or what Retry-After asks (up to 30s).
func backoff(n int, retryAfter string) time.Duration {
	if s, err := strconv.Atoi(retryAfter); err == nil && s >= 0 {
		return min(time.Duration(s)*time.Second, 30*time.Second)
	}
	d := min(500*time.Millisecond<<n, 8*time.Second)
	return d/2 + rand.N(d/2+1)
}

// send makes a request with the saved token if there is one, and any extra
// headers (sandboxes need none of an account). Safe requests are retried
// with backoff when the network or a busy server fails them; every POST
// carries an Idempotency-Key, the same on each attempt.
func (c *client) send(method, path string, in, out any, headers map[string]string) error {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	retries := c.retries
	if retries == 0 {
		retries = defaultRetries
	}
	if retries < 0 || !safeToRetry(method, path) {
		retries = 0
	}
	sleep := c.sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	idem := ""
	if method == http.MethodPost {
		idem = newIdempotencyKey()
	}
	for attempt := 0; ; attempt++ {
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequest(method, c.cfg.API+path, rd)
		if err != nil {
			return err
		}
		if c.cfg.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if idem != "" {
			req.Header.Set("Idempotency-Key", idem)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "brctl/"+version)
		resp, err := c.http.Do(req)
		if err != nil {
			if attempt < retries {
				sleep(backoff(attempt, ""))
				continue
			}
			inner := errors.Unwrap(err) // the *url.Error's cause
			if inner == nil {
				inner = err
			}
			return &networkError{api: c.cfg.API, err: inner}
		}
		if retryStatus(resp.StatusCode) && attempt < retries {
			ra := resp.Header.Get("Retry-After")
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			sleep(backoff(attempt, ra))
			continue
		}
		defer resp.Body.Close()
		// A retried delete that finds nothing: the first attempt did it.
		if attempt > 0 && method == http.MethodDelete && resp.StatusCode == http.StatusNotFound {
			return nil
		}
		if resp.StatusCode >= 300 {
			e := &apiError{Status: resp.StatusCode}
			_ = json.NewDecoder(resp.Body).Decode(e)
			return e
		}
		if out == nil || resp.StatusCode == http.StatusNoContent {
			return nil
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
}
